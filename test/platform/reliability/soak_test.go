package reliability

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BunnyWay/magic-postgres/test/scale"
)

// TestSoakContinues loses many answers from the first sample to the end, also of the
// stop, the start, and the cleanup. A stop and a deletion need 9 good answers in a row.
// The orders stay, and only the start that nobody planned fails the run. The clock is simulated,
// so the speed of the host does not change the number of turns in the load.
func TestSoakContinues(t *testing.T) { synctest.Test(t, soakContinues) }

func soakContinues(t *testing.T) {
	f := newFake()
	begun, n, restarted := false, 0, false
	f.drop = func(call string) bool {
		if begun = begun || strings.Contains(call, "/logs?"); begun {
			n++
		}
		if n == 30 && !restarted { // The app gets a new pod during the load.
			restarted = true
			for _, a := range f.inApp {
				if a.Pods++; !a.bare() {
					a.say("INFO MP201")
				}
			}
		}
		return n > 0 && n%11 == 0
	}
	d := driver(f)
	// The simulated clock stands still while the host works, so these limits can be short.
	d.pace.minute, d.pace.event, d.Time.Ready = 100*time.Millisecond, time.Second, short
	s, err := d.Run(t.Context(), root(t), config(Soak))
	const want = "the log has 2 starts before the planned stop, and 1 after it, and not 1 and 1; the samples have 2 start times of Postgres, and not 1"
	if err == nil || !strings.HasSuffix(err.Error(), "NOT GOOD: "+want) || s.Cleanup != "complete" {
		t.Fatal(err)
	}
	clean(t, f, d)
	// A refused run also shows the counts.
	var saved Summary
	text, _ := os.ReadFile(filepath.Join(d.dir, evidenceDir, "summary.json"))
	if err := json.Unmarshal(text, &saved); err != nil || saved.Failed == nil {
		t.Fatalf("%v %s", err, text)
	}
	if facts := saved.Failed.Facts; facts["log_FATAL_in_a_start"] != "1" || facts["starts_before_stop"] != "2" || facts["commands_not_normal"] < "1" {
		t.Errorf("the refused run shows %v", facts)
	}
	j, err := scale.ReadJournal(filepath.Join(d.dir, ordersFile))
	if err != nil {
		t.Fatal(err)
	}
	unknown := 0
	for _, o := range j.Orders {
		if o.Confirmed.IsZero() {
			unknown++
		}
	}
	if unknown == 0 || unknown == len(j.Orders) {
		t.Errorf("%d of %d orders are unknown", unknown, len(j.Orders))
	}
}

// TestSoakLostClose loses the answer of the command that closes S3. S3 is closed then, so the tool
// does not end the change file itself. The image does it, and the run passes.
func TestSoakLostClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		lost := false
		f.drop = func(call string) bool {
			first := !lost && strings.Contains(call, "hosts=closed")
			lost = lost || first
			return first
		}
		d := driver(f)
		d.pace.event = time.Second
		if _, err := d.Run(t.Context(), root(t), config(Soak)); err != nil || !lost {
			t.Errorf("lost %v: %v", lost, err)
		}
		clean(t, f, d)
	})
}

// TestSoakOpensS3 has no event before the limit. S3 is open again in the rest of the load.
func TestSoakOpensS3(t *testing.T) {
	f := newFake()
	f.plant("no wait")
	d := driver(f)
	// Long enough to close S3 before the limit, and to open it after, also on a busy computer.
	d.pace.minute, d.pace.event = 8*time.Second, 5*time.Second
	_, err := d.Run(t.Context(), root(t), config(Soak))
	_, after, closed := strings.Cut(strings.Join(f.Calls, "\n"), "hosts=closed")
	if err == nil || !strings.Contains(err.Error(), "changes_wait") || !closed || !strings.Contains(after, "hosts=normal") {
		t.Errorf("closed %v: %v", closed, err)
	}
	clean(t, f, d)
}

// TestSoakSlowSamples has a sample due in each turn of the load. The outage must still happen.
func TestSoakSlowSamples(t *testing.T) {
	f := newFake()
	d := driver(f)
	d.pace.sample, d.pace.event = time.Microsecond, 20*time.Second
	if _, err := d.Run(t.Context(), root(t), config(Soak)); err != nil {
		t.Error(err)
	}
	clean(t, f, d)
}

