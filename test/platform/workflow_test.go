package platform_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/fake"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

type rig struct {
	t *testing.T
	*platform.Session
	folder platform.Folder
	fake   *fake.Platform
	log    *bytes.Buffer
}

func start(t *testing.T, template platform.Template) *rig {
	t.Helper()
	p := fake.New(time.Now())
	folder := platform.Folder{Dir: t.TempDir(), Now: p.Now}
	spec, err := p.Spec(template)
	if err != nil {
		t.Fatal(err)
	}
	spend, err := p.Spent(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s, err := folder.Start(spec, spend, true)
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t, s, folder, p, &bytes.Buffer{}}
}

func (r *rig) deps() platform.Deps {
	return platform.Deps{CLI: r.fake, Registry: r.fake, Meter: r.fake, Checker: r.fake, Wait: r.fake.Wait, Log: r.log}
}

func (r *rig) run() *platform.Run {
	r.t.Helper()
	run, err := r.Read()
	if err != nil {
		r.t.Fatal(err)
	}
	return run
}

// clean checks that only the resources of somebody else are left, and that no
// secret of the stand-in is in a file or in the log.
func (r *rig) clean() {
	r.t.Helper()
	if left := r.fake.Left(); !slices.Equal(left, []string{"production-app", "production-zone"}) {
		r.t.Errorf("left on the platform: %q\n%s", left, r.log)
	}
	if r.run().Closed.IsZero() {
		r.t.Error("the run is not closed")
	}
	r.quiet()
}

func (r *rig) quiet() {
	r.t.Helper()
	text, err := json.Marshal(r.run())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, secret := range []string{fake.Secret, "production"} {
		if strings.Contains(string(text)+r.log.String(), secret) {
			r.t.Errorf("the run or the log has %q", secret)
		}
	}
}

func TestCanary(t *testing.T) {
	for _, template := range []platform.Template{platform.Sidecar, platform.Standalone} {
		t.Run(string(template), func(t *testing.T) {
			r := start(t, template)
			if err := r.Canary(t.Context(), r.deps()); err != nil {
				t.Fatalf("%v\n%s", err, r.log)
			}
			r.clean()
			e, err := r.Evidence()
			if err != nil {
				t.Fatal(err)
			}
			if len(e.Missing) > 0 || len(e.Problems) > 0 {
				t.Errorf("missing %q, problems %+v", e.Missing, e.Problems)
			}
			// All answers are from the stand-in, so this is never a result.
			if e.Verdict != platform.VerdictSimulated {
				t.Errorf("verdict %q", e.Verdict)
			}
			// The first command is a list, and each change follows a list.
			calls := r.fake.Calls()
			if !strings.HasPrefix(calls[0], "apps list") {
				t.Errorf("the first command is %q", calls[0])
			}
		})
	}
}

// practical is a run without prices, without a bill, and without a meter.
func practical(t *testing.T, template platform.Template) (*rig, platform.Deps) {
	t.Helper()
	p := fake.New(time.Now())
	spec, spend, err := p.Practical(template)
	if err != nil {
		t.Fatal(err)
	}
	folder := platform.Folder{Dir: t.TempDir(), Now: p.Now}
	s, err := folder.Start(spec, spend, true)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t, s, folder, p, &bytes.Buffer{}}
	d := r.deps()
	d.Meter = nil
	return r, d
}

