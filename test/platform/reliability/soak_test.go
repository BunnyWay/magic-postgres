package reliability

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/scale"
)

// TestSoakContinues loses many answers from the first sample to the end, also of the
// stop, the start, and the cleanup. A stop and a deletion need 9 good answers in a row.
func TestSoakContinues(t *testing.T) {
	f := newFake()
	begun, n, restarted := false, 0, false
	f.drop = func(call string) bool {
		if begun = begun || strings.Contains(call, "/logs?"); begun {
			n++
		}
		if n == 30 && !restarted { // The app gets a new pod during the load.
			restarted = true
			for _, a := range f.apps {
				a.starts++
			}
		}
		return n > 0 && n%11 == 0
	}
	d := driver(f)
	d.pace.minute = 300 * time.Millisecond
	s, err := d.Run(t.Context(), root(t), config(Soak))
	if err != nil || s.Result != "pass" {
		t.Fatal(err)
	}
	clean(t, f, d)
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

// TestSoakOpensS3 has no event before the limit. S3 is open again in the rest of the load.
func TestSoakOpensS3(t *testing.T) {
	f := newFake()
	f.fault = "no wait"
	d := driver(f)
	// Long enough to close S3 before the limit, and to open it after, also on a busy computer.
	d.pace.minute, d.pace.event = 3*time.Second, 1500*time.Millisecond
	_, err := d.Run(t.Context(), root(t), config(Soak))
	_, after, closed := strings.Cut(strings.Join(f.calls, "\n"), "hosts=closed")
	if err == nil || !strings.Contains(err.Error(), "changes_wait") || !closed || !strings.Contains(after, "hosts=normal") {
		t.Errorf("closed %v: %v", closed, err)
	}
	clean(t, f, d)
}

// TestSoakUnreadLog loses the log at the stop. The count must not look complete.
func TestSoakUnreadLog(t *testing.T) {
	f := newFake()
	f.hook = func(call string) {
		if strings.HasPrefix(call, "apps undeploy") {
			f.fault = "no log"
		}
	}
	s, err := driver(f).Run(t.Context(), root(t), config(Soak))
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range s.Passed {
		if n, ok := step.Facts["log_"+cleanStop]; ok && strings.HasPrefix(step.Name, "Clean stop") && n != "at_least_0" {
			t.Errorf("the count is %q", n)
		}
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
	for k, want := range map[string]string{"log_MP201": "1", "log_WARNING": "1", "log_ERROR": "0", "log_MP215": "1", "orders_missing": "0", "orders_unknown": "0", "batches_not_complete": "0",
		"events": "3", "last_s3_bytes": "4096", "longest_oldest_waiting_seconds": "7", "samples_not_complete": "0"} {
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

func TestCountLines(t *testing.T) {
	from := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	until := from.Add(time.Minute)
	// The time in the message is before the window, and that does not count.
	real := func(log, at string) string {
		return `{"timestamp":"` + at + `","message":{"log":"` + log + `","stream":"stdout","time":"2026-12-25T09:59:58.123456789Z"}}`
	}
	const second = "2026-12-25T10:00:01Z"
	message := `{"items":[` + real(`[magic] INFO MP202: x\n[magic] Next: Wait for the message MP201.\r\n[magic] INFO MP201: x\r\n[magic] {\"code\":\"MP201\"}`, second) + `]}`
	if n, _, err := countLines([]byte(message), "MP201", from, until); err != nil || n != 1 {
		t.Errorf("%d starts: %v", n, err)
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
		if n, full, err := countLines([]byte(x.answer), "ERROR", from, until); err != nil || n != x.n || full != x.full {
			t.Errorf("%s: %d %v %v", name, n, full, err)
		}
	}
	for _, answer := range []string{"", "null", "{}", `{"items":null}`, `{"items":[{"message":{"log":"ERROR"}}]}`, `{"items":[{"message":"ERROR"}]}`,
		`{"items":[{"timestamp":"` + second + `"}]}`, `{"items":[` + real("", second) + `]}`, `{"items":[{"timestamp":"` + second + `","message":[]}]}`} {
		if _, _, err := countLines([]byte(answer), "ERROR", from, until); err == nil {
			t.Errorf("accepted: %s", answer)
		}
	}
}

// TestReceiverSettings has what the platform and the guard of the project factory need.
func TestReceiverSettings(t *testing.T) {
	if strings.Contains(listen, "$"+"(") {
		t.Error("the platform can replace a part of the program")
	}
	text, err := Plan(config(Soak))
	if err != nil || strings.Count(text, `"app": {`+"\n    \"name\": \"mpg-rel-RUN-") != 2 || strings.Count(text, `"endpoints": []`) != 1 || !strings.Contains(text, `"size": 10`) {
		t.Errorf("%v\n%s", err, text)
	}
}
