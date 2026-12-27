package update

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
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

// canary is an invented result of the package reliability.
func canary(i Image, run, class string) reliability.Summary {
	return reliability.Summary{Result: "pass", Track: reliability.Persistence, Class: class, Cleanup: "complete",
		Passed: []reliability.Step{{Name: "Write rows"}},
		Ledger: &reliability.Ledger{Run: run, Class: class, Closed: true,
			Config: reliability.Config{Track: reliability.Persistence, Profile: "SIMULATED", Registry: i.Registry, Image: i.Name, Minutes: 45, Allowance: 2},
			App:    &reliability.Resource{Kind: platform.App, State: reliability.Gone, ID: "SIM", Volume: "volume"}}}
}

// image is on Docker Hub, except the image one: it is an older one from the private registry.
func image(t *testing.T, name string, manifest []byte, run string) Image {
	t.Helper()
	i := Image{Name: fmt.Sprintf("%s:%s@sha256:%x", platform.PublicRepository, name, sha256.Sum256(manifest)), Registry: "7",
		Manifest: write(t, "manifest", manifest), Anonymous: 200, Checked: time.Now().Add(-time.Hour)}
	if name == "one" {
		i.Name, i.Registry, i.Anonymous = strings.Replace(i.Name, platform.PublicRepository, platform.Repository, 1), "1249", 401
	}
	i.Canary = proof(t, canary(i, run, simulated))
	return i
}

func proof(t *testing.T, s reliability.Summary) string {
	t.Helper()
	text, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return write(t, "summary.json", text)
}

func spec(t *testing.T) Spec {
	t.Helper()
	s := Spec{Case: Plain, Profile: "SIMULATED", Minutes: 5, Allowance: 2,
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
	fast := host.Normal
	// Ready and Gone are long enough for a busy computer. Only a fault waits for them.
	fast.Poll, fast.Late, fast.Ready, fast.Gone = 5*time.Millisecond, 100*time.Millisecond, 3*time.Second, 3*time.Second
	return &Driver{CLI: f, Class: simulated, Time: fast, Log: func(string) {}}
}

// safe proves that no secret is in a command or on the disk, and that no command
// changed a foreign app.
func safe(t *testing.T, f *fake, dir string, secrets []string) {
	t.Helper()
	all := strings.Join(f.calls, "\n")
	filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			text, _ := os.ReadFile(path)
			all += string(text)
		}
		return nil
	})
	for _, s := range append([]string{hunter, fakeKey}, secrets...) {
		if strings.Contains(all, s) {
			t.Error("a secret is in a command or in the folder")
		}
	}
	if m := regexp.MustCompile(`(?m)^(apps|storage zones) (undeploy|delete|console|credentials).*(foreign1| 11 ).*$`).FindString(all); m != "" {
		t.Errorf("a foreign app is in %q", m)
	}
}

func clean(t *testing.T, f *fake, d *Driver) {
	t.Helper()
	if len(f.apps) != 1 || f.apps[0].id != "foreign1" {
		t.Errorf("left: %d apps", len(f.apps))
	}
	if len(f.zones) != 1 || f.zones["11"] == "" {
		t.Errorf("left: zones %v", f.zones)
	}
	if l, err := loadLedger(d.dir); err != nil || !l.Closed || l.App.State != reliability.Gone && l.App.State != reliability.Planned {
		t.Errorf("the ledger is open: %v", err)
	}
	safe(t, f, d.dir, d.secrets)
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
	if json.Unmarshal(text, &s) != nil || s.Result != "pass" || s.Case != c.Case || s.Cleanup != "complete" || s.Class != simulated || len(s.Changes) != 2 || len(s.Passed) != steps {
		t.Fatalf("%s", text)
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
			for _, call := range f.calls {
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
		{"no effect", 2, "with this digest"},
		{"no effect", 3, "with this digest"},
		{"same content", 2, "same program"},
		{"wrong content", 3, "content of the initial image"},
		{"other registry", 2, "this registry"},
		{"old registry", 2, "this registry"},
		{"old registry", 3, "this registry"},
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
		if ok && !slices.Contains(only, c.Case) || x.at == 3 && c.Case == Outages {
			continue
		}
		t.Run(fmt.Sprint(x.fault, x.at), func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.fault, f.at = x.fault, x.at
			d := driver(f)
			s, err := d.Run(t.Context(), root(t), c)
			if err == nil || s.Result != "fail" || !strings.Contains(err.Error(), x.want) || strings.Contains(err.Error(), hunter) {
				t.Fatalf("%s %v", s.Result, err)
			}
			clean(t, f, d)
		})
	}
}