// TestPractical shows that a run needs no bill, and that its cleanup works also
// after a failure and after all limits.
func TestPractical(t *testing.T) {
	for _, template := range []platform.Template{platform.Sidecar, platform.Standalone} {
		r, d := practical(t, template)
		if err := r.Canary(t.Context(), d); err != nil {
			t.Fatalf("%v\n%s", err, r.log)
		}
		r.clean()
		e, err := r.Evidence()
		if err != nil {
			t.Fatal(err)
		}
		if len(e.Missing) > 0 || len(e.Problems) > 0 || e.Cost.Measured != nil || e.Cost.Allocated != 8 {
			t.Errorf("missing %q, problems %+v, cost %+v", e.Missing, e.Problems, e.Cost)
		}
	}

	r, d := practical(t, platform.Scale)
	if err := r.Work(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	report, err := scale.OpenReport(r.ScaleDir())
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Join(report.Costs(), "\n"); !strings.Contains(lines, "an allowance") || !strings.Contains(lines, "allocated and not measured") {
		t.Errorf("the scale test shows a different origin:\n%s", lines)
	}
	r.fake.Advance(100 * time.Hour)
	if err := r.Cleanup(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	r.clean()

	r, d = practical(t, platform.Sidecar)
	r.fake.Faults.LoseCreate = true
	r.fake.Faults.FailCase = "restart-keeps-data"
	if err := r.Canary(t.Context(), d); err == nil {
		t.Error("the failed case has no error")
	}
	r.clean()
}

// TestNoMeter shows that a run with a measured cost never continues without one.
func TestNoMeter(t *testing.T) {
	r := start(t, platform.Sidecar)
	d := r.deps()
	d.Meter = nil
	if err := r.Canary(t.Context(), d); err == nil || !strings.Contains(err.Error(), "cost") {
		t.Errorf("wrong error %v", err)
	}
	for _, call := range r.fake.Calls() {
		if strings.HasPrefix(call, "apps deploy") || strings.HasPrefix(call, "storage zones create") {
			t.Errorf("a creation without a cost: %q", call)
		}
	}
	r.clean()
}

// TestFaults breaks one thing at a time. The cleanup must work each time.
func TestFaults(t *testing.T) {
	for name, c := range map[string]struct {
		faults fake.Faults
		works  bool
	}{
		"lost answer of a creation":    {fake.Faults{LoseCreate: true}, true},
		"creation did nothing":         {fake.Faults{DropCreate: true}, false},
		"two resources":                {fake.Faults{Twice: true}, true},
		"lost answer of a deletion":    {fake.Faults{LoseDelete: true}, true},
		"deletion needs three times":   {fake.Faults{KeepDeleted: 3}, true},
		"undeploy fails":               {fake.Faults{FailStop: true}, true},
		"case fails":                   {fake.Faults{FailCase: "restart-keeps-data"}, false},
		"image is public":              {fake.Faults{Public: true}, false},
		"registry has other content":   {fake.Faults{OtherManifest: true}, false},
		"cost is unknown":              {fake.Faults{NoCost: true}, false},
		"cost is above the limit":      {fake.Faults{Cost: 60}, false},
		"platform runs another digest": {fake.Faults{OtherImage: true}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := start(t, platform.Sidecar)
			r.fake.Faults = c.faults
			err := r.Canary(t.Context(), r.deps())
			if (err == nil) != c.works {
				t.Errorf("works=%v: %v\n%s", c.works, err, r.log)
			}
			if err != nil && strings.Contains(err.Error(), fake.Secret) {
				t.Errorf("the error has the secret: %v", err)
			}
			r.clean()
			e, err := r.Evidence()
			if err != nil {
				t.Fatal(err)
			}
			if !c.works && len(e.Missing)+len(e.Problems) == 0 {
				t.Error("the evidence hides the failure")
			}
		})
	}
}

// TestPartialLists shows that a partial list never proves a cleanup.
func TestPartialLists(t *testing.T) {
	r := start(t, platform.Sidecar)
	if err := r.Work(t.Context(), r.deps()); err != nil {
		t.Fatal(err)
	}
	r.fake.Faults.PartialLists = true
	if err := r.Cleanup(t.Context(), r.deps()); err == nil {
		t.Fatal("the cleanup trusts a partial list")
	}
	if !r.run().Closed.IsZero() {
		t.Error("the run is closed without a proof")
	}
	r.fake.Faults.PartialLists = false
	if err := r.Cleanup(t.Context(), r.deps()); err != nil {
		t.Fatal(err)
	}
	r.clean()
}

// TestInterrupted shows that a stop signal starts the cleanup.
func TestInterrupted(t *testing.T) {
	r := start(t, platform.Sidecar)
	ctx, cancel := context.WithCancel(t.Context())
	r.fake.Before = func(call string) {
		if strings.HasPrefix(call, "apps deploy") {
			cancel()
		}
	}
	if err := r.Canary(ctx, r.deps()); !errors.Is(err, context.Canceled) {
		t.Errorf("wrong error %v", err)
	}
	r.clean()
}

// TestCrash stops the runner at each command, and continues with a new one. No
// creation may run twice with the same name, and nothing may stay.
func TestCrash(t *testing.T) {
	whole := start(t, platform.Sidecar)
	if err := whole.Canary(t.Context(), whole.deps()); err != nil {
		t.Fatal(err)
	}
	all := len(whole.fake.Calls())
	if all < 15 {
		t.Fatalf("only %d commands", all)
	}
	for stop := range all {
		for _, after := range []bool{false, true} {
			t.Run(fmt.Sprintf("command %d, after=%v", stop, after), func(t *testing.T) {
				t.Parallel()
				r := start(t, platform.Sidecar)
				crash := errors.New("crash")
				count := 0
				hook := func(string) {
					if count++; count == stop+1 {
						panic(crash)
					}
				}
				if after {
					r.fake.After = hook
				} else {
					r.fake.Before = hook
				}
				func() {
					defer func() {
						if e := recover(); e != nil && e != crash {
							panic(e)
						}
					}()
					r.Canary(t.Context(), r.deps())
				}()
				r.fake.Before, r.fake.After = nil, nil

				s, err := r.folder.Open()
				if err != nil {
					t.Fatalf("command %d: %v", stop, err)
				}
				r.Session = s
				if err := s.Cleanup(t.Context(), r.deps()); err != nil {
					t.Fatalf("command %d, after=%v: %v\n%s", stop, after, err, r.log)
				}
				r.clean()
				names := map[string]bool{}
				for _, call := range r.fake.Calls() {
					if strings.HasPrefix(call, "apps deploy") || strings.HasPrefix(call, "storage zones create") {
						if names[call] {
							t.Errorf("command %d: %q ran twice", stop, call)
						}
						names[call] = true
					}
				}
			})
		}
	}
}

func TestPauseKeepsResources(t *testing.T) {
	r := start(t, platform.Sidecar)
	r.fake.Before = func(call string) {
		if strings.HasPrefix(call, "apps deploy") {
			if err := r.Pause("a person looks at the app"); err != nil {
				t.Error(err)
			}
		}
	}
	if err := r.Canary(t.Context(), r.deps()); !errors.Is(err, platform.ErrPaused) {
		t.Fatalf("wrong error %v", err)
	}
	if left := r.fake.Left(); len(left) != 5 {
		t.Errorf("the pause deleted something: %q", left)
	}
	if err := r.Refresh(t.Context(), r.deps()); err != nil {
		t.Fatal(err)
	}
	if err := r.Resume(); err != nil {
		t.Fatal(err)
	}
	if err := r.Canary(t.Context(), r.deps()); err != nil {
		t.Fatal(err)
	}
	r.clean()
	count := 0
	for _, call := range r.fake.Calls() {
		if strings.HasPrefix(call, "apps deploy") {
			count++
		}
	}
	if count != 1 {
		t.Errorf("%d creations", count)
	}
}

// TestLateStartsCleanup shows that the time limit also ends a pause.
func TestLateStartsCleanup(t *testing.T) {
	r := start(t, platform.Sidecar)
	if err := r.Work(t.Context(), r.deps()); err != nil {
		t.Fatal(err)
	}
	if err := r.Pause("forgotten"); err != nil {
		t.Fatal(err)
	}
	r.fake.Advance(r.run().WorkUntil.Sub(r.fake.Now()))
	if err := r.Canary(t.Context(), r.deps()); err == nil {
		t.Error("the late run has no error")
	}
	r.clean()
}

// TestStuckCLI shows that a command that ignores its limit does not stop the
// runner.
func TestStuckCLI(t *testing.T) {
	r := start(t, platform.Sidecar)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	r.fake.Before = func(string) { <-release }
	done := make(chan error, 1)
	go func() { done <- r.Work(ctx, r.deps()) }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("no error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the runner waits forever")
	}
}

