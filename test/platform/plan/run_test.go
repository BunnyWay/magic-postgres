package plan

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

// Now moves a little, so two moments are never equal.
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(time.Millisecond)
	return c.now
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// rig is a run in a temporary folder, with a clock that the test moves.
type rig struct {
	*Session
	t      *testing.T
	clock  *clock
	folder Folder
}

func start(t *testing.T, template Template) *rig {
	t.Helper()
	c := &clock{now: day}
	folder := Folder{Dir: t.TempDir(), Now: c.Now}
	s, err := folder.Start(testSpec(template), testSpend(1), false)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{s, t, c, folder}
	r.ok(s.RecordImage(ImageCheck{At: c.Now(), Digest: testSpec(template).Digest(), Source: "test"}))
	return r
}

// Begin starts a creation without the file of the app, because most tests are
// about the other gates. TestBeginNeedsConfig is about the real function.
func (r *rig) Begin(kind platform.Kind, name string) (platform.Command, error) {
	return r.begin(kind, name, nil, func(*Run) (string, error) { return "", nil })
}

func (r *rig) ok(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) refused(err error, want string) {
	r.t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		r.t.Fatalf("want an error with %q, got %v", want, err)
	}
}

func (r *rig) run() *Run {
	r.t.Helper()
	run, err := r.Read()
	r.ok(err)
	return run
}

func (r *rig) list(kind platform.Kind, app string, complete bool, found ...platform.Resource) error {
	return r.Observe(Listing{Kind: kind, App: app, At: r.clock.Now(), Complete: complete, Source: "test", Resources: found})
}

// empty records complete lists with only a resource of somebody else.
func (r *rig) empty() {
	r.t.Helper()
	r.ok(r.list(platform.App, "", true, platform.Resource{ID: "other", Name: "production"}))
	r.ok(r.list(platform.Zone, "", true, platform.Resource{ID: "77", Name: "production"}))
}

func (r *rig) entry(kind platform.Kind, name string) *Entry {
	r.t.Helper()
	for _, e := range r.run().Entries {
		if e.Kind == kind && e.Name == name {
			return e
		}
	}
	r.t.Fatalf("no %s %s", kind, name)
	return nil
}

func (r *rig) state(kind platform.Kind, name string, want State) {
	r.t.Helper()
	if e := r.entry(kind, name); e.State != want {
		r.t.Fatalf("%s %s is %s (%s), want %s", kind, name, e.State, e.Note, want)
	}
}

func (r *rig) problem(want string) {
	r.t.Helper()
	for _, p := range r.run().Problems {
		if strings.Contains(p.Text, want) {
			return
		}
	}
	r.t.Fatalf("no problem with %q in %+v", want, r.run().Problems)
}

// app creates an app with a volume, and reads both back.
func (r *rig) app() (name string) {
	r.t.Helper()
	r.empty()
	name, err := r.Plan(platform.App, "db")
	r.ok(err)
	_, err = r.Begin(platform.App, name)
	r.ok(err)
	r.ok(r.list(platform.App, "", true, platform.Resource{ID: "other", Name: "production"}, platform.Resource{ID: "a1", Name: name}))
	r.ok(r.list(platform.Volume, "a1", true, platform.Resource{ID: "v1", Name: name + "-data"}))
	r.state(platform.App, name, Owned)
	r.state(platform.Volume, name+"-data", Owned)
	return name
}

func TestStart(t *testing.T) {
	r := start(t, Sidecar)
	if _, err := r.folder.Start(testSpec(Sidecar), testSpend(1), false); err == nil {
		t.Error("two runs are open at the same time")
	}
	again, err := r.folder.Open()
	r.ok(err)
	run, err := again.Read()
	r.ok(err)
	if run.ID != r.run().ID || !run.WorkUntil.Equal(run.Started.Add(4*time.Hour)) || !run.CleanupUntil.Equal(run.Started.Add(6*time.Hour)) {
		t.Errorf("wrong run %+v", run)
	}

	bad := testSpec(Sidecar)
	bad.Profile = ""
	empty := Folder{Dir: t.TempDir(), Now: r.clock.Now}
	if _, err := empty.Start(bad, testSpend(1), false); err == nil || !strings.Contains(err.Error(), "profile") {
		t.Errorf("wrong specification: %v", err)
	}
	if _, err := empty.Open(); err == nil {
		t.Error("a refused run exists")
	}
}

