package recoveryguard

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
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

func config() Config {
	return Config{Profile: "SIMULATED", Registry: "42", Region: platform.Regions[0].Apps, Minutes: 5, Allowance: 2,
		Image: platform.PublicRepository + ":simulated@sha256:" + strings.Repeat("ab", 32)}
}

func root(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "root")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// short is only for a test that waits for the end of a limit. All other limits only stop a
// test that hangs.
const short = 5 * time.Second

func driver(f *fake) *Driver {
	fast := host.Normal
	fast.Poll, fast.Late, fast.Ready, fast.Gone = time.Millisecond, 100*time.Millisecond, 2*time.Minute, 2*time.Minute
	return &Driver{CLI: f, Class: "simulated", Time: fast, Log: func(string) {}, RemoveDocker: func(string) error { return nil }}
}

// safe proves that no secret left the private folder, and that no command changed a
// foreign resource.
func safe(t *testing.T, f *fake, d *Driver) {
	t.Helper()
	all := strings.Join(f.calls, "\n")
	filepath.WalkDir(filepath.Dir(d.source.dir), func(path string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			text, _ := os.ReadFile(path)
			all += string(text)
		}
		return nil
	})
	for _, s := range append([]string{fakeKey, hunter}, d.secrets...) {
		if strings.Contains(all, s) {
			t.Error("a secret is in a command or in the folder")
		}
	}
	if m := regexp.MustCompile(`(?m)^(apps|storage zones) (undeploy|delete|console|deploy|create).*(foreign1| 11 |production).*$`).FindString(all); m != "" {
		t.Errorf("a foreign resource is in %q", m)
	}
}

func clean(t *testing.T, f *fake, d *Driver) {
	t.Helper()
	if left := f.left(); !slices.Equal(left, []string{"production-app", "production-zone"}) {
		t.Errorf("left: %q", left)
	}
	for _, u := range d.units {
		if l, err := loadLedger(u.dir); err != nil || !l.Closed {
			t.Errorf("a ledger is open: %v", err)
		}
	}
	if i := slices.IndexFunc(f.regions, func(r string) bool { return r != d.config.Region.Code() }); i >= 0 {
		t.Errorf("an app was deployed in %s", f.regions[i])
	}
	if zone, _ := d.config.Region.New(); f.place != "" && f.place != zone {
		t.Errorf("the zone is in %s, and not in %s", f.place, zone)
	}
	safe(t, f, d)
}

// TestSetting has a setting with only one region, and its zone in a different one.
func TestSetting(t *testing.T) {
	c, before := config(), platform.Regions
	platform.Regions = []platform.Region{{Apps: "XA", Zone: "XB"}}
	t.Cleanup(func() { platform.Regions = before })
	if err := c.Check(); err == nil || !strings.Contains(err.Error(), "must be one of [XA]") {
		t.Errorf("a region that is not in the setting: got %v", err)
	}
	c.Region = "XA"
	f := newFake()
	d := driver(f)
	if _, err := d.Run(t.Context(), root(t), c); err != nil || f.place != "XB" {
		t.Fatalf("the zone is in %q: %v", f.place, err)
	}
	clean(t, f, d)

	of, r := deletionRun(t, "")
	if _, err := r.Run(t.Context(), root(t), c); err != nil || of.place != "XB" {
		t.Fatalf("the zone is in %q: %v", of.place, err)
	}
	clean(t, of, r.Driver)
}

func TestRun(t *testing.T) {
	f := newFake()
	d := driver(f)
	s, err := d.Run(t.Context(), root(t), config())
	if err != nil || s.Result != "pass" || len(s.Passed) != 8 {
		t.Fatalf("%+v %v", s, err)
	}
	clean(t, f, d)
	saved, _ := os.ReadFile(filepath.Join(d.source.dir, ResultFile))
	var back Summary
	if json.Unmarshal(saved, &back) != nil || back.Class != "simulated" || back.Refusal != "MP401" || back.Restore != "not-tested" ||
		back.Takeover != "not-tested" || back.Fencing != "not-claimed" || back.Cleanup != "complete" {
		t.Errorf("%s", saved)
	}
	// The source stops before the guard app exists, and nobody deploys twice.
	all := strings.Join(f.calls, "\n")
	if strings.Count(all, "apps deploy") != 2 || strings.Index(all, "apps undeploy") > strings.LastIndex(all, "apps deploy") {
		t.Error("wrong order")
	}
}