func TestScaleHandoff(t *testing.T) {
	r := start(t, platform.Scale)
	if err := r.Canary(t.Context(), r.deps()); err == nil {
		t.Error("a scale run needs the scale test, and not the cases of a canary")
	}
	if err := r.Work(t.Context(), r.deps()); err != nil {
		t.Fatal(err)
	}
	steps, err := r.Handoff()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{" load -dir ", " archived -dir ", " verify -dir ", " write -dir ", " lost -dir ", " ready -dir ", " report -dir "} {
		if !strings.Contains(strings.Join(steps, "\n"), want) {
			t.Errorf("no step with %q in\n%s", want, strings.Join(steps, "\n"))
		}
	}
	if err := r.Cleanup(t.Context(), r.deps()); err != nil {
		t.Fatal(err)
	}
	r.clean()

	report, err := scale.OpenReport(r.ScaleDir())
	if err != nil {
		t.Fatal(err)
	}
	if owned, unknown, err := report.Cleanup(); err != nil || len(owned) != 3 || len(unknown) != 0 {
		t.Errorf("the scale test knows %v and %v, %v", owned, unknown, err)
	}
	e, err := r.Evidence()
	if err != nil {
		t.Fatal(err)
	}
	// Nobody ran the scale test, so its result is missing.
	if !strings.Contains(strings.Join(e.Missing, "\n"), "scale: ") {
		t.Errorf("the evidence hides the missing scale test: %q", e.Missing)
	}
}

