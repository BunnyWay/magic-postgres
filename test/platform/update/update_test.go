package update

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/facts"
)

const simulated = "simulated"

func contentOf(image string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(image))) }

func write(t *testing.T, name string, text []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, text, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func manifestOf(config string) []byte {
	return []byte(`{"config": {"digest": "sha256:` + contentOf(config) + `"}, "layers": [{}]}`)
}

// canary is an invented result of the tool reliability.
func canary(i Image, run, class string) persistenceRun {
	return persistenceRun{Result: "pass", Track: persistence, Class: class, Cleanup: "complete",
		Passed: []base.Step{{Name: "Write rows"}},
		Ledger: &base.Ledger[Config]{Run: run, Class: class, Closed: true,
			Config: Config{Track: persistence, Profile: "SIMULATED", Registry: "7", Image: i.Name, Minutes: 45, Allowance: 2},
			App:    &base.Resource{Kind: platform.App, State: base.Gone, ID: "SIM", Volume: "volume"}}}
}

func image(t *testing.T, name string, manifest []byte, run string) Image {
	t.Helper()
	i := Image{Name: fmt.Sprintf("%s:%s@sha256:%x", platform.PublicRepository, name, sha256.Sum256(manifest)),
		Manifest: write(t, "manifest", manifest), Anonymous: 200, Checked: time.Now().Add(-time.Hour)}
	i.Canary = proof(t, canary(i, run, simulated))
	return i
}

func proof(t *testing.T, s persistenceRun) string {
	t.Helper()
	text, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return write(t, "summary.json", text)
}

func spec(t *testing.T) Spec {
	t.Helper()
	s := Spec{Case: Plain, Profile: "SIMULATED", Registry: "7", Region: platform.Regions[0].Apps, Minutes: 5, Allowance: 2,
		Initial: image(t, "one", manifestOf("one"), "00000001"), Target: image(t, "two", manifestOf("two"), "00000002")}
	s.Rollback = s.Initial.Name
	return s
}

// cases runs a test for all cases.
func cases(t *testing.T, do func(t *testing.T, c Spec)) {
	for _, name := range Cases {
		c := spec(t)
		c.Case = name
		t.Run(name, func(t *testing.T) { do(t, c) })
	}
}

func root(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "root")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func driver(f *fake) *Driver {
	fast := base.Normal
	// Ready and Gone are long enough for a busy computer. Only a fault waits for them.
	fast.Poll, fast.Late, fast.Ready, fast.Gone = 5*time.Millisecond, 100*time.Millisecond, 3*time.Second, 3*time.Second
	return &Driver{CLI: f, Class: simulated, Time: fast, Log: func(string) {}}
}

// safe proves that no secret is in a command or on the disk, and that no command
// changed a foreign app.
func safe(t *testing.T, f *fake, d *Driver) {
	t.Helper()
	all := strings.Join(f.Calls, "\n")
	filepath.WalkDir(d.dir, func(path string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			text, _ := os.ReadFile(path)
			all += string(text)
		}
		return nil
	})
	if strings.Contains(all, hunter) || strings.Contains(all, fakeKey) || d.Leaks(all) {
		t.Error("a secret is in a command or in the folder")
	}
	if m := regexp.MustCompile(`(?m)^(apps|storage zones) (undeploy|delete|console|credentials).*(foreign[12]| 11 | 9012 ).*$`).FindString(all); m != "" {
		t.Errorf("a foreign app is in %q", m)
	}
}

func clean(t *testing.T, f *fake, d *Driver) {
	t.Helper()
	if own, gone := f.Left(); len(own)+len(gone) > 0 {
		t.Errorf("left: %q, foreign and gone: %q", own, gone)
	}
	if l, err := base.Load[Config](d.dir); err != nil || !l.Closed || l.App.State != base.Gone && l.App.State != base.Planned {
		t.Errorf("the ledger is open: %v", err)
	} else if l.Config.Region != d.spec.Region {
		t.Errorf("the ledger has the region %q", l.Config.Region)
	}
	if i := slices.IndexFunc(f.Regions, func(r string) bool { return r != d.spec.Region.Code() }); i >= 0 {
		t.Errorf("an app was deployed in %s", f.Regions[i])
	}
	if zone, _ := d.spec.Region.New(); f.Place != "" && f.Place != zone {
		t.Errorf("the zone is in %s, and not in %s", f.Place, zone)
	}
	safe(t, f, d)
}

// TestSetting has a setting with only one region, and its zone in a different one.
func TestSetting(t *testing.T) {
	c, before := spec(t), platform.Regions
	platform.Regions = []platform.Region{{Apps: "XA", Zone: "XB"}}
	t.Cleanup(func() { platform.Regions = before })
	c.Case = Backups
	if err := c.Check(simulated, time.Now()); err == nil || !strings.Contains(err.Error(), "must be one of [XA]") {
		t.Errorf("a region that is not in the setting: got %v", err)
	}
	c.Region = "XA"
	f := newFake()
	d := driver(f)
	if _, err := d.Run(t.Context(), root(t), c); err != nil || f.Place != "XB" {
		t.Fatalf("the zone is in %q: %v", f.Place, err)
	}
	clean(t, f, d)
}

func TestUpdateAndRollback(t *testing.T) { cases(t, updateAndRollback) }