// TestFaults breaks one fact at a time. Each one must fail the run, and leave nothing.
func TestFaults(t *testing.T) {
	for fault, want := range map[string]string{
		"pull zone":            "pull zone",
		"public":               "no endpoint",
		"no backup":            "no first backup",
		"attached":             "still attached",
		"same volume":          "volume of the source",
		"not idle":             "BLOCKED",
		"not empty":            "not empty",
		"noisy S3":             "no quiet S3",
		"creates":              "CREATED FILES",
		"port":                 "PORT WAS OPEN",
		"writes to S3":         "S3 CHANGED",
		"changes the backup":   "EXISTING BACKUP CHANGED",
		"left process":         "still runs",
		"other refusal":        "refused=MP307",
		"wrong reason":         "refuses with MP304",
		"creates in an outage": "CREATED FILES",
		"blind":                "no file in S3",
		"old place":            "EXISTING BACKUP CHANGED",
	} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.fault = fault
			d := driver(f)
			if slices.Contains([]string{"no backup", "attached", "noisy S3"}, fault) {
				d.Time.Ready = short
			}
			s, err := d.Run(t.Context(), root(t), config())
			if err == nil || s.Result != "fail" || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), hunter) {
				t.Fatalf("%s %v", s.Result, err)
			}
			clean(t, f, d)
		})
	}
}

func TestNotProvenCleanup(t *testing.T) {
	for _, fault := range []string{"app stays", "zone stays"} {
		f := newFake()
		f.fault = fault
		d := driver(f)
		d.Time.Gone = short / 5 // It ends three times.
		s, err := d.Run(t.Context(), root(t), config())
		if err == nil || s.Cleanup != "incomplete" || !strings.Contains(err.Error(), "recoveryguard cleanup -dir") {
			t.Errorf("%s: %s %v", fault, s.Cleanup, err)
		}
		// The same folders work again later.
		f.fault = ""
		if err := errors.Join(d.Cleanup(t.Context(), d.guard.dir), d.Cleanup(t.Context(), d.source.dir)); err != nil {
			t.Error(err)
		}
		clean(t, f, d)
	}
}

// TestLostAnswers has changes that work, but whose answer is lost. Nothing repeats a
// creation or a start of the image.
func TestLostAnswers(t *testing.T) {
	for _, lose := range []string{"storage zones create", "apps deploy", "apps undeploy", "S3_SECRET_KEY=not"} {
		f := newFake()
		f.lose = lose
		d := driver(f)
		if _, err := d.Run(t.Context(), root(t), config()); err == nil {
			t.Errorf("%s: passed", lose)
		}
		clean(t, f, d)
		if n := strings.Count(strings.Join(f.calls, "\n"), lose); n > 1 && lose != "apps undeploy" { // The cleanup stops it too.
			t.Errorf("%s: %d times", lose, n)
		}
	}
}

// TestInterrupted stops the run at each command. The cleanup still removes everything.
func TestInterrupted(t *testing.T) {
	f := newFake()
	if _, err := driver(f).Run(t.Context(), root(t), config()); err != nil {
		t.Fatal(err)
	}
	for i := range f.calls {
		f := newFake()
		ctx, cancel := context.WithCancel(t.Context())
		n := 0
		f.hook = func(string) {
			if n++; n == i+1 {
				cancel()
			}
		}
		d := driver(f)
		d.Run(ctx, root(t), config())
		clean(t, f, d)
		cancel()
	}
}

// TestKilled leaves a run at a creation, like SIGKILL, and uses only its two folders.
func TestKilled(t *testing.T) {
	for _, at := range []int{1, 2} {
		f := newFake()
		d := driver(f)
		dir, n := root(t), 0
		saved := filepath.Join(t.TempDir(), "saved")
		f.hook = func(call string) {
			if strings.HasPrefix(call, "apps deploy") {
				if n++; n == at {
					os.CopyFS(saved, os.DirFS(dir))
					panic("killed")
				}
			}
		}
		func() {
			defer func() { recover() }()
			if err := d.reserve(dir, config(), 2); err != nil {
				t.Error(err)
			}
			d.test(t.Context())
		}()
		f.hook = nil
		d.source.dir, d.guard.dir = filepath.Join(saved, d.source.book.Run), filepath.Join(saved, d.guard.book.Run)
		again := driver(f)
		for _, u := range []*unit{d.guard, d.source} {
			if err := again.Cleanup(t.Context(), u.dir); err != nil {
				t.Error(err)
			}
			if _, err := os.Stat(filepath.Join(u.dir, privateDir)); !os.IsNotExist(err) {
				t.Error("the folder with the secrets still exists")
			}
		}
		clean(t, f, d)
		again.Class = reliability.ClassPlatform
		if again.Cleanup(t.Context(), d.source.dir) == nil {
			t.Error("a simulation used the real CLI")
		}
	}
}