// onlyIn has the faults that only some cases can see.
var onlyIn = func() map[string][]string {
	m := map[string][]string{"same content": {Plain, Backups, Crashes}, "no new start": {Crashes}, "lost in the crash": {Outages, Crashes}, "lost confirmed row": {Outages, Crashes}, "other row for a lost one": {Outages, Crashes}, "no crash": {Outages, Crashes},
		"no wait": {Outages}, "open again": {Outages}, "file missing": {Outages}}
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
			f.fault, f.at = x.fault, x.at
			d := driver(f)
			c := spec(t)
			c.Case = Backups
			s, err := d.Run(t.Context(), root(t), c)
			if err == nil || s.Result != "fail" || s.Cleanup != "incomplete" || !strings.Contains(err.Error(), x.want) {
				t.Fatalf("%s %v", s.Cleanup, err)
			}
			if l, err := loadLedger(d.dir); err != nil || l.Closed {
				t.Errorf("the ledger is closed: %v", err)
			}
			safe(t, f, d.dir, d.secrets)
		})
	}
}

// TestLogsNeverDecide has logs that nobody can use. The run still passes, and says so.
func TestLogsNeverDecide(t *testing.T) {
	for fault, want := range map[string]string{"log form": "unknown form", "log error": "no answer", "log silent": "unclear"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.fault = fault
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
	f.fault = "refused start"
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
			f.lose = lose
			d := driver(f)
			if _, err := d.Run(t.Context(), root(t), spec(t)); passes != (err == nil) {
				t.Errorf("%v", err)
			}
			clean(t, f, d)
			if want := map[bool]int{true: 3, false: 1}[passes]; f.deploys != want {
				t.Errorf("%d deployments", f.deploys)
			}
		})
	}
}

// TestInterrupted stops the run at each command. The cleanup still removes everything.
func TestInterrupted(t *testing.T) { cases(t, interrupted) }

func interrupted(t *testing.T, c Spec) {
	f := newFake()
	if _, err := driver(f).Run(t.Context(), root(t), c); err != nil {
		t.Fatal(err)
	}
	for i := range f.calls {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			f := newFake()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			n := 0
			f.hook = func(string) {
				if n++; n == i+1 {
					cancel()
				}
			}
			d := driver(f)
			d.Run(ctx, root(t), c)
			clean(t, f, d)
		})
	}
}

// TestKilled leaves a run directly before and after each change, like SIGKILL. The
// package reliability cleans up with only the folder, also the zone.
func TestKilled(t *testing.T) { cases(t, killed) }