func updateAndRollback(t *testing.T, c Spec) {
	if c.Case == Outages || c.Case == Crashes {
		t.Skip("TestCrashes has this case")
	}
	f := newFake()
	d := driver(f)
	if _, err := d.Run(t.Context(), root(t), c); err != nil {
		t.Fatal(err)
	}
	clean(t, f, d)
	text, _ := os.ReadFile(filepath.Join(d.dir, ResultFile))
	var s Summary
	steps, downtime := 6, 0.0
	if c.backups() {
		steps, downtime = 10, 29
	}
	if json.Unmarshal(text, &s) != nil || s.Result != "pass" || s.Case != c.Case || s.Cleanup != "complete" || s.Class != simulated {
		t.Fatalf("%s", text)
	}
	if c.Case == Legacy {
		checkLegacy(t, s)
		return
	}
	if c.interrupt() {
		checkFirstBackup(t, s)
		for _, a := range f.inApp {
			if a.Containers[database].Env["BACKUP_NAME"] != "" && a.image(database) != s.First.Restore.Config.Image {
				t.Errorf("%s restored the backup, and not the image in the result", a.image(database))
			}
		}
		return
	}
	if len(s.Changes) != 2 || len(s.Passed) != steps {
		t.Fatalf("%s", text)
	}
	if c.Case == Backups {
		checkClientTLS(t, s)
	}
	update, rollback := s.Changes[0], s.Changes[1]
	if update.Before.Digest != c.Initial.digest() || update.After.Digest != c.Target.digest() || rollback.After.Digest != c.Initial.digest() ||
		update.After.Build == update.Before.Build || rollback.After.Build != update.Before.Build || rollback.After.Volume != update.Before.Volume ||
		rollback.After.Rows != 1000 || update.Downtime != downtime || rollback.Downtime != downtime || update.Asked.IsZero() || !(update.Proven >= update.Command) || !(rollback.Proven > 0) {
		t.Errorf("%+v\n%+v", update, rollback)
	}
	want := []LogCount{{"initial", "counted", 1, 1, 0, 0, 0}, {"update", "counted", 2, 2, 1, 0, 0}, {"rollback", "counted", 3, 3, 2, 0, 0}}
	if !slices.Equal(s.Logs, want) {
		t.Errorf("%+v", s.Logs)
	}
	if update.Start != 11 || rollback.Start != 11 || len(s.Events) != 5 || s.Events[4].What != "MP201" || s.Events[4].Late != 1 || s.Events[4].Pod != rollback.After.Pod {
		t.Errorf("starts after %.0f and %.0f seconds, %+v", update.Start, rollback.Start, s.Events)
	}
	backups := map[string]bool{}
	for _, step := range s.Passed {
		if name := step.Facts["backup"]; name != "" {
			backups[name] = true
		}
	}
	if c.backups() != (len(backups) == 3) {
		t.Errorf("new backups: %v", backups)
	}
}

func checkLegacy(t *testing.T, s Summary) {
	t.Helper()
	l := s.Legacy
	if len(s.Changes) != 1 || s.Rollback != "" || l == nil || l.Restore == nil || !l.Restore.Closed ||
		l.Restore.App.Volume == s.Ledger.App.Volume || l.Before == "" || l.Initial != "aes-256-cbc" || l.Update != l.Initial || l.Warning != "MP325" || l.Rows != 2*rowsEach {
		t.Fatalf("legacy restore: %+v", l)
	}
}

func checkClientTLS(t *testing.T, s Summary) {
	t.Helper()
	if !maps.Equal(s.ClientTLS, map[string]bool{"initial": false, "update": false, "rollback": false}) {
		t.Errorf("client TLS: %v", s.ClientTLS)
	}
}

func checkFirstBackup(t *testing.T, s Summary) {
	t.Helper()
	changes, want := 1, s.Target
	if s.Case == FirstRollback {
		changes, want = 2, s.Initial
	}
	if len(s.Changes) != changes {
		t.Fatalf("%d changes", len(s.Changes))
	}
	var paused int
	for _, step := range s.Passed {
		if step.Facts["first_full"] == "paused" {
			paused++
		}
	}
	last := s.Changes[changes-1]
	if paused != changes || last.After.Digest != (Image{Name: want}).digest() || last.After.Rows != rowsEach*changes {
		t.Errorf("%d paused backups, last change %+v", paused, last)
	}
	got := s.Passed[len(s.Passed)-2].Facts
	if got["archive_base"] == "" || got["archive_base"] != got["backup_before"] || got["files_in_s3"] == "" {
		t.Errorf("archive after the change: %v", got)
	}
	r := s.First
	if r == nil || r.Restore == nil || !r.Restore.Closed || r.Restore.Config.Image != want || r.Restore.App.Volume == s.Ledger.App.Volume ||
		r.Backup != got["archive_base"] || r.Interrupted != r.Backup || !moment.MatchString(r.Moment) || r.Rows != rowsEach*(changes+1) {
		t.Errorf("restore of the first full backup: %+v", r)
	}
}