// TestSoakUnreadLog loses the log at the stop. The count must not look complete. The last
// look reads the missing lines, and without it nothing is proven.
func TestSoakUnreadLog(t *testing.T) {
	for _, back := range []bool{true, false} {
		f := newFake()
		f.Hook = func(call string) {
			if strings.HasPrefix(call, "apps undeploy") {
				f.plant("no log")
			} else if back && f.Fault != "" && strings.HasPrefix(call, "apps deploy") {
				f.plant("")
			}
		}
		d := driver(f)
		if !back {
			d.Time.Ready = short
		}
		s, err := d.Run(t.Context(), root(t), config(Soak))
		if back != (err == nil) || !back && !strings.Contains(err.Error(), "no complete log") {
			t.Errorf("log comes back %v: %v", back, err)
		}
		for _, step := range s.Passed {
			if n, ok := step.Facts["log_"+cleanStop]; ok && strings.HasPrefix(step.Name, "Clean stop") && n != "at_least_0" {
				t.Errorf("the count is %q", n)
			}
		}
	}
}

// TestSoakFullLog has one page of the log that is full, so more lines can exist.
func TestSoakFullLog(t *testing.T) {
	f := newFake()
	f.log = func(a *fakeApp) []object {
		line := object{"time": a.log[0]["time"], "log": "HINT: simulated"}
		return append(slices.Clone(a.log), slices.Repeat([]object{line}, logLimit)...)
	}
	d := driver(f)
	if _, err := d.Run(t.Context(), root(t), config(Soak)); err == nil || !strings.Contains(err.Error(), "too many lines with HINT") {
		t.Error(err)
	}
	clean(t, f, d)
}

// recordedSoak has the samples of a complete soak of 24 hours on Magic Containers. The times
// are moved, and the IDs are invented. That run did not count the files of the volume in its
// samples: a look beside it did. The run closed S3 some seconds after the first group of
// orders, and its stop began directly after the comparison.
func recordedSoak(t *testing.T) soaked {
	t.Helper()
	s := soaked{full: true, tests: 1, s3Closed: time.Date(2026, 1, 1, 21, 35, 18, 0, time.UTC), stopAsked: time.Date(2026, 1, 2, 21, 33, 47, 0, time.UTC)}
	s.samples, s.looks = readLines[Sample](t, "samples"), readLines[Sample](t, "archive")
	s.lines, s.events = readLines[Line](t, "log"), readLines[Event](t, "events")
	return s
}

func readLines[T any](t *testing.T, name string) (list []T) {
	t.Helper()
	text, err := os.ReadFile("testdata/soak/" + name + ".jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(text)) {
		var x T
		if err := json.Unmarshal([]byte(line), &x); err != nil {
			t.Fatal(err)
		}
		list = append(list, x)
	}
	return list
}