func killed(t *testing.T, c Spec) {
	f := newFake()
	if _, err := driver(f).Run(t.Context(), root(t), c); err != nil {
		t.Fatal(err)
	}
	changes := func(call string) bool {
		return strings.HasPrefix(call, "apps deploy") || strings.HasPrefix(call, "storage zones cre")
	}
	for at, call := range f.calls {
		if !changes(call) && (at == 0 || !changes(f.calls[at-1])) {
			continue
		}
		t.Run(fmt.Sprint(at+1), func(t *testing.T) {
			t.Parallel()
			f := newFake()
			d := driver(f)
			n := 0
			f.hook = func(call string) {
				if n++; n == at+1 {
					panic("killed")
				}
			}
			func() {
				defer func() { recover() }()
				// The cleanup of Run cannot happen after SIGKILL, so call the test alone.
				d.spec, d.result = c, &Summary{}
				var err error
				if d.dir, d.book, err = reserve(root(t), d.spec, d.Class); err != nil {
					t.Error(err)
				}
				d.test(t.Context())
			}()
			f.hook = nil
			again := reliability.Driver{CLI: f, Class: simulated, Time: d.Time, Shape: host.Recorded, Log: func(string) {}}
			if err := again.Cleanup(t.Context(), d.dir); err != nil {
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
	short := good
	short.Initial.Manifest = ""
	if err := short.Check(simulated, time.Now()); err != nil {
		t.Errorf("without the manifest of the private image: %v", err)
	}
	with := func(change func(*reliability.Summary)) func(*Spec) {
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
		"tag only":        {func(s *Spec) { s.Target.Name = platform.PublicRepository + ":two" }, "target"},
		"other package":   {func(s *Spec) { s.Target.Name = strings.Replace(s.Target.Name, "bunnyway", "other", 1) }, "target"},
		"empty image":     {func(s *Spec) { s.Target = image(t, "two", []byte(`{"config": {"digest": "a"}}`), "00000002") }, "exactly one image"},
		"registry name":   {func(s *Spec) { s.Target.Registry = "github" }, "target: the registry needs its number"},
		"no old registry": {func(s *Spec) { s.Initial.Registry = "" }, "initial: the registry needs its number"},
		"public package":  {func(s *Spec) { s.Initial.Anonymous = 200 }, "initial: there is no proof that the package is private"},
		"unclear package": {func(s *Spec) { s.Initial.Anonymous = 500 }, "initial: there is no proof that the package is private"},
		"login":           {func(s *Spec) { s.Target.Anonymous = 401 }, "target: there is no proof that a reader without a login"},
		"unclear answer":  {func(s *Spec) { s.Target.Anonymous = 429 }, "target: there is no proof that a reader without a login"},
		"no manifest":     {func(s *Spec) { s.Target.Manifest = "" }, "target: there is no proof that a reader without a login"},
		"old privacy":     {func(s *Spec) { s.Target.Checked = time.Now().Add(-25 * time.Hour) }, "24 hours"},
		"no canary":       {func(s *Spec) { s.Target.Canary = "" }, "no result"},
		"other canary":    {func(s *Spec) { s.Target.Canary = s.Initial.Canary }, "different image"},
		"same run":        {with(func(c *reliability.Summary) { c.Ledger.Run = "00000001" }), "same persistence run"},
		"failed canary":   {with(func(c *reliability.Summary) { c.Result = "fail" }), "did not pass"},
		"open canary":     {with(func(c *reliability.Summary) { c.Ledger.Closed = false }), "complete cleanup"},
		"other track":     {with(func(c *reliability.Summary) { c.Track = reliability.Sidecar }), "not from a persistence run"},
		"other registry":  {with(func(c *reliability.Summary) { c.Ledger.Config.Registry = "1249" }), "registry"},
		"other class":     {with(func(c *reliability.Summary) { c.Class = "local-image" }), "class"},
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
	d.Class = reliability.ClassPlatform
	if _, err := d.Run(t.Context(), root(t), good); err == nil || !strings.Contains(err.Error(), "class simulated") || len(f.calls) > 0 {
		t.Errorf("%v, %d commands", err, len(f.calls))
	}
}

func TestOpenRuns(t *testing.T) {
	dir, s := root(t), spec(t)
	for range maxOpen {
		if _, _, err := reserve(dir, s, simulated); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := reserve(dir, s, simulated); err == nil || !strings.Contains(err.Error(), "open") {
		t.Errorf("a run too many: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if l, err := loadLedger(filepath.Join(dir, e.Name())); err == nil {
			l.Closed = true
			save(filepath.Join(dir, e.Name(), ledgerFile), l)
		}
	}
	if _, _, err := reserve(dir, s, simulated); err != nil {
		t.Errorf("after closed runs: %v", err)
	}
	os.WriteFile(filepath.Join(filepath.Dir(dir), ".env"), nil, 0o600)
	if safeRoot(dir, reliability.ClassPlatform) == nil {
		t.Error("a folder below .env")
	}
}

// TestPermitted has commands that the driver never sends.
func TestPermitted(t *testing.T) {
	d := driver(newFake())
	d.spec = spec(t)
	d.book = &reliability.Ledger{App: &reliability.Resource{State: reliability.Owned, ID: "SIM1", Pod: "pod-1"}}
	for _, call := range []string{"apps delete --id SIM1 --force", "apps undeploy --id SIM1 --force", "apps show --id foreign1", "api GET /mc/apps/foreign1",
		"api GET /mc/apps/foreign1/logs?search=MP201&limit=100", "api GET /mc/apps/SIM1/logs", "api GET /mc/apps/SIM1/logs?search=password&limit=100",
		"api DELETE /mc/apps/SIM1", "apps env list --id SIM1", "storage zones list"} {
		if d.permitted(emptyDir, append(strings.Fields(call), "--profile", "SIMULATED", "--output", "json")) {
			t.Errorf("permitted: %s", call)
		}
	}
	if d.permitted(appDir, d.deployArgs()) {
		t.Error("a deployment without a saved intent")
	}
	if !d.permitted(emptyDir, d.logArgs("MP201")) || d.permitted(appDir, d.logArgs("MP201")) {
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
		"write":      {WriteScript("0123abcd", 1, 5), "insert into update_rows select n, md5('0123abcd:' || n) from generate_series(1, 5) n"},
		"facts":      {startScript + FactsScript, "select 'ask_vector=' || (select n from update_vector order by v <-> '[500,500,7]' limit 1)"},
		"extensions": {ExtensionScript, "create index on update_trgm using gin (w gin_trgm_ops)"},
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