func TestCrashes(t *testing.T) {
	for name, want := range map[string]struct {
		crashes, changes, waits int
		rollback                bool
		log                     LogCount // After the last start.
	}{
		Outages: {1, 1, 2, false, LogCount{"crash in the outage", "counted", 3, 3, 1, 1, 0}},
		Crashes: {3, 2, 0, true, LogCount{"rollback", "counted", 4, 4, 0, 3, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			f, c := newFake(), spec(t)
			c.Case = name
			d := driver(f)
			s, err := d.Run(t.Context(), root(t), c)
			if err != nil {
				t.Fatal(err)
			}
			clean(t, f, d)
			if s.Result != "pass" || s.Case != name || len(s.Crashes) != want.crashes || len(s.Changes) != want.changes || (s.Rollback != "") != want.rollback ||
				s.Logs[len(s.Logs)-1] != want.log {
				t.Errorf("%+v", s)
			}
			for _, x := range s.Crashes {
				if x.Cluster != "in_production" || x.Confirmed != 7 || x.Kept != 7 || x.After.Started <= x.Before.Started || x.After.Volume != x.Before.Volume {
					t.Errorf("%+v", x)
				}
			}
			waits := 0
			for _, call := range f.Calls {
				if strings.Contains(call, "test-s3-is-closed") && strings.Contains(call, "touch ") {
					waits++
				}
			}
			if waits != want.waits {
				t.Errorf("%d outages", waits)
			}
		})
	}
}

// TestFaults breaks one fact at the update (2) or at the rollback (3). Each one must
// fail the run, and leave nothing.
func TestFaults(t *testing.T) { cases(t, faults) }

func faults(t *testing.T, c Spec) {
	for _, x := range []struct {
		fault string
		at    int
		want  string
	}{
		{"plain repository", 1, "no encrypted backups"},
		{"plain repository", 2, "no encrypted backups"},
		{"source volume", 2, "volume of the source"},
		{"wrong restore database", 2, "different database"},
		{"different chain", 2, "from the previous image"},
		{"early restore", 2, "before approval"},
		{"no refusal", 2, "no MP420"},
		{"old MP325", 2, "no warning MP325"},
		{"broken chain", 2, "does not continue"},
		{"missing MP325", 2, "no warning MP325"},
		{"wrong approval", 2, "different app"},
		{"lost on restore", 2, "ROWS ARE LOST"},
		{"no restore", 2, "no MP407"},
		{"no moment", 2, "recovery point"},
		{"no restored backup", 2, "does not name the restored backup"},
		{"other restored backup", 2, "did not restore the first full backup"},
		{"no TLS state", 1, "no TLS state"},
		{"wrong start", 2, "no TLS state"},
		{"unexpected TLS", 2, "private client uses TLS"},
		{"unexpected TLS", 3, "private client uses TLS"},
		{"not paused", 1, "not paused"},
		{"already complete", 1, "empty backup list"},
		{"started again at the end", 1, "started a new one"},
		{"started again on the target", 1, "started a new one"},
		{"no interrupted backup", 1, "no interrupted full backup"},
		{"two interrupted backups", 1, "exactly one interrupted full backup"},
		{"no new backup", 2, "first backup"},
		{"missing full", 2, "two completed backups"},
		{"failed full", 2, "no new full backup"},
		{"stale full", 2, "no new full backup"},
		{"not full", 2, "no new full backup"},
		{"other base", 2, "does not use the new full backup"},
		{"no effect", 2, "with this digest"},
		{"no effect", 3, "with this digest"},
		{"same content", 2, "same program"},
		{"wrong content", 3, "content of the initial image"},
		{"other registry", 2, "this registry"},
		{"lost rows", 2, "ROWS ARE LOST"},
		{"lost rows", 3, "ROWS ARE LOST"},
		{"extension version", 2, "installed extensions"},
		{"extension answer", 3, "known answer"},
		{"major", 2, "major version"},
		{"catalog", 2, "catalog"},
		{"other database", 2, "different database"},
		{"public", 1, "no endpoint"},
		{"no link", 1, "BLOCKED"},
		{"second app", 2, "more than one app"},
		{"second app", 3, "more than one app"},
		{"backups stop", 1, "in S3"},
		{"backups stop", 2, "in S3"},
		{"backups stop", 3, "in S3"},
		{"backup fails", 2, "requested backup failed"},
		{"old backup", 3, "not a new one"},
		{"at risk", 2, "status Protected"},
		{"gap", 3, "status Protected"},
		{"silent app", 1, "app in the same pod"},
		{"no app after the change", 2, "before and after the change"},
		{"lost in the crash", 1, "ROWS ARE LOST"},
		{"lost confirmed row", 1, "CONFIRMED ROWS OF THE APP ARE LOST"},
		{"other row for a lost one", 1, "CONFIRMED ROWS OF THE APP ARE LOST"},
		{"no crash", 1, "this was no crash"},
		{"no new start", 2, "did not start again"},
		{"no wait", 2, "waits for S3"},
		{"open again", 2, "S3 is open"},
		{"file missing", 2, "MISSING IN S3"},
	} {
		only, ok := onlyIn[x.fault]
		if ok && !slices.Contains(only, c.Case) || x.at == 3 && !c.rollback() {
			continue
		}
		t.Run(fmt.Sprint(x.fault, x.at), func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.Fault, f.At = x.fault, x.at
			d := driver(f)
			s, err := d.Run(t.Context(), root(t), c)
			if err == nil || s.Result != "fail" || !strings.Contains(err.Error(), x.want) || strings.Contains(err.Error(), hunter) {
				t.Fatalf("%s %v", s.Result, err)
			}
			clean(t, f, d)
		})
	}
}