func TestJudge(t *testing.T) {
	facts, err := recordedSoak(t).judge()
	if err != nil {
		t.Error(err)
	}
	for k, want := range map[string]string{"starts_before_stop": "1", "starts_after_stop": "1", "log_FATAL_in_a_start": "2", "log_FATAL_in_the_stop": "1",
		"log_WARNING_in_the_outage": "2", "archive_looks": "865", "archive_longest_seconds": "1", "archive_longest_seconds_in_the_outage": "119",
		"memory_growth_bytes": "-32768", "volume_files_growth": "0", "webhooks": "3", "webhooks_again": "0"} {
		if facts[k] != want {
			t.Errorf("%s is %q, and not %q", k, facts[k], want)
		}
	}

	hours := func(n int) time.Time {
		return time.Date(2026, 1, 1, 21, 33, 0, 0, time.UTC).Add(time.Duration(n) * time.Hour)
	}
	const starting = "2026-01-01 21:33:00.000 UTC [7] FATAL:  the database system is starting up"
	const ending = "2026-01-01 21:33:00.000 UTC [7] FATAL:  terminating connection due to administrator command"
	line := func(at time.Time, word, text string) func(*soaked) {
		return func(s *soaked) { s.lines = append(s.lines, Line{at, word, text}) }
	}
	grow := func(fact string, each float64) func(*soaked) {
		return func(s *soaked) {
			for _, x := range s.samples {
				n, _ := strconv.ParseFloat(x.Facts[fact], 64)
				x.Facts[fact] = strconv.Itoa(int(n + each*x.At.Sub(hours(0)).Hours()))
			}
		}
	}
	const unknown = "without a known reason"
	for name, x := range map[string]struct {
		change func(*soaked)
		want   string // empty: accepted
	}{
		"memory after 18 hours":   {func(s *soaked) { s.samples = s.samples[:109] }, "memory_programs_bytes grew"},
		"memory grows":            {grow("memory_programs_bytes", 600_000), "memory_programs_bytes grew"},
		"unknown memory":          {func(s *soaked) { clearFacts(s.samples[140:], "memory_programs_bytes") }, "enough values"},
		"files grow":              {grow("volume_files", 1), "volume_files grew"},
		"start without a plan":    {line(hours(5), starts, ""), "2 starts before the planned stop"},
		"second start at the end": {line(hours(24).Add(10*time.Minute), starts, ""), "and 2 after it"},
		"start only in Postgres":  {func(s *soaked) { s.samples[70].Facts["postgres_started"] = "1" }, "2 start times"},
		"no clean stop": {func(s *soaked) {
			s.lines = slices.DeleteFunc(s.lines, func(l Line) bool { return l.Word == cleanStop })
		}, "clean stop"},
		"error":                    {line(hours(5), "ERROR", "2026-01-02 02:33:00.000 UTC [7] ERROR:  simulated"), "ERROR " + unknown},
		"hint":                     {line(hours(5), "HINT", "2026-01-02 02:33:00.000 UTC [7] HINT:  simulated"), "HINT " + unknown},
		"warning":                  {line(hours(5), "WARNING", "[magic] WARNING MP311: Some changes wait too long for S3."), "WARNING " + unknown},
		"FATAL outside of a start": {line(hours(5), "FATAL", starting), "FATAL " + unknown},
		"FATAL before the start":   {line(hours(24).Add(2*time.Minute+45*time.Second), "FATAL", starting), "FATAL " + unknown},
		"FATAL in the first start": {line(hours(0).Add(-6*time.Second), "FATAL", starting), ""},
		"other FATAL in a start":   {line(hours(0).Add(-6*time.Second), "FATAL", strings.Replace(starting, "starting up", "in recovery mode", 1)), "FATAL " + unknown},
		"connection ends in start": {line(hours(0).Add(-6*time.Second), "FATAL", ending), ""},
		"connection ends in load":  {line(hours(5), "FATAL", ending), "FATAL " + unknown},
		"connection ends too soon": {line(hours(0).Add(-15*time.Second), "FATAL", ending), "FATAL " + unknown},
		"pg_cron ends alone": {line(hours(5), "FATAL", `2026-01-02 02:33:00.000 UTC [7] FATAL:  terminating background worker "pg_cron launcher" due to administrator command`),
			"FATAL " + unknown},
		"late archive":             {func(s *soaked) { s.looks[200].Facts["oldest_waiting_seconds"] = "61" }, "waited 61 seconds"},
		"late archive in a sample": {func(s *soaked) { s.samples[70].Facts["oldest_waiting_seconds"] = "75" }, "waited 75 seconds"},
		"slow archive":             {func(s *soaked) { s.looks[200].Facts["oldest_waiting_seconds"] = "60" }, ""},
		"blind archive": {func(s *soaked) {
			clearFacts(s.looks[200:216], "oldest_waiting_seconds")
			clearFacts(s.samples[35:50], "oldest_waiting_seconds")
		}, "no look at the archive for 34m0s"},
		"blind end": {func(s *soaked) {
			clearFacts(s.looks[700:], "oldest_waiting_seconds")
			clearFacts(s.samples[135:], "oldest_waiting_seconds")
		}, "at the end"},
		"missing webhook": {func(s *soaked) { s.events = s.events[:2] }, "changes_arrive MP312 arrived with 0 IDs"},
		"webhook with a new ID": {func(s *soaked) {
			e := s.events[1]
			e.ID = "SIMULATED4"
			s.events = append(s.events, e)
		}, "changes_wait MP311 arrived with 2 IDs"},
		"webhook with the same ID": {func(s *soaked) { s.events = append(s.events, s.events[1]) }, ""},
		"other webhook": {func(s *soaked) {
			s.events = append(s.events, Event{Name: "backup_failed", Code: "MP310", ID: "SIMULATED4"})
		}, "backup_failed MP310 is not expected"},
	} {
		s := recordedSoak(t)
		x.change(&s)
		if _, err := s.judge(); (x.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func clearFacts(list []Sample, fact string) {
	for _, x := range list {
		delete(x.Facts, fact)
	}
}

func TestSoakEvidence(t *testing.T) {
	f := newFake()
	d := driver(f)
	s, err := d.Run(t.Context(), root(t), config(Soak))
	if err != nil {
		t.Fatal(err)
	}
	facts := map[string]string{}
	for _, step := range s.Passed {
		for k, v := range step.Facts {
			facts[k] = v
		}
	}
	for k, want := range map[string]string{"starts_before_stop": "1", "log_MP201": "2", "log_WARNING": "1", "log_ERROR": "0", "log_MP215": "1", "orders_missing": "0", "orders_unknown": "0", "batches_not_complete": "0",
		"events": "3", "starts_after_stop": "1", "log_WARNING_in_the_outage": "1", "log_FATAL_in_a_start": "1", "commands_not_normal": "0", "last_s3_bytes": "4096", "longest_oldest_waiting_seconds": "7", "samples_not_complete": "0"} {
		if facts[k] != want {
			t.Errorf("%s is %q, and not %q", k, facts[k], want)
		}
	}
	var events []string
	text, _ := os.ReadFile(filepath.Join(d.dir, eventsFile))
	for line := range strings.Lines(string(text)) {
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e.Name)
	}
	if got := strings.Join(events, " "); got != "webhook_test changes_wait changes_arrive" {
		t.Errorf("the events are %q", got)
	}
	var x Sample
	text, _ = os.ReadFile(filepath.Join(d.dir, samplesFile))
	line, _, _ := strings.Cut(string(text), "\n")
	if err := json.Unmarshal([]byte(line), &x); err != nil || len(x.Status) < 3 || x.Facts["waiting"] != "1" || len(x.Lines) != len(words) {
		t.Errorf("%v %+v", err, x)
	}
}

func TestFindLines(t *testing.T) {
	from := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	until := from.Add(time.Minute)
	// The time in the message is before the window, and that does not count.
	real := func(log, at string) string {
		return `{"timestamp":"` + at + `","message":{"log":"` + log + `","stream":"stdout","time":"2026-12-25T09:59:58.123456789Z"}}`
	}
	const second = "2026-12-25T10:00:01Z"
	message := `{"items":[` + real(`[magic] INFO MP202: x\n[magic] Next: Wait for the message MP201.\r\n[magic] INFO MP201: x\r\n[magic] {\"code\":\"MP201\"}`, second) + `]}`
	if list, _, err := findLines([]byte(message), "MP201", from, until); err != nil || len(list) != 1 {
		t.Errorf("%v: %v", list, err)
	}
	for name, x := range map[string]struct {
		answer string
		n      int
		full   bool
	}{
		"recorded":  {`{"items":[` + real(`[magic] ERROR x\nHINT: y\n[magic] {\"level\":\"ERROR\"}`, second) + `]}`, 1, false},
		"described": {`{"items":[{"message":"ERROR","timestamp":"2026-12-25T10:00:00Z"}]}`, 1, false},
		"outside":   {`{"items":[` + real("ERROR", "2026-12-25T10:01:00Z") + "," + real("ERROR", "2026-12-25T09:59:59Z") + `]}`, 0, false},
		"full":      {`{"items":[` + strings.Repeat(real("ERROR", second)+",", logLimit-1) + real("ERROR", second) + `]}`, logLimit, true},
		"empty":     {`{"items":[]}`, 0, false},
	} {
		if list, full, err := findLines([]byte(x.answer), "ERROR", from, until); err != nil || len(list) != x.n || full != x.full {
			t.Errorf("%s: %d %v %v", name, len(list), full, err)
		}
	}
	for _, answer := range []string{"", "null", "{}", `{"items":null}`, `{"items":[{"message":{"log":"ERROR"}}]}`, `{"items":[{"message":"ERROR"}]}`,
		`{"items":[{"timestamp":"` + second + `"}]}`, `{"items":[` + real("", second) + `]}`, `{"items":[{"timestamp":"` + second + `","message":[]}]}`} {
		if _, _, err := findLines([]byte(answer), "ERROR", from, until); err == nil {
			t.Errorf("accepted: %s", answer)
		}
	}
}

// TestReceiverSettings checks the program and the settings of the receiver.
func TestReceiverSettings(t *testing.T) {
	if strings.Contains(listen, "$"+"(") {
		t.Error("the platform can replace a part of the program")
	}
	text, err := Plan(config(Soak))
	if err != nil || strings.Count(text, `"app": {`+"\n    \"name\": \"mpg-rel-RUN-") != 2 || strings.Count(text, `"endpoints": []`) != 1 || !strings.Contains(text, `"size": 10`) {
		t.Errorf("%v\n%s", err, text)
	}
}