func TestReserve(t *testing.T) {
	dir := root(t)
	if err := driver(newFake()).reserve(dir, config(), 2); err != nil {
		t.Fatal(err)
	}
	if err := driver(newFake()).reserve(dir, config(), 2); err == nil || !strings.Contains(err.Error(), "open") {
		t.Errorf("a run too many: %v", err)
	}
	os.WriteFile(filepath.Join(filepath.Dir(dir), ".env"), nil, 0o600)
	if safeRoot(dir, reliability.ClassPlatform) == nil {
		t.Error("a folder below .env")
	}
	for name, change := range map[string]func(*Config){
		"minutes":   func(c *Config) { c.Minutes = 46 },
		"allowance": func(c *Config) { c.Allowance = 0 },
		"image":     func(c *Config) { c.Image = "ghcr.io/other/image:1@sha256:" + strings.Repeat("ab", 32) },
		"tag only":  func(c *Config) { c.Image = platform.PublicRepository + ":latest" },
	} {
		c := config()
		if change(&c); c.Check() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestPermitted has commands that the test part never sends.
func TestPermitted(t *testing.T) {
	d := driver(newFake())
	if err := d.reserve(root(t), config(), 2); err != nil {
		t.Fatal(err)
	}
	a, z := d.source.book.App, d.source.book.Zone
	a.State, a.ID, a.Pod, z.State, z.ID = reliability.Owned, "SIM1", "pod-1", reliability.Owned, "5001"
	d.guard.book.App.State = reliability.Creating
	if d.permitted(d.guard, appDir, d.deployArgs()) {
		t.Error("the guard app can start before the source stopped")
	}
	d.source.stopped = true
	if !d.permitted(d.guard, appDir, d.deployArgs()) || d.permitted(d.source, appDir, d.deployArgs()) || d.permitted(d.source, emptyDir, d.stopArgs(d.source)) {
		t.Error("wrong order")
	}
	for _, call := range []string{"apps undeploy --id foreign1 --force", "apps delete --id SIM1 --force", "storage zones delete 5001 --force",
		"apps show --id foreign1", "apps endpoints add --id SIM1", "api DELETE /mc/apps/SIM1", "storage zones credentials 11 --connection s3 --save-env"} {
		if d.permitted(d.source, emptyDir, append(strings.Fields(call), d.tail()...)) {
			t.Errorf("permitted: %s", call)
		}
	}
}

// TestSettings shows that both apps differ only in the command, and that no approval and
// no secret is there. Each script fits into one command: 2400 bytes passed live.
func TestSettings(t *testing.T) {
	c := config()
	one, _ := c.settings("x", platform.Regions[0].Zone.S3Host(), "z", named("p"), nil)
	two, _ := c.settings("x", platform.Regions[0].Zone.S3Host(), "z", named("p"), idle)
	if !platform.NameFirst(one) || !platform.NameFirst(two) {
		t.Error("the guard of the test host refuses the order of the fields")
	}
	var a, b map[string]any
	if json.Unmarshal(one, &a) != nil || json.Unmarshal(two, &b) != nil {
		t.Fatal("no JSON")
	}
	db := func(m map[string]any) map[string]any {
		return m["app"].(map[string]any)["containers"].(map[string]any)[database].(map[string]any)
	}
	if db(a)["command"] != nil || db(b)["command"] == nil {
		t.Error("the command is in the wrong app")
	}
	delete(db(b), "command")
	x, _ := json.Marshal(a, json.Deterministic(true))
	y, _ := json.Marshal(b, json.Deterministic(true))
	if string(x) != string(y) || strings.Contains(string(two), "RESTORE_") {
		t.Errorf("%s\n%s", x, y)
	}
	scripts := []string{lookScript(placeName("0123abcd")), closeScript(platform.Regions[0].Zone.S3Host()), openScript, heldScript}
	for _, x := range cases("0123abcd") {
		scripts = append(scripts, caseScript(x.env, x.until, x.seconds))
	}
	for _, s := range scripts {
		if n := len(framed(s)); n > 2400 || strings.Contains(s, "\n") {
			t.Errorf("%d bytes: %.60s", n, s)
		}
	}
}