// expected is what this tool does for a common fault of the account.
type expected struct {
	want string // The text in the error of the run. Without it, the run passes.
	open bool   // The cleanup has no proof, so the run stays open.
	// waits is for a fault that ends the run only at a time limit.
	waits bool
	// again is the command that a passed run sends one more time than without the fault.
	again   string
	only    string           // The tool sends no other command.
	foreign bool             // The account adds a foreign resource for each creation.
	test    func(*testing.T) // This test of the tool plants the fault.
}

var common = map[string]expected{
	"public":                    {want: "no endpoint"},
	"pull zone":                 {want: "no pull zone"},
	"second app":                {want: "more than one app"},
	"other name of the app":     {want: "do not belong together", open: true},
	"other name of the zone":    {want: "do not belong together", open: true},
	"volume stays attached":     {want: "still attached", waits: true},
	"lost creation of the app":  {want: "no answer"},
	"lost creation of the zone": {want: "no answer"},
	"lost stop":                 {again: "apps undeploy"},
	"lost deletion of the app":  {again: "apps list"},
	"lost deletion of the zone": {again: "storage zones list"},
	"app stays":                 {want: "NOT REMOVED: app", open: true, waits: true},
	"zone stays":                {want: "NOT REMOVED: zone", open: true, waits: true},
	"404 for a different app":   {want: "does not say that the app is gone", open: true, waits: true},
	"volume stays":              {want: "the volume still exists", open: true, waits: true},
	"second volume":             {want: "second or a different volume", open: true},
	"new volume":                {want: "second or a different volume", open: true},
	"stop at each command":      {test: TestInterrupted},
	"killed, then cleanup":      {test: TestKilled},
	"too many open runs":        {test: TestOpenRuns},
	"foreign names":             {foreign: true},
	"secret in an answer":       {want: "unknown line", waits: true},
	"other version":             {want: "does not have the version", waits: true, only: "--version"},
}

// TestCommonFaults does the complete list of the common faults on the good run of each case.
func TestCommonFaults(t *testing.T) { cases(t, commonFaults) }

func commonFaults(t *testing.T, c Spec) {
	good := newFake()
	if _, err := driver(good).Run(t.Context(), root(t), c); err != nil {
		t.Fatal(err)
	}
	standin.Each(t, common, func(t *testing.T, x standin.Fault, e expected) {
		switch {
		case x.Own != (e.test != nil):
			t.Fatal("a test of the tool must plant exactly the faults that the account cannot plant")
		case x.Own:
			t.Skip("a different test of this tool has it")
		case x.Name == "volume stays attached" && !c.restores():
			t.Skip("this case does not stop the app before a restore")
		case x.Zone && !c.backups():
			t.Skip("this case has no zone")
		}
		t.Parallel()
		f := newFake()
		x.Plant(f.Account)
		d := driver(f)
		var shown strings.Builder // What the operator sees.
		d.Log = func(line string) { shown.WriteString(line + "\n") }
		if e.waits {
			d.Time.Ready, d.Time.Gone = time.Second, time.Second
		}
		s, err := d.Run(t.Context(), root(t), c)
		fmt.Fprint(&shown, err)
		if text := shown.String(); strings.Contains(text, hunter) || strings.Contains(text, fakeKey) || d.Leaks(text) {
			t.Error("the error or the log shows a secret")
		}
		sent := func(f *fake, command string) (n int) {
			for _, call := range f.Calls {
				if strings.HasPrefix(call, command+" ") {
					n++
				}
			}
			return n
		}
		switch {
		case e.want != "":
			if err == nil || s.Result != "fail" || !strings.Contains(err.Error(), e.want) || e.open != (s.Cleanup == "incomplete") {
				t.Fatalf("%s, cleanup %s: %v", s.Result, s.Cleanup, err)
			}
		case err != nil:
			t.Fatal(err)
		case e.again != "" && sent(f, e.again) != sent(good, e.again)+1:
			t.Errorf("%s: %d times, and %d without the fault", e.again, sent(f, e.again), sent(good, e.again))
		case e.foreign && len(f.Foreign) != len(good.Foreign)+sent(good, "apps delete")+sent(good, "storage zones delete"), e.again == "" && !e.foreign:
			t.Error("nothing shows the fault")
		}
		if e.only != "" && slices.ContainsFunc(f.Calls, func(call string) bool { return call != e.only }) {
			t.Errorf("more than %s: %q", e.only, f.Calls)
		}
		for _, command := range []string{"apps deploy", "storage zones create"} {
			if sent(f, command) > sent(good, command) {
				t.Errorf("a creation repeats: %s", command)
			}
		}
		if !e.open {
			clean(t, f, d)
			return
		}
		if l, err := base.Load[Config](d.dir); err != nil || l.Closed {
			t.Errorf("the ledger is closed: %v", err)
		}
		safe(t, f, d)
	})
}