// TestRealRunNeedsConfig uses the stand-in for a run that is not a simulation.
// The app starts only with a file that fits the plan.
func TestRealRunNeedsConfig(t *testing.T) {
	const file = `{"version": "2026-05-11", "app": {"name": "NAME", "regions": ["DE"], "scaling": {"min": 1, "max": 1}, "containers": {
"db": {"image": "IMAGE", "registry": "11", "env": {"POSTGRES_PASSWORD": "SECRET_A", "BACKUP_PASSPHRASE": "SECRET_B", "S3_SECRET_KEY": "SECRET_C", "S3_BUCKET": "ZONE"},
"volumes": [{"name": "postgres-data", "mount": "/var/lib/postgresql", "size": SIZE}]}, "app": {"image": "IMAGE", "registry": "12"}}}}`
	for name, c := range map[string]struct {
		size, want string
		err        error
	}{
		"no source": {"", "completed template", nil},
		"no file":   {"5", "config: failed", errors.New(fake.Secret)},
		"wrong":     {"100", "volume", nil},
		"good":      {"5", "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			p := fake.New(time.Now())
			spec, spend, err := p.Practical(platform.Sidecar)
			if err != nil {
				t.Fatal(err)
			}
			folder := platform.Folder{Dir: t.TempDir(), Now: p.Now}
			s, err := folder.Start(spec, spend, false)
			if err != nil {
				t.Fatal(err)
			}
			r := &rig{t, s, folder, p, &bytes.Buffer{}}
			d := r.deps()
			d.Meter = nil
			if c.size != "" {
				d.Config = func(name string) ([]byte, error) {
					return []byte(strings.NewReplacer("NAME", name, "IMAGE", spec.Image, "SIZE", c.size,
						"ZONE", strings.TrimSuffix(name, "-db")+"-backup").Replace(file)), c.err
				}
			}
			err = r.Canary(t.Context(), d)
			if (err == nil) != (c.want == "") || err != nil && (!strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), fake.Secret)) {
				t.Errorf("wrong error %v", err)
			}
			deployed := slices.ContainsFunc(p.Calls(), func(call string) bool { return strings.HasPrefix(call, "apps deploy") })
			if deployed != (c.want == "") {
				t.Errorf("deployed=%v", deployed)
			}
			r.clean()
		})
	}
}