func TestFolder(t *testing.T) {
	c := &clock{now: day}
	repository := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repository, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := (Folder{Dir: filepath.Join(repository, "runs"), Now: c.Now}).Start(testSpec(Sidecar), testSpend(1), false); err == nil {
		t.Error("a run starts inside a repository")
	}

	damaged := t.TempDir()
	for path, text := range map[string]string{"mpv-x/run.json": "{", ".new-1/run.json": "{"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(damaged, path)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(damaged, path), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	folder := Folder{Dir: damaged, Now: c.Now}
	if _, err := folder.Start(testSpec(Sidecar), testSpend(1), false); err == nil {
		t.Error("a damaged run does not stop a new one")
	}
	if err := os.RemoveAll(filepath.Join(damaged, "mpv-x")); err != nil {
		t.Fatal(err)
	}
	s, err := folder.Start(testSpec(Sidecar), testSpend(1), true)
	if err != nil {
		t.Fatalf("the rest of an interrupted start: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := folder.Start(testSpec(Sidecar), testSpend(1), false); err == nil {
		t.Error("a real run uses the folder of a simulation")
	}
	if info, err := os.Stat(s.path()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file of the run: %v, %v", info.Mode(), err)
	}
}

// TestOldVersion shows that a closed run from an older CLI does not stop a new run. Only
// this tool saves the version: a ledger of the live tools does not have it.
func TestOldVersion(t *testing.T) {
	r := start(t, Sidecar)
	r.ok(r.update(func(r *Run, _ time.Time) error { r.Spec.CLIVersion = "0.22.0"; return nil }))
	r.ok(r.Close())
	if _, err := r.folder.Start(testSpec(Sidecar), testSpend(1), false); err != nil {
		t.Fatalf("an old, closed run stops a new one: %v", err)
	}
	if text, err := os.ReadFile(r.path()); err != nil || !strings.Contains(string(text), `"cli_version": "0.22.0"`) {
		t.Fatalf("the old run changed: %v\n%s", err, text)
	}
	old := testSpec(Sidecar)
	old.CLIVersion = "0.22.0"
	_, err := Folder{Dir: t.TempDir(), Now: r.clock.Now}.Start(old, testSpend(1), false)
	r.refused(err, "cli_version")
}

// TestBeginGates shows that each gate alone stops a creation.
func TestBeginGates(t *testing.T) {
	for name, c := range map[string]struct {
		break_ func(*rig)
		want   string
	}{
		"paused":     {func(r *rig) { r.ok(r.Pause("test")) }, "paused"},
		"late":       {func(r *rig) { r.clock.Add(4*time.Hour - callLimit) }, "time limit"},
		"old lists":  {func(r *rig) { r.clock.Add(listAge) }, "list"},
		"partial":    {func(r *rig) { r.ok(r.list(platform.App, "", false)) }, "list"},
		"over limit": {func(r *rig) { r.ok(r.spend(20)) }, "limit"},
		"name exists": {func(r *rig) {
			r.ok(r.list(platform.App, "", true, platform.Resource{ID: "x", Name: r.run().ID + "-db"}))
		}, "not planned"},
		"unknown resource": {func(r *rig) {
			r.ok(r.list(platform.Zone, "", true, platform.Resource{ID: "x", Name: r.run().ID + "-strange"}))
		}, "not planned"},
		"uncertain creation": {func(r *rig) {
			zone, err := r.Plan(platform.Zone, "backup")
			r.ok(err)
			_, err = r.Begin(platform.Zone, zone)
			r.ok(err)
		}, "uncertain"},
	} {
		t.Run(name, func(t *testing.T) {
			r := start(t, Sidecar)
			r.empty()
			app, err := r.Plan(platform.App, "db")
			r.ok(err)
			c.break_(r)
			_, err = r.Begin(platform.App, app)
			r.refused(err, c.want)
			r.state(platform.App, app, Planned)
		})
	}

	t.Run("old cost", func(t *testing.T) {
		r := start(t, Sidecar)
		app, err := r.Plan(platform.App, "db")
		r.ok(err)
		r.clock.Add(spendAge)
		r.empty()
		_, err = r.Begin(platform.App, app)
		r.refused(err, "cost")
		r.ok(r.spend(2))
		_, err = r.Begin(platform.App, app)
		r.refused(err, "image")
		r.ok(r.RecordImage(ImageCheck{At: r.clock.Now(), Digest: testSpec(Sidecar).Digest(), Source: "test"}))
		_, err = r.Begin(platform.App, app)
		r.ok(err)
	})
	t.Run("no image check", func(t *testing.T) {
		c := &clock{now: day}
		s, err := Folder{Dir: t.TempDir(), Now: c.Now}.Start(testSpec(Sidecar), testSpend(1), false)
		r := &rig{Session: s, t: t, clock: c}
		r.ok(err)
		r.empty()
		app, err := r.Plan(platform.App, "db")
		r.ok(err)
		_, err = r.Begin(platform.App, app)
		r.refused(err, "image")
	})
	t.Run("no list", func(t *testing.T) {
		r := start(t, Sidecar)
		app, err := r.Plan(platform.App, "db")
		r.ok(err)
		_, err = r.Begin(platform.App, app)
		r.refused(err, "list")
	})
	t.Run("no plan", func(t *testing.T) {
		r := start(t, Sidecar)
		r.empty()
		_, err := r.Begin(platform.App, "production")
		r.refused(err, "plan")
		_, err = r.Begin(platform.Volume, r.run().ID+"-db-data")
		r.refused(err, "plan")
	})
}

func (r *rig) spend(usd float64) error {
	return r.RecordSpend(Spend{USD: &usd, At: r.clock.Now(), Source: "test"})
}

func TestPlan(t *testing.T) {
	r := start(t, Sidecar)
	first, err := r.Plan(platform.App, "db")
	r.ok(err)
	second, err := r.Plan(platform.App, "db")
	r.ok(err)
	if first == second || !strings.HasPrefix(first, r.run().ID+"-") {
		t.Errorf("wrong names %q and %q", first, second)
	}
	// The cost is only for this number.
	_, err = r.Plan(platform.App, "db")
	r.refused(err, "at most")
	_, err = r.Plan(platform.Volume, "x")
	r.refused(err, "volume")
	for _, role := range []string{"", "-x", "A b", "x;y", strings.Repeat("a", 40)} {
		if name, err := r.Plan(platform.Zone, role); err == nil {
			t.Errorf("role %q gives %q", role, name)
		}
	}
}

// TestSentIsDurable shows that a crash directly after Begin leaves the name.
func TestSentIsDurable(t *testing.T) {
	r := start(t, Sidecar)
	r.empty()
	name, err := r.Plan(platform.App, "db")
	r.ok(err)
	r.state(platform.App, name, Planned)
	command, err := r.Begin(platform.App, name)
	r.ok(err)
	if command.Op() != platform.DeployApp {
		t.Errorf("wrong command %q", command.Args())
	}
	other, err := r.folder.Open()
	r.ok(err)
	run, err := other.Read()
	r.ok(err)
	if e := run.find(platform.App, name); e.State != Sent || e.ID != "" {
		t.Errorf("wrong entry %+v", e)
	}
	_, err = (&rig{Session: other}).Begin(platform.App, name)
	r.refused(err, "no open plan") // Nobody repeats a creation.
}

func TestOnlyOneCreation(t *testing.T) {
	r := start(t, Sidecar)
	r.empty()
	name, err := r.Plan(platform.App, "db")
	r.ok(err)
	var won atomic.Int32
	var wait sync.WaitGroup
	for range 20 {
		wait.Go(func() {
			s, err := r.folder.Open()
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := (&rig{Session: s}).Begin(platform.App, name); err == nil {
				won.Add(1)
			}
		})
	}
	wait.Wait()
	if won.Load() != 1 {
		t.Errorf("%d creations", won.Load())
	}
}

func TestLostAnswer(t *testing.T) {
	r := start(t, Sidecar)
	r.empty()
	name, err := r.Plan(platform.App, "db")
	r.ok(err)
	_, err = r.Begin(platform.App, name)
	r.ok(err)

	r.ok(r.list(platform.App, "", true))
	r.state(platform.App, name, Sent) // It can still appear.
	r.clock.Add(settle)
	r.ok(r.list(platform.App, "", false))
	r.state(platform.App, name, Sent) // A partial list proves nothing.
	r.ok(r.list(platform.App, "", true))
	r.state(platform.App, name, Gone)
	r.state(platform.Volume, name+"-data", Gone)

	// It appears later than we expected, so the run owns it.
	r.ok(r.list(platform.App, "", true, platform.Resource{ID: "a1", Name: name}))
	r.state(platform.App, name, Owned)
	r.state(platform.Volume, name+"-data", Sent)
	r.problem("late")
}

func TestCreated(t *testing.T) {
	for name, c := range map[string]struct {
		found []platform.Resource
		want  State
	}{
		"correct":      {[]platform.Resource{{ID: "a1", Name: "NAME"}}, Owned},
		"nothing":      {nil, Sent},
		"no ID":        {[]platform.Resource{{Name: "NAME"}}, Sent},
		"option as ID": {[]platform.Resource{{ID: "--force", Name: "NAME"}}, Sent},
		"other name":   {[]platform.Resource{{ID: "a1", Name: "production"}}, Sent},
		"other app":    {[]platform.Resource{{ID: "other", Name: "NAME"}}, Sent},
		"two":          {[]platform.Resource{{ID: "a1", Name: "NAME"}, {ID: "a2", Name: "NAME"}}, Sent},
	} {
		r := start(t, Sidecar)
		r.empty()
		app, err := r.Plan(platform.App, "db")
		r.ok(err)
		_, err = r.Begin(platform.App, app)
		r.ok(err)
		for i := range c.found {
			c.found[i].Name = strings.Replace(c.found[i].Name, "NAME", app, 1)
		}
		if err := r.created(platform.App, app, platform.Answer{Resources: c.found}); (err == nil) != (c.want == Owned) {
			t.Errorf("%s: %v", name, err)
		}
		r.state(platform.App, app, c.want)
	}
}

func TestObserve(t *testing.T) {
	t.Run("only its own names", func(t *testing.T) {
		r := start(t, Sidecar)
		name := r.app()
		text, err := os.ReadFile(r.path())
		r.ok(err)
		if strings.Contains(string(text), "production") || strings.Contains(string(text), `"other"`) {
			t.Error("the run saves the name or the ID of a different resource")
		}
		if len(r.run().Entries) != 2 {
			t.Errorf("wrong entries for %s: %+v", name, r.run().Entries)
		}
	})
	t.Run("renamed", func(t *testing.T) {
		r := start(t, Sidecar)
		name := r.app()
		r.ok(r.list(platform.App, "", true, platform.Resource{ID: "a1", Name: "production"}))
		r.problem("different name")
		r.state(platform.App, name, Owned)
		_, err := r.BeginDelete(platform.App, "a1")
		r.refused(err, "list")
	})
	t.Run("twice", func(t *testing.T) {
		r := start(t, Sidecar)
		name := r.app()
		r.ok(r.list(platform.App, "", true, platform.Resource{ID: "a1", Name: name}, platform.Resource{ID: "a2", Name: name}))
		r.problem("second")
		if e := r.run().byID(platform.App, "a2"); e == nil || e.State != Owned {
			t.Error("the run does not own the second app")
		}
		r.ok(r.list(platform.Volume, "a2", true, platform.Resource{ID: "v2", Name: name + "-data"}))
		if e := r.run().byID(platform.Volume, "v2"); e == nil || e.App != "a2" {
			t.Error("the run does not own the second volume")
		}
	})
	t.Run("existed before", func(t *testing.T) {
		r := start(t, Sidecar)
		r.empty()
		name, err := r.Plan(platform.App, "db")
		r.ok(err)
		_, err = r.Begin(platform.App, name)
		r.ok(err)
		r.ok(r.list(platform.App, "", true, platform.Resource{ID: "other", Name: name}))
		r.state(platform.App, name, Sent)
		r.problem("before")
	})
	t.Run("never sent", func(t *testing.T) {
		r := start(t, Sidecar)
		name, err := r.Plan(platform.App, "db")
		r.ok(err)
		r.ok(r.list(platform.App, "", true, platform.Resource{ID: "x", Name: name}))
		r.state(platform.App, name, Planned)
		r.problem("before")
	})
	t.Run("disappeared", func(t *testing.T) {
		r := start(t, Sidecar)
		name := r.app()
		r.ok(r.list(platform.App, "", true))
		r.state(platform.App, name, Owned) // The list can be late.
		r.clock.Add(settle)
		r.ok(r.list(platform.App, "", true))
		r.state(platform.App, name, Gone)
		r.problem("did not delete")
		r.ok(r.list(platform.App, "", true, platform.Resource{ID: "a1", Name: name}))
		r.state(platform.App, name, Owned)
		r.problem("again")
	})
	t.Run("wrong lists", func(t *testing.T) {
		r := start(t, Sidecar)
		r.app()
		now := r.clock.Now()
		for name, l := range map[string]Listing{
			"old":           {Kind: platform.App, At: now.Add(-time.Minute), Source: "x"},
			"future":        {Kind: platform.App, At: now.Add(time.Minute), Source: "x"},
			"no time":       {Kind: platform.App, Source: "x"},
			"no source":     {Kind: platform.App, At: now},
			"no kind":       {At: now, Source: "x"},
			"foreign app":   {Kind: platform.Volume, App: "other", At: now, Source: "x"},
			"no app":        {Kind: platform.Volume, At: now, Source: "x"},
			"app of an app": {Kind: platform.App, App: "a1", At: now, Source: "x"},
			"both":          {Kind: platform.App, At: now, Source: "x", Complete: true, Unknown: "pages"},
			"secret":        {Kind: platform.App, At: now, Source: "x", Unknown: "password=x"},
			"no ID":         {Kind: platform.App, At: now, Source: "x", Resources: []platform.Resource{{Name: "n"}}},
			"no name":       {Kind: platform.App, At: now, Source: "x", Resources: []platform.Resource{{ID: "n"}}},
			"same ID":       {Kind: platform.App, At: now, Source: "x", Resources: []platform.Resource{{ID: "n", Name: "a"}, {ID: "n", Name: "b"}}},
		} {
			if err := r.Observe(l); err == nil {
				t.Errorf("%s: no error", name)
			}
		}
	})
}

func TestDelete(t *testing.T) {
	r := start(t, Sidecar)
	name := r.app()
	r.ok(r.Pause("test"))
	r.clock.Add(100 * time.Hour) // The cleanup never stops at a limit.

	app := platform.Resource{ID: "a1", Name: name}
	volume := platform.Resource{ID: "v1", Name: name + "-data"}
	_, err := r.BeginDelete(platform.Volume, "v1")
	r.refused(err, "list")
	r.ok(r.list(platform.App, "", true, app))
	r.ok(r.list(platform.Volume, "a1", true, volume))
	_, err = r.BeginDelete(platform.App, "other")
	r.refused(err, "does not own")
	_, err = r.BeginDelete(platform.App, "a1")
	r.refused(err, "volume")

	command, err := r.BeginDelete(platform.Volume, "v1")
	r.ok(err)
	if got := strings.Join(command.Args()[:6], " "); got != "apps volumes remove v1 --id a1" {
		t.Errorf("wrong command %q", got)
	}
	r.state(platform.Volume, volume.Name, Deleting)
	r.ok(r.list(platform.Volume, "a1", true, volume))
	r.state(platform.Volume, volume.Name, Deleting)
	r.ok(r.list(platform.Volume, "a1", false))
	r.state(platform.Volume, volume.Name, Deleting)

	// A volume without a plan is in the app. A person must look.
	strange := platform.Resource{ID: "v9", Name: "strange"}
	r.ok(r.list(platform.Volume, "a1", true, strange))
	r.state(platform.Volume, volume.Name, Gone)
	_, err = r.BeginDelete(platform.App, "a1")
	r.refused(err, "not planned")
	r.ok(r.list(platform.Volume, "a1", true))
	_, err = r.BeginDelete(platform.App, "a1")
	r.ok(err)
	r.refused(r.Close(), "a1")
	r.ok(r.list(platform.App, "", true))
	r.state(platform.App, name, Gone)

	r.refused(r.Close(), "list")
	r.clock.Add(settle)
	r.empty()
	r.ok(r.Close())
	r.problem("after the time")
	if _, err := r.folder.Open(); !errors.Is(err, ErrNoRun) {
		t.Errorf("the closed run is still open: %v", err)
	}
}

func TestPause(t *testing.T) {
	r := start(t, Sidecar)
	name := r.app()
	until := r.run().WorkUntil
	r.refused(r.Pause("password=x"), "secret")
	r.refused(r.Resume(), "not paused")
	r.ok(r.Pause("lunch"))
	r.refused(r.Pause("again"), "paused")
	_, err := r.Plan(platform.Zone, "backup")
	r.refused(err, "paused")

	r.refused(r.Resume(), "cost")
	r.ok(r.spend(2))
	r.refused(r.Resume(), "image")
	r.ok(r.RecordImage(ImageCheck{At: r.clock.Now(), Digest: testSpec(Sidecar).Digest(), Source: "test"}))
	r.refused(r.Resume(), "list")
	r.ok(r.list(platform.App, "", true, platform.Resource{ID: "a1", Name: name}))
	r.ok(r.list(platform.Zone, "", true))
	r.refused(r.Resume(), "list")
	r.ok(r.list(platform.Volume, "a1", true, platform.Resource{ID: "v1", Name: name + "-data"}))
	r.ok(r.Resume())
	_, err = r.Plan(platform.Zone, "backup")
	r.ok(err)
	if !r.run().WorkUntil.Equal(until) {
		t.Error("a pause moves the time limit")
	}

	r.ok(r.Pause("too long"))
	r.clock.Add(5 * time.Hour)
	r.refused(r.Resume(), "time limit")
}

func TestSpend(t *testing.T) {
	r := start(t, Sidecar)
	r.ok(r.spend(3))
	r.refused(r.spend(2), "less")
	r.refused(r.RecordSpend(Spend{At: r.clock.Now(), Source: "x"}), "unknown")
	r.refused(r.RecordSpend(*testSpend(4)), "newer")

	c := &clock{now: day}
	s, err := Folder{Dir: t.TempDir(), Now: c.Now}.Start(practical(Sidecar), nil, false)
	r.ok(err)
	r.refused(s.RecordSpend(*testSpend(4)), "without one")
}

func TestImageCheck(t *testing.T) {
	r := start(t, Sidecar)
	r.refused(r.RecordImage(ImageCheck{At: r.clock.Now(), Digest: "sha256:" + strings.Repeat("ab", 32), Source: "x"}), "different digest")
	if r.run().Image != nil {
		t.Error("the older check still counts")
	}
}

// TestFailedImageCheck shows that a failure never leaves an older, good check.
func TestFailedImageCheck(t *testing.T) {
	r := start(t, Sidecar)
	if r.run().Image == nil {
		t.Fatal("no check")
	}
	if err := r.VerifyImage(t.Context(), registry{manifest: single}, "test"); err == nil {
		t.Error("an image that needs a login is accepted")
	}
	if r.run().Image != nil {
		t.Error("the older check still counts")
	}
}

// TestSymlink shows that a link does not hide a repository.
func TestSymlink(t *testing.T) {
	repository, link := t.TempDir(), filepath.Join(t.TempDir(), "link")
	if err := errors.Join(os.Mkdir(filepath.Join(repository, ".git"), 0o700), os.Symlink(repository, link)); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{link, filepath.Join(link, "new", "runs")} {
		if err := outside(dir); err == nil {
			t.Errorf("%s is accepted", dir)
		}
	}
}

// TestScaleHandoff shows that the scale test has the same names and IDs.
func TestScaleHandoff(t *testing.T) {
	r := start(t, Scale)
	name := r.app()
	run := r.run()
	report, err := scale.OpenReport(r.ScaleDir())
	r.ok(err)
	if report.Run != run.ID || !report.Estimate.Checked {
		t.Errorf("wrong report %+v", report)
	}
	owned, unknown, err := report.Cleanup()
	r.ok(err)
	if len(owned) != 2 || len(unknown) != 0 {
		t.Errorf("the report has %+v and %+v", owned, unknown)
	}
	if owned[1] != (scale.Resource{Kind: "app", ID: "a1", Name: name}) {
		t.Errorf("wrong resource %+v", owned[1])
	}
}

// TestDoubt shows that "not complete" and "nobody knows" are different, and that
// neither of them proves anything.
func TestDoubt(t *testing.T) {
	for want, unknown := range map[string]string{"it is not complete": "", "nobody knows if": "no answer about pages"} {
		r := start(t, Sidecar)
		name := r.app()
		r.clock.Add(settle)
		r.ok(r.Observe(Listing{Kind: platform.App, At: r.clock.Now(), Source: "test", Unknown: unknown}))
		r.state(platform.App, name, Owned)
		zone, err := r.Plan(platform.Zone, "backup")
		r.ok(err)
		_, err = r.Begin(platform.Zone, zone)
		r.refused(err, want)
		if unknown != "" && !strings.Contains(err.Error(), unknown) {
			t.Errorf("no reason in %v", err)
		}
		e, err := r.Evidence()
		r.ok(err)
		if !has(e.Missing, "the newest list of the kind app: "+want) {
			t.Errorf("the evidence hides the doubt: %q", e.Missing)
		}
	}
}