// onlyIn has the faults that only some cases can see.
var onlyIn = func() map[string][]string {
	m := map[string][]string{"same content": {Plain, Backups, Crashes}, "no new start": {Crashes}, "lost in the crash": {Outages, Crashes}, "lost confirmed row": {Outages, Crashes}, "other row for a lost one": {Outages, Crashes}, "no crash": {Outages, Crashes},
		"no wait": {Outages}, "open again": {Outages}, "file missing": {Outages, FirstUpdate, FirstRollback},
		"wrong start": {Backups}, "started again on the target": {FirstRollback}, "no TLS state": {Backups}, "unexpected TLS": {Backups}}
	for _, name := range []string{"different chain", "old MP325", "plain repository", "broken chain", "missing MP325"} {
		m[name] = []string{Legacy}
	}
	for _, name := range []string{"source volume", "wrong restore database", "early restore", "no refusal", "wrong approval", "lost on restore", "no restore"} {
		m[name] = []string{Legacy, FirstUpdate, FirstRollback}
	}
	for _, name := range []string{"not paused", "already complete", "no new backup", "missing full", "failed full", "stale full", "not full", "other base", "no moment", "no restored backup", "other restored backup", "started again at the end", "no interrupted backup", "two interrupted backups"} {
		m[name] = []string{FirstUpdate, FirstRollback}
	}
	for _, name := range []string{"backups stop", "backup fails", "old backup", "at risk", "gap", "silent app", "no app after the change"} {
		m[name] = []string{Backups, Outages, Crashes}
	}
	return m
}()

// TestNotProvenCleanup shows that an unknown volume or a remaining app keeps the run
// open.
func TestNotProvenCleanup(t *testing.T) {
	for _, x := range []struct {
		fault string
		at    int
		want  string
	}{
		{"app stays", 2, "NOT REMOVED"},
		{"new volume", 2, "different volume"},
		{"second volume", 1, "second or a different volume"},
		{"second volume", 2, "second or a different volume"},
		{"zone stays", 1, "NOT REMOVED"},
	} {
		t.Run(fmt.Sprint(x.fault, x.at), func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.Fault, f.At = x.fault, x.at
			d := driver(f)
			c := spec(t)
			c.Case = Backups
			s, err := d.Run(t.Context(), root(t), c)
			if err == nil || s.Result != "fail" || s.Cleanup != "incomplete" || !strings.Contains(err.Error(), x.want) {
				t.Fatalf("%s %v", s.Cleanup, err)
			}
			if l, err := base.Load[Config](d.dir); err != nil || l.Closed {
				t.Errorf("the ledger is closed: %v", err)
			}
			safe(t, f, d)
		})
	}
}

// TestRestoreAppStays has a restore app that stays, but the source is gone. The result
// must show the incomplete cleanup and the command for both apps.
func TestRestoreAppStays(t *testing.T) {
	cases(t, func(t *testing.T, c Spec) {
		if !c.restores() {
			t.Skip("this case has no restore app")
		}
		f := newFake()
		d := driver(f)
		d.Time.Gone = time.Second
		f.Hook = func(call string) {
			if strings.HasPrefix(call, "apps delete ") {
				f.Fault = "app stays"
				if strings.Contains(call, "--id "+d.Book.App.ID+" ") {
					f.Fault = ""
				}
			}
		}
		s, err := d.Run(t.Context(), root(t), c)
		if err == nil || s.Result != "fail" || s.Cleanup != "incomplete" || !strings.Contains(err.Error(), "nativestart cleanup") {
			t.Errorf("%s, cleanup %s: %v", s.Result, s.Cleanup, err)
		}
		if !s.Ledger.Closed || d.recovery.Restore.Closed {
			t.Error("the source must be gone, and the restore app must stay")
		}
		safe(t, f, d)
	})
}

// TestLogsNeverDecide has logs that nobody can use. The run still passes, and says so.
func TestLogsNeverDecide(t *testing.T) {
	for fault, want := range map[string]string{"log form": "unknown form", "log error": "no answer", "log silent": "unclear"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.Fault = fault
			d := driver(f)
			s, err := d.Run(t.Context(), root(t), spec(t))
			if err != nil || len(s.Logs) != 3 || s.Logs[1].State != want {
				t.Errorf("%+v %v", s.Logs, err)
			}
			clean(t, f, d)
		})
	}
}

// TestRefusedStart has a new container that starts before the old one stops. The result
// counts the refusal, and only the end of the change decides.
func TestRefusedStart(t *testing.T) {
	f := newFake()
	f.Fault = "refused start"
	d := driver(f)
	s, err := d.Run(t.Context(), root(t), spec(t))
	if err != nil || len(s.Logs) != 3 || s.Logs[1].Refusals != 1 || s.Logs[2].Refusals != 2 || len(s.Events) != 7 {
		t.Errorf("%+v %+v %v", s.Logs, s.Events, err)
	}
	clean(t, f, d)
}

// TestLostAnswers has commands that work, but whose answer is lost. No deployment may
// repeat.
func TestLostAnswers(t *testing.T) {
	for lose, passes := range map[string]bool{"apps deploy": false, "generate_series(501": true, "create extension": true, "apps delete": true} {
		t.Run(lose, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.Lose = lose
			d := driver(f)
			if _, err := d.Run(t.Context(), root(t), spec(t)); passes != (err == nil) {
				t.Errorf("%v", err)
			}
			clean(t, f, d)
			if want := map[bool]int{true: 3, false: 1}[passes]; f.Deploys != want {
				t.Errorf("%d deployments", f.Deploys)
			}
		})
	}
}

// bent changes answers of the stand-in.
type bent struct {
	*fake
	bend func(call string, r *base.Reply)
}

func (b bent) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	r, err := b.fake.Run(ctx, dir, args)
	b.bend(strings.Join(args, " "), &r)
	return r, err
}

// TestOtherVersion replaces the CLI during the test. Nobody knows what the new one does, so the
// cleanup sends it nothing. It still deletes the secrets on this computer, also after a panic.
func TestOtherVersion(t *testing.T) {
	for _, stop := range []string{"nothing", "panic"} {
		t.Run(stop, func(t *testing.T) {
			f := newFake()
			d, c := driver(f), spec(t)
			c.Case, d.Time.Gone = Backups, 100*time.Millisecond
			d.CLI = bent{f, func(call string, r *base.Reply) {
				if call == "--version" && f.Deploys > 0 {
					r.Out = []byte("0.0.1 linux-x64\n")
				}
			}}
			f.Hook = func(call string) {
				if stop == "panic" && strings.HasPrefix(call, "apps console") {
					f.Hook = nil
					panic("stop")
				}
			}
			func() {
				defer func() { recover() }()
				d.Run(t.Context(), root(t), c)
			}()
			first := slices.Index(f.Calls[1:], "--version") + 1
			if first == 0 || slices.ContainsFunc(f.Calls[first:], func(call string) bool { return call != "--version" }) {
				t.Errorf("commands for the unknown CLI: %q", f.Calls[first:])
			}
			var s Summary
			text, _ := os.ReadFile(filepath.Join(d.dir, ResultFile))
			if json.Unmarshal(text, &s) != nil || s.Result != "fail" || s.Cleanup != "incomplete" || !strings.Contains(s.Problems, "the CLI does not have the known version, so the cleanup") {
				t.Errorf("%s", text)
			}
			if _, err := os.Stat(filepath.Join(d.dir, base.PrivateDir)); !os.IsNotExist(err) {
				t.Errorf("the private folder is still there: %v", err)
			}
			// With the known version, a new process removes everything.
			again := driver(f)
			again.open(d.dir, nil)
			if err := again.Cleanup(t.Context()); err != nil {
				t.Fatal(err)
			}
			clean(t, f, d)
		})
	}
}

// TestFailedLook has a good answer about the app, but the CLI reports a failure.
func TestFailedLook(t *testing.T) {
	f := newFake()
	d := driver(f)
	d.Time.Ready = 100 * time.Millisecond
	d.CLI = bent{f, func(call string, r *base.Reply) {
		if strings.HasPrefix(call, "api GET /mc/apps/SIM1 ") {
			r.Code = 1
		}
	}}
	if _, err := d.Run(t.Context(), root(t), spec(t)); err == nil || !strings.Contains(err.Error(), "ended with the code 1") {
		t.Error(err)
	}
	clean(t, f, d)
}

// TestInterrupted stops the run at each command. The cleanup still removes everything.
func TestInterrupted(t *testing.T) { cases(t, interrupted) }

func interrupted(t *testing.T, c Spec) {
	f := newFake()
	if _, err := driver(f).Run(t.Context(), root(t), c); err != nil {
		t.Fatal(err)
	}
	for i := range f.Calls {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			f := newFake()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			n := 0
			f.Hook = func(string) {
				if n++; n == i+1 {
					cancel()
				}
			}
			d := driver(f)
			d.Run(ctx, root(t), c)
			if ctx.Err() == nil {
				t.Error("nothing stopped the run")
			}
			clean(t, f, d)
		})
	}
}

// TestKilled leaves a run directly before and after each change, like SIGKILL. The
// cleanup of the base needs only the folder, also for the zone.
func TestKilled(t *testing.T) { cases(t, killed) }

func killed(t *testing.T, c Spec) {
	f := newFake()
	if _, err := driver(f).Run(t.Context(), root(t), c); err != nil {
		t.Fatal(err)
	}
	changes := func(call string) bool {
		return strings.HasPrefix(call, "apps deploy") || strings.HasPrefix(call, "storage zones cre")
	}
	for at, call := range f.Calls {
		if !changes(call) && (at == 0 || !changes(f.Calls[at-1])) {
			continue
		}
		t.Run(fmt.Sprint(at+1), func(t *testing.T) {
			t.Parallel()
			f := newFake()
			d := driver(f)
			n := 0
			f.Hook = func(call string) {
				if n++; n == at+1 {
					panic("killed")
				}
			}
			func() {
				defer func() {
					if recover() != "killed" {
						t.Error("nothing killed the run")
					}
				}()
				// The cleanup of Run cannot happen after SIGKILL, so call the test alone.
				d.spec, d.result = c, &Summary{}
				dir, book, err := base.Reserve(root(t), c.config(c.Initial), d.Class)
				if err != nil {
					t.Error(err)
				}
				d.open(dir, book)
				d.test(t.Context())
			}()
			f.Hook = nil
			// The new process knows only the folder.
			again := driver(f)
			again.open(d.dir, nil)
			if err := again.Cleanup(t.Context()); err != nil {
				t.Fatal(err)
			}
			clean(t, f, d)
		})
	}
}

// TestRefusedProofs changes one thing in a good specification.
func TestRefusedProofs(t *testing.T) {
	good := spec(t)
	if err := good.Check(simulated, time.Now()); err != nil {
		t.Fatal(err)
	}
	with := func(change func(*persistenceRun)) func(*Spec) {
		return func(s *Spec) {
			c := canary(s.Target, "00000002", simulated)
			change(&c)
			s.Target.Canary = proof(t, c)
		}
	}
	index := []byte(`{"manifests": [{"digest": "` + good.Initial.digest() + `", "platform": {"os": "linux", "architecture": "amd64"}}]}`)
	for name, x := range map[string]struct {
		change func(*Spec)
		want   string
	}{
		"no rollback":         {func(s *Spec) { s.Rollback = "" }, "rollback"},
		"other rollback":      {func(s *Spec) { s.Rollback = s.Target.Name }, "rollback"},
		"same digest":         {func(s *Spec) { s.Target = s.Initial }, "same digest"},
		"index of same image": {func(s *Spec) { s.Target = image(t, "two", index, "00000002") }, "lead to the same image"},
		"placebo digest": {func(s *Spec) {
			s.Target.Name = platform.PublicRepository + ":two@sha256:" + strings.Repeat("ab", 32)
			s.Target.Canary = proof(t, canary(s.Target, "00000002", simulated))
		}, "does not have this digest"},
		"previous, wrong digest": {func(s *Spec) {
			s.Initial.Name = platform.PublicRepository + ":one@sha256:" + strings.Repeat("ab", 32)
			s.Rollback, s.Initial.Canary = s.Initial.Name, proof(t, canary(s.Initial, "00000001", simulated))
		}, "initial: the manifest does not have this digest"},
		"previous, other registry": {func(s *Spec) {
			s.Initial.Name = "registry.example/" + s.Initial.Name
			s.Rollback, s.Initial.Canary = s.Initial.Name, proof(t, canary(s.Initial, "00000001", simulated))
		}, "initial: target: each container needs"},
		"tag only":        {func(s *Spec) { s.Target.Name = platform.PublicRepository + ":two" }, "target"},
		"other package":   {func(s *Spec) { s.Target.Name = strings.Replace(s.Target.Name, "bunnyway", "other", 1) }, "target"},
		"empty image":     {func(s *Spec) { s.Target = image(t, "two", []byte(`{"config": {"digest": "a"}}`), "00000002") }, "exactly one image"},
		"region":          {func(s *Spec) { s.Region = "XX" }, "the region of a new run must be one of"},
		"no region":       {func(s *Spec) { s.Region = "" }, "the region of a new run must be one of"},
		"registry name":   {func(s *Spec) { s.Registry = "github" }, "the registry needs its number"},
		"previous, login": {func(s *Spec) { s.Initial.Anonymous = 401 }, "initial: there is no proof that a reader without a login"},
		"login":           {func(s *Spec) { s.Target.Anonymous = 401 }, "target: there is no proof that a reader without a login"},
		"unclear answer":  {func(s *Spec) { s.Target.Anonymous = 429 }, "target: there is no proof that a reader without a login"},
		"no manifest":     {func(s *Spec) { s.Target.Manifest = "" }, "target: the manifest is missing"},
		"old privacy":     {func(s *Spec) { s.Target.Checked = time.Now().Add(-25 * time.Hour) }, "24 hours"},
		"no canary":       {func(s *Spec) { s.Target.Canary = "" }, "no result"},
		"other canary":    {func(s *Spec) { s.Target.Canary = s.Initial.Canary }, "different image"},
		"same run":        {with(func(c *persistenceRun) { c.Ledger.Run = "00000001" }), "same persistence run"},
		"failed canary":   {with(func(c *persistenceRun) { c.Result = "fail" }), "did not pass"},
		"open canary":     {with(func(c *persistenceRun) { c.Ledger.Closed = false }), "complete cleanup"},
		"other track":     {with(func(c *persistenceRun) { c.Track = "sidecar" }), "not from a persistence run"},
		"other registry":  {with(func(c *persistenceRun) { c.Ledger.Config.Registry = "42" }), "registry"},
		"other class":     {with(func(c *persistenceRun) { c.Class = "local-image" }), "class"},
		"option as value": {func(s *Spec) { s.Profile = "--api-key" }, "target"},
	} {
		s := good
		x.change(&s)
		if err := s.Check(simulated, time.Now()); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A simulation is no proof for the platform, and starts no command there.
	f := newFake()
	d := driver(f)
	d.Class = base.ClassPlatform
	if _, err := d.Run(t.Context(), root(t), good); err == nil || !strings.Contains(err.Error(), "class simulated") || len(f.Calls) > 0 {
		t.Errorf("%v, %d commands", err, len(f.Calls))
	}
}

func TestOpenRuns(t *testing.T) {
	dir, s := root(t), spec(t)
	for range 3 {
		if _, _, err := base.Reserve(dir, s.config(s.Initial), simulated); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := base.Reserve(dir, s.config(s.Initial), simulated); err == nil || !strings.Contains(err.Error(), "open") {
		t.Errorf("a run too many: %v", err)
	}
	// The tool itself refuses it too, before its first command.
	for _, name := range Cases {
		f, c := newFake(), s
		c.Case = name
		if _, err := driver(f).Run(t.Context(), dir, c); err == nil || !strings.Contains(err.Error(), "open") || len(f.Calls) > 0 {
			t.Errorf("%s: a run too many: %v, %d commands", name, err, len(f.Calls))
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if l, err := base.Load[Config](filepath.Join(dir, e.Name())); err == nil {
			l.Closed = true
			l.Save(filepath.Join(dir, e.Name()))
		}
	}
	if _, _, err := base.Reserve(dir, s.config(s.Initial), simulated); err != nil {
		t.Errorf("after closed runs: %v", err)
	}
	// One run is open now. Runs of a different tool count too, also with other settings.
	for _, run := range []string{"4cb69fba", "4cb69fbb"} {
		text, err := os.ReadFile("../reliability/testdata/old/open/ledger.json")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, run), 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, run, ledgerFile)
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(text), "4cb69fba", run)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := base.Reserve(dir, s.config(s.Initial), simulated); err == nil || !strings.Contains(err.Error(), "open") {
		t.Errorf("a run too many, with runs of a different tool: %v", err)
	}
	// These names are not from the run, and this kind is wrong, so nobody knows what the run has.
	path := filepath.Join(dir, "4cb69fba", ledgerFile)
	text, _ := os.ReadFile(path)
	for old, wrong := range map[string]string{"mpg-rel-4cb69fba-": "mpg-rel-4cb69fbb-", `"kind": "zone"`: `"kind": "volume"`} {
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(text), old, wrong)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := base.Reserve(dir, s.config(s.Initial), simulated); err == nil || !strings.Contains(err.Error(), "damaged: 4cb69fba") {
			t.Errorf("%s: %v", wrong, err)
		}
	}
	os.WriteFile(filepath.Join(filepath.Dir(dir), ".env"), nil, 0o600)
	if base.SafeRoot(dir, base.ClassPlatform) == nil {
		t.Error("a folder below .env")
	}
}

// TestPermitted has commands that the driver never sends.
func TestPermitted(t *testing.T) {
	d := driver(newFake())
	d.spec = spec(t)
	d.open(root(t), base.NewLedger(d.spec.config(d.spec.Initial), "0123abcd", simulated))
	d.Book.App = &base.Resource{State: base.Owned, ID: "SIM1", Pod: "pod-1"}
	for _, call := range []string{"apps delete --id SIM1 --force", "apps undeploy --id SIM1 --force", "apps show --id foreign1", "api GET /mc/apps/foreign1",
		"api GET /mc/apps/foreign1/logs?search=MP201&limit=100", "api GET /mc/apps/SIM1/logs", "api GET /mc/apps/SIM1/logs?search=password&limit=100",
		"api DELETE /mc/apps/SIM1", "apps env list --id SIM1", "storage zones list"} {
		if d.permitted(base.EmptyDir, append(strings.Fields(call), "--profile", "SIMULATED", "--output", "json")) {
			t.Errorf("permitted: %s", call)
		}
	}
	if d.permitted(base.AppDir, d.deployArgs()) {
		t.Error("a deployment without a saved intent")
	}
	if !d.permitted(base.EmptyDir, d.logArgs("MP201")) || d.permitted(base.AppDir, d.logArgs("MP201")) {
		t.Error("the exact request for the log")
	}
}

func TestCount(t *testing.T) {
	const want = "[magic] INFO MP215:"
	for answer, n := range map[string]int{
		`{"items": [{"message": {"a": "[magic] INFO MP215: b", "b": 1}}, {"message": {"a": "c"}}]}`: 1,
		`[]`: 0, `{"items": [{"m": "a\n[magic] INFO MP215: b\n[magic] INFO MP215: c"}, {"m": "2026 [magic] INFO MP215: d"}]}`: 3,
		`{"search": "MP215"}`: 0, `{"[magic] INFO MP215:": 1}`: 0,
		`null`: -1, `"[magic] INFO MP215:"`: -1, `hunter2`: -1, `[] []`: -1, ``: -1,
	} {
		got, err := count([]byte(answer), want)
		if n < 0 && (err == nil || strings.Contains(err.Error(), "hunter2")) || n >= 0 && (err != nil || got != n) {
			t.Errorf("%s: %d %v", answer, got, err)
		}
	}
}

// TestScripts runs the scripts in a real bash with stand-ins for the programs of the
// image. The SQL runs in real_test.go.
func TestScripts(t *testing.T) {
	bin := t.TempDir()
	for name, script := range map[string]string{
		"psql":           "#!/bin/bash\nprintf '%s\\n' \"$@\"",
		"dpkg-query":     "#!/bin/bash\necho postgresql-19 19.1",
		"magic-postgres": "#!/bin/bash\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, x := range map[string]struct{ script, want string }{
		"ready":      {readyScript, "select 'ready=' || 42 where current_setting('data_directory') not like '%.creating'"},
		"alive":      {aliveScript, "select 'alive=' || (count(*) > 0) from update_beats where at > clock_timestamp() - interval '10 seconds'"},
		"write":      {facts.WriteScript("0123abcd", 1, 5), "insert into update_rows select n, md5('0123abcd:' || n) from generate_series(1, 5) n"},
		"facts":      {startScript + facts.Script, "select 'ask_vector=' || (select n from update_vector order by v <-> '[500,500,7]' limit 1)"},
		"extensions": {facts.InstallScript, "create index on update_trgm using gin (w gin_trgm_ops)"},
	} {
		cmd := exec.Command("bash", "-c", framed(x.script))
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
		out, err := cmd.Output()
		text := string(out)
		if err != nil || !strings.HasPrefix(text, begin+"\n") || !strings.HasSuffix(text, "\n@update exit=0\n") || !strings.Contains(text, "\n"+x.want+"\n") {
			t.Errorf("%s: %v\n%s", name, err, text)
		}
		if name == "facts" && !regexp.MustCompile(`(?m)^container=[0-9]{10}\nbuild=[0-9a-f]{64}$`).MatchString(text) {
			t.Errorf("no start or no build:\n%s", text)
		}
	}
}
