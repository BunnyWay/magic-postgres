package host_test

import (
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// child is what a driver in its own process needs.
type child struct {
	CLI      host.Process
	Dir      string
	Class    string
	Config   host.Config
	Time     host.Timing
	Continue bool
}

// large is the main function of that process.
func large(plan string) {
	f, err := os.Open(plan)
	var c child
	if err == nil {
		err = gob.NewDecoder(f).Decode(&c)
	}
	if err != nil {
		fmt.Println(err)
		os.Exit(9)
	}
	d := driver(c.CLI, c.Dir)
	d.Config, d.Time, d.Class = c.Config, c.Time, c.Class
	ctx, stop := host.Signals()
	defer stop()
	begin := d.Run
	if c.Continue {
		begin = d.Continue
	}
	context.AfterFunc(ctx, func() { os.WriteFile(plan+".stops", nil, 0o600) })
	if _, err = begin(ctx); err != nil {
		fmt.Println(err)
	}
	if errors.Is(context.Cause(ctx), host.Suspended) {
		time.Sleep(time.Minute) // SIGKILL must come before the end of this process.
	}
	os.Exit(1)
}

var (
	kill     = []syscall.Signal{syscall.SIGKILL}
	shutdown = []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}
)

// die starts a driver in its own process, and ends it at the first command that has this form
// and comes after a different one. The last signal must be the one that ends it, and it comes
// after the driver saw the first one. After SIGKILL, this command still has its effect. Then
// only known resources exist.
func die(t *testing.T, p *fake.Platform, d *host.Driver, again bool, after, at string, signals []syscall.Signal, during func()) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link, plan := filepath.Join(p.Dir, "large"), filepath.Join(p.Dir, "plan")
	os.Remove(link)
	os.Remove(plan + ".stops")
	f, err := os.Create(plan)
	if err == nil {
		err = gob.NewEncoder(f).Encode(child{p.CLI().(host.Process), d.Dir, d.Class, d.Config, d.Time, again})
	}
	if err = cmpErr(err, f.Close(), os.Symlink(self, link)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, plan)
	var out strings.Builder
	cmd.Stdout = &out
	before, moment := regexp.MustCompile(after), regexp.MustCompile(at)
	started, ended, once, hit := make(chan struct{}), make(chan struct{}), sync.Once{}, false
	var calls int
	var unsent error
	var old func(string)
	p.Set(func(p *fake.Platform) {
		old = p.Hook
		p.Hook = func(call string) {
			if old != nil {
				old(call)
			}
			if !moment.MatchString(call) || after != "" && !slices.ContainsFunc(p.Calls(), before.MatchString) {
				return
			}
			once.Do(func() {
				<-started
				if calls, hit = len(p.Calls()), true; during != nil {
					during()
				}
				for i, s := range signals {
					if i > 0 {
						for range 500 {
							if _, err := os.Stat(plan + ".stops"); err == nil {
								break
							}
							time.Sleep(10 * time.Millisecond)
						}
						time.Sleep(200 * time.Millisecond) // The driver does what it does after SIGTERM.
					}
					unsent = errors.Join(unsent, cmd.Process.Signal(s))
				}
				<-ended
			})
		}
	})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	close(started)
	err = cmd.Wait()
	close(ended)
	p.Set(func(p *fake.Platform) { p.Hook = old })
	for i := 0; i < 100 && len(p.Calls()) == calls; i++ {
		time.Sleep(20 * time.Millisecond) // The command of the dead driver ends.
	}
	_, seen := os.Stat(plan + ".stops")
	if end := cmd.ProcessState.Sys().(syscall.WaitStatus); !hit || unsent != nil || end.Signal() != syscall.SIGKILL || (seen == nil) != (len(signals) > 1) {
		t.Fatalf("at %q: the signals did not end the driver: %v, %v\n%s", at, err, unsent, out.String())
	}
	ledger, _ := os.ReadFile(filepath.Join(d.Dir, "ledger.json"))
	for _, name := range p.Left() {
		if !slices.Contains(foreign, name) && !strings.Contains(string(ledger), `"`+name+`"`) {
			t.Errorf("at %q: %s has no record", at, name)
		}
	}
}

func cmpErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// once proves that nothing started two times.
func once(t *testing.T, p *fake.Platform) {
	t.Helper()
	for form, most := range map[string]int{"storage zones create": 1, "apps deploy": 2, "apps env push": 1, "apps env set": 1,
		"job.sh start load-parts": 1, "job.sh start tail": 1, "job.sh start check-parts": 2, "job.sh start archived": 1, "SIM3 .*job.sh start check-parts": 1} {
		if n := len(regexp.MustCompile(form).FindAllString(strings.Join(p.Calls(), "\n"), -1)); n > most {
			t.Errorf("%q started %d times", form, n)
		}
	}
}

// loading is while the load job runs.
const loading = "job.sh status load-parts"

// loaded is the last command of the load.
const loaded = "job.sh output load-parts"

func startSlow(t *testing.T) (*fake.Platform, *host.Driver) {
	p, d := startLarge(t, fake.Large())
	p.Set(func(p *fake.Platform) { p.Faults.Scale = "slow load" })
	return p, d
}

// TestContinueLoad ends the driver during the load, like a computer that starts again.
func TestContinueLoad(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	for name, c := range map[string]struct {
		signals []syscall.Signal
		at      string
	}{
		"killed":   {kill, loading},
		"shutdown": {shutdown, loading},
		// The driver still waits for the answer of the start when SIGKILL comes.
		"shutdown while it works": {shutdown, "job.sh start load-parts"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := startSlow(t)
			die(t, p, d, false, "", c.at, c.signals, nil)
			if _, err := os.Stat(filepath.Join(p.Dir, "volume-SIM2/jobs/load-parts/result")); !os.IsNotExist(err) {
				t.Fatal("the load ended before the driver")
			}
			if n := count(p, "undeploy") + count(p, "apps delete") + count(p, "zones delete"); n > 0 {
				t.Errorf("%d commands of a cleanup", n)
			}
			s, err := d.Continue(t.Context())
			good(t, d, s, err)
			once(t, p)
			clean(t, p, d.Dir)
			if r := s.Scale; count(p, "job.sh start load-parts") != 1 || r.Continued != 1 || !slices.Equal(r.ContinuedIn, []string{"load"}) || !r.Writes || len(r.Open) != 1 {
				t.Errorf("%+v", r)
			}
			sameFields(t, d, largeFolder)
			if _, err := d.Continue(t.Context()); err == nil || !strings.Contains(err.Error(), "the run ended") {
				t.Errorf("a run with a result: %v", err)
			}
		})
	}
}

// TestContinueStart stops the driver while a job starts. It must wait for the answer, because
// a start that is cut can still arrive later.
func TestContinueStart(t *testing.T) {
	t.Parallel()
	p, d := startLarge(t, fake.Large())
	ctx, cancel := context.WithCancelCause(t.Context())
	p.Set(func(p *fake.Platform) {
		p.Hook = func(call string) {
			if strings.Contains(call, "job.sh start load-parts") {
				cancel(host.Suspended)
				time.Sleep(300 * time.Millisecond)
			}
		}
	})
	s, err := d.Run(ctx)
	if !errors.Is(err, host.Suspended) || s.Cleanup != "not started" || count(p, "job.sh start load-parts") != 1 {
		t.Errorf("%+v %v", s, err)
	}
	// The end of the computer during the proofs is no refusal.
	ctx, cancel = context.WithCancelCause(t.Context())
	p.Set(func(p *fake.Platform) { p.Hook = func(string) { cancel(host.Suspended) } })
	if _, err := d.Continue(ctx); !errors.Is(err, host.Suspended) {
		t.Errorf("stopped during the proofs: %v", err)
	}
	p.Set(func(p *fake.Platform) { p.Hook = nil })
	if err := d.Cleanup(t.Context()); err != nil {
		t.Error(err)
	}
	clean(t, p, d.Dir)
}

// moments has each step that continues. All of them are in one run.
var moments = []struct{ after, at, step string }{
	{"", "apps list", "zone"},
	{"", "storage zones credentials", "passwords"},
	{"", "apps show --id SIM2", "source"},
	{"", "SIM2 .*select 42", "load"},
	{"", "load.sql.b64", "load"},
	{"", "job.sh start load-parts", "load"},
	{"", loading, "load"},
	{"", "job.sh output load-parts", "load"},
	{"", "apps env push", "backups on"},
	{"apps env push", "SIM2 .*magic-postgres status", "backups on"},
	{"", " -v n=1 ", "backups on"},
	{"", "tail.sql.b64", "last chunks"},
	{"", "job.sh start tail", "last chunks"},
	{"", "job.sh status tail", "last chunks"},
	{"", "SIM2 .*job.sh start check-parts", "check of the source"},
	{"", "SIM2 .*job.sh status check-parts", "check of the source"},
	{"job.sh output check-parts", "SIM2 .*magic-postgres status", "full backup"},
	{"", "job.sh start archived", "last upload"},
	{"", "job.sh status archived", "last upload"},
	{"", "apps undeploy --id SIM2", "loss"},
	{"", "apps delete --id SIM2", "loss"},
	{"apps delete --id SIM2", "apps list", ""}, // During the proofs, so it does not count.
	{"apps delete --id SIM2", "apps deploy", "new app"},
	{"", "SIM3/logs.search=MP420", "approval"},
	{"", "apps env set", "approval"},
	{"", "SIM3/logs.search=MP406", "restore"},
	{"apps env set", "SIM3 .*select 42 where", "restore"},
	{"", "SIM3/logs.search=MP407", "end of the restore"},
	{"", "SIM3 .*job.sh start check-parts", "check of the copy"},
	{"", "SIM3 .*job.sh output check-parts", "check of the copy"},
	{"SIM3 .*job.sh output check-parts", "SIM3 .*magic-postgres status", "next full backup"},
	{"", "apps undeploy --id SIM3", "cleanup"},
	{"apps delete --id SIM3", "apps undeploy --id SIM2|storage zones delete", "cleanup"},
}

// TestContinueEachStep kills the driver many times in one run.
func TestContinueEachStep(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	for name, signals := range map[string][]syscall.Signal{"killed": kill, "shutdown": shutdown} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := startSlow(t)
			var want []string
			for i, m := range moments {
				die(t, p, d, i > 0, m.after, m.at, signals, nil)
				if m.step != "" {
					want = append(want, m.step)
				}
			}
			s, err := d.Continue(t.Context())
			good(t, d, s, err)
			once(t, p)
			clean(t, p, d.Dir)
			r := s.Scale
			if r.Continued != len(want) || !slices.Equal(r.ContinuedIn, want) {
				t.Errorf("%d, %q", r.Continued, r.ContinuedIn)
			}
			for _, note := range []string{"sent no order then", "they can be too long"} {
				if !strings.Contains(strings.Join(r.Open, "\n"), note) {
					t.Errorf("not_proven does not have %q: %q", note, r.Open)
				}
			}
		})
	}
}

// edit changes a file of the run.
func edit(t *testing.T, d *host.Driver, file, old, new string) {
	t.Helper()
	path := filepath.Join(d.Dir, file)
	text, err := os.ReadFile(path)
	changed := regexp.MustCompile(old).ReplaceAllString(string(text), new)
	if err != nil || changed == string(text) {
		t.Fatalf("%s: the test changes nothing: %v", file, err)
	}
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestContinueRefused has one fault in each run. Without a proof, nothing changes, and cleanup
// still works.
func TestContinueRefused(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	type run struct {
		*testing.T
		p *fake.Platform
		d *host.Driver
	}
	cli := func(r run, dir, command string) {
		r.Helper()
		if reply, err := r.p.CLI().Run(r.Context(), dir, strings.Fields(command+" --profile SIMULATED --output json")); err != nil || reply.Code != 0 {
			r.Fatal(command, reply.Code, err)
		}
	}
	for name, c := range map[string]struct {
		plant func(run)
		want  string
		// left are the resources that nobody may remove. SRC and DST are the planned names.
		left []string
	}{
		"other digest": {func(r run) { r.p.Set(func(p *fake.Platform) { p.Faults.OtherImage = true }) }, "does not exist with this digest", nil},
		"endpoint":     {func(r run) { r.p.Set(func(p *fake.Platform) { p.Faults.Public = true }) }, "no proof that the app has no endpoint", nil},
		"pull zone":    {func(r run) { r.p.Set(func(p *fake.Platform) { p.Faults.PullZone = true }) }, "no proof that the zone has no pull zone", nil},
		"missing app":  {func(r run) { cli(r, r.d.Dir, "apps delete --id SIM2 --force") }, "it does not exist now, and the run did not delete it", nil},
		"missing zone": {func(r run) { cli(r, r.d.Dir, "storage zones delete 5001 --force") }, "it does not exist now, and the run did not delete it", nil},
		"stopped app":  {func(r run) { cli(r, r.d.Dir, "apps undeploy --id SIM2 --force") }, "the app is not active", nil},
		"second app":   {func(r run) { r.p.Set(func(p *fake.Platform) { p.Faults.Second = true }) }, "the ID and the name do not belong together", []string{"SRC", "SRC"}},
		"planned name": {func(r run) {
			dir := r.TempDir()
			text := `{"app":{"name":"` + planned(r.T, r.d, "dst") + `","regions":["DE"],"containers":{"db":{"image":"x@y","env":{},"endpoints":[],"volumes":[{"name":"v","size":1}]}}}}`
			if err := cmpErr(os.WriteFile(dir+"/bunny.jsonc", []byte(text), 0o600), os.WriteFile(dir+"/.env", nil, 0o600)); err != nil {
				r.Fatal(err)
			}
			cli(r, dir, "apps deploy --container db")
		}, "a resource already has this name, but the run did not create it", []string{"DST"}},
		"other specification":        {func(r run) { edit(r.T, r.d, "ledger.json", `"max_hours": 1`, `"max_hours": 2`) }, "are not the ones of the start", nil},
		"other specification, again": {func(r run) { edit(r.T, r.d, "evidence/report.json", `"seed": "magic"`, `"seed": "other"`) }, "are not the ones of the start", nil},
		"more time":                  {func(r run) { edit(r.T, r.d, "evidence/report.json", `"expires": "2`, `"expires": "3`) }, "are not the ones of the start", nil},
		"a step is not there":        {func(r run) { edit(r.T, r.d, "progress.json", `"passwords",\s*`, ``) }, "does not fit the files", nil},
		"older build":                {func(r run) { os.Remove(filepath.Join(r.d.Dir, "progress.json")) }, "no saved progress", nil},
		"no passwords":               {func(r run) { os.Remove(filepath.Join(r.d.Dir, "private/secrets.json")) }, "does not have the passwords", nil},
		"other CLI for the cleanup": {func(r run) {
			edit(r.T, r.d, "progress.json", `"closed": false`, `"closed": true`)
			r.p.Set(func(p *fake.Platform) { p.Faults.Version = "0.0.1" })
		}, "the CLI does not have the version", nil},
		"volume elsewhere": {func(r run) { r.p.Set(func(p *fake.Platform) { p.Faults.Volume = "region" }) }, "in the region of the target", nil},
		"volume twice":     {func(r run) { r.p.Set(func(p *fake.Platform) { p.Faults.Volume = "second" }) }, "in the region of the target", nil},
		"other CLI":        {func(r run) { r.p.Set(func(p *fake.Platform) { p.Faults.Version = "0.0.1" }) }, "the CLI does not have the version", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := startLarge(t, fake.Large())
			after, at := "", loading
			if strings.HasPrefix(name, "volume") { // Directly before the passwords go out.
				after, at = loaded, "apps endpoints list"
			}
			die(t, p, d, false, after, at, kill, nil)
			names := strings.NewReplacer("SRC", planned(t, d, "src"), "DST", planned(t, d, "dst"))
			c.plant(run{t, p, d})
			d.Time.Ready = 300 * time.Millisecond
			before := len(p.Calls())
			s, err := d.Continue(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.want) || s.Result != "" {
				t.Errorf("%+v %v", s, err)
			}
			if calls := p.Calls()[before:]; slices.ContainsFunc(calls, changes) || strings.Contains(strings.Join(calls, "\n"), "apps env") || strings.Contains(strings.Join(calls, "\n"), "console") {
				t.Errorf("a refusal changes something: %q", calls)
			}
			p.Set(func(p *fake.Platform) { p.Faults = fake.Faults{} })
			err = driver(p.CLI(), d.Dir).Cleanup(t.Context())
			if c.left == nil {
				if err != nil {
					t.Error(err)
				}
				clean(t, p, d.Dir)
				return
			}
			want := slices.Clone(foreign[:1])
			for _, name := range c.left {
				want = append(want, names.Replace(name))
			}
			if left := p.Left(); !slices.Equal(left, append(want, foreign[1])) {
				t.Errorf("left: %q, %v", left, err)
			}
		})
	}
}

func planned(t *testing.T, d *host.Driver, part string) string {
	t.Helper()
	text, _ := os.ReadFile(filepath.Join(d.Dir, "ledger.json"))
	name := regexp.MustCompile(`mpg-drill-[0-9a-f]{8}-` + part).FindString(string(text))
	if name == "" {
		t.Fatal("the ledger has no " + part)
	}
	return name
}

// TestContinueFails has steps that cannot go on. The run names the step, and cleans up.
func TestContinueFails(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	drop := func(call string) func(*fake.Platform, *host.Driver) {
		return func(p *fake.Platform, _ *host.Driver) {
			p.Set(func(p *fake.Platform) { p.Faults.Drop = map[string]int{call: 1} })
		}
	}
	for name, c := range map[string]struct {
		after, at string
		// first comes before the start, and then after the death.
		first, then func(*fake.Platform, *host.Driver)
		want        string
		// never is a command that must not start.
		never string
	}{
		"zone":   {at: "storage zones create", want: `the run continued, but the step "zone" failed: the creation of `},
		"source": {at: "apps deploy", want: `the run continued, but the step "source" failed: the creation of `},
		"lost job": {at: "job.sh output load-parts", want: `the run continued, but the step "load" failed: the job load-parts has no record of its end`, then: func(p *fake.Platform, _ *host.Driver) {
			os.Remove(filepath.Join(p.Dir, "volume-SIM2/jobs/load-parts/result"))
		}},
		"no job":      {at: "job.sh start load-parts", first: drop("job.sh start load-parts"), want: `the run continued, but the step "load" failed: the job load-parts did not start, and it must not start again`},
		"no settings": {at: "apps env push", first: drop("apps env push"), want: `the run continued, but the step "backups on" failed: no start with backups`},
		"no new app": {after: "apps delete --id SIM2", at: "apps deploy", first: func(p *fake.Platform, d *host.Driver) {
			p.Set(at("apps delete --id SIM2", fake.Faults{Drop: map[string]int{"apps deploy": 1}}))
		}, want: `the run continued, but the step "new app" failed: no sign of`},
		"no approval":   {at: "apps env set", first: drop("apps env set"), want: `the run continued, but the step "restore" failed: restore: no start of the restore`},
		"nobody looked": {at: "apps env push", want: "nobody looked at the free space for ", then: func(_ *fake.Platform, d *host.Driver) { edit(t, d, "progress.json", `("ended": ")20\d\d`, "${1}2020") }},
		"cleanup by hand": {at: loading, want: "the cleanup began before the end of the run", then: func(_ *fake.Platform, d *host.Driver) {
			edit(t, d, "progress.json", `"closed": false`, `"closed": true`)
		}},
		"failed before":               {at: "apps undeploy --id SIM2", first: func(p *fake.Platform, _ *host.Driver) { p.Set(func(p *fake.Platform) { p.Faults.Scale = "source" }) }, want: "chunk 1 of documents is different: 16999 rows"},
		"new app with another digest": {after: "apps delete --id SIM2", at: "apps deploy", never: "apps env set", want: "does not exist with this digest", then: func(p *fake.Platform, _ *host.Driver) { p.Set(func(p *fake.Platform) { p.Faults.OtherImage = true }) }},
		"new app in another region":   {after: "apps delete --id SIM2", at: "apps deploy", never: "apps env set", want: "in the region of the target", then: func(p *fake.Platform, _ *host.Driver) { p.Set(func(p *fake.Platform) { p.Faults.Volume = "region" }) }},
		"stopped before the backups": {after: loaded, at: "apps endpoints list", never: "apps env push", want: `the step "backups on" failed: no ready app`, then: func(p *fake.Platform, d *host.Driver) {
			p.CLI().Run(t.Context(), d.Dir, strings.Fields("apps undeploy --id SIM2 --force --profile SIMULATED --output json"))
		}},
		"lost order": {at: "SIM3 .*job.sh start check-parts", first: func(p *fake.Platform, _ *host.Driver) {
			p.Set(func(p *fake.Platform) { p.Faults.Scale = "lost order" })
		}, want: "but they were confirmed before the last upload"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := startLarge(t, fake.Large())
			if c.first != nil {
				c.first(p, d)
			}
			die(t, p, d, false, c.after, c.at, kill, nil)
			if c.then != nil {
				c.then(p, d)
			}
			d.Time.Ready, d.Time.Late = 2*time.Second, time.Second
			s, err := d.Continue(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.want) || s.Result != "fail" || s.Cleanup != "complete" || s.Scale.Continued != 1 || s.Scale.Integrity != "not-proven" {
				t.Errorf("%+v %+v\n%v", s, s.Scale, err)
			}
			if c.never != "" && count(p, c.never) > 0 {
				t.Errorf("%q started", c.never)
			}
			once(t, p)
			clean(t, p, d.Dir)
		})
	}
}

// TestContinueLimits has a second driver during the run, and a run whose time is over.
func TestContinueLimits(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	spec := fake.Large()
	spec.MaxHours, spec.VolumeSpeed = 6.0/3600, 1e9
	p, d := startLarge(t, spec)
	die(t, p, d, false, "", loading, kill, func() {
		if _, err := d.Continue(t.Context()); err == nil || !strings.Contains(err.Error(), "a different process uses this run") {
			t.Errorf("a second driver: %v", err)
		}
	})
	report, err := scale.OpenReport(filepath.Join(d.Dir, "evidence"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(report.Expires))
	before := len(p.Calls())
	if _, err := d.Continue(t.Context()); err == nil || !strings.Contains(err.Error(), "the time limit of the run is over") || len(p.Calls()) != before {
		t.Errorf("%v", err)
	}
	if err := d.Cleanup(t.Context()); err != nil {
		t.Error(err)
	}
	clean(t, p, d.Dir)
	if s, err := d.Continue(t.Context()); err == nil || !strings.Contains(err.Error(), "the cleanup began before the end of the run") || s.Cleanup != "complete" {
		t.Errorf("after a cleanup: %+v %v", s, err)
	}
}

// TestContinueDeadline has proofs that need all of the time, or nearly all. No change starts
// after the first limit.
func TestContinueDeadline(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	for name, at := range map[string]string{"over": "apps list", "nearly over": loading} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := startLarge(t, fake.Large())
			die(t, p, d, false, "", loading, kill, nil)
			report, err := scale.OpenReport(filepath.Join(d.Dir, "evidence"))
			if err != nil {
				t.Fatal(err)
			}
			starts := regexp.MustCompile("apps env|apps deploy|zones create|job.sh start")
			before := len(p.Calls())
			var s host.Summary
			synctest.Test(t, func(t *testing.T) {
				// Only the driver uses this clock. End the run during the proofs or the first load check.
				time.Sleep(time.Until(report.Expires) - time.Second)
				expired := false
				d.CLI = watchCLI{p.CLI(), func(ctx context.Context, call string) {
					if !time.Now().Before(report.Expires) && starts.MatchString(call) {
						t.Errorf("after the limit: %s", starts.FindString(call))
					}
					if !expired && strings.Contains(call, at) {
						if end, _ := ctx.Deadline(); !end.Equal(report.Expires) {
							t.Errorf("%s has the wrong deadline: %v, want %v", at, end, report.Expires)
						}
						expired = true
						time.Sleep(time.Until(report.Expires) + time.Nanosecond)
					}
				}}
				s, err = d.Continue(t.Context())
				if !expired {
					t.Error("the driver did not reach the command at the time limit")
				}
			})
			d.CLI = p.CLI()
			if name == "over" {
				if err == nil || !strings.Contains(err.Error(), "the time limit of the run is over") || s.Result != "" || slices.ContainsFunc(p.Calls()[before:], changes) {
					t.Errorf("%+v %v", s, err)
				}
				if err := d.Cleanup(t.Context()); err != nil {
					t.Error(err)
				}
			} else if !errors.Is(err, context.DeadlineExceeded) || s.Result != "fail" {
				t.Errorf("%+v %v", s, err)
			}
			clean(t, p, d.Dir)
		})
	}
}

// TestOlderFolder reads folders from before the saved progress: the stand-in recorded one of a
// driver that died, and one of a complete run.
func TestOlderFolder(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]bool{"open": true, "closed": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := start(t)
			text, err := os.ReadFile(filepath.Join("testdata/older", name, "ledger.json"))
			if err = cmpErr(err, os.Mkdir(d.Dir, 0o700), os.Mkdir(d.Dir+"/empty", 0o700), os.Mkdir(d.Dir+"/evidence", 0o700), os.WriteFile(d.Dir+"/ledger.json", text, 0o600)); err != nil {
				t.Fatal(err)
			}
			if open { // The same resources, with the same IDs.
				dir := t.TempDir()
				app := `{"app":{"name":"` + planned(t, d, "src") + `","regions":["DE"],"containers":{"db":{"image":"x@y","env":{},"endpoints":[],"volumes":[{"name":"postgres-data","size":2}]}}}}`
				if err := cmpErr(os.WriteFile(dir+"/bunny.jsonc", []byte(app), 0o600), os.WriteFile(dir+"/.env", nil, 0o600)); err != nil {
					t.Fatal(err)
				}
				for _, command := range []string{"storage zones create " + planned(t, d, "s3") + " --region DE --s3 --force", "apps deploy --container db"} {
					if reply, err := p.CLI().Run(t.Context(), dir, strings.Fields(command+" --profile SIMULATED --output json")); err != nil || reply.Code != 0 {
						t.Fatal(command, reply.Code, err)
					}
				}
			}
			before := len(p.Calls())
			if _, err := d.Continue(t.Context()); err == nil || !strings.Contains(err.Error(), "no saved progress") || len(p.Calls()) != before {
				t.Errorf("continue: %v", err)
			}
			if err := d.Cleanup(t.Context()); err != nil {
				t.Error(err)
			}
			if n := count(p, "apps delete --id SIM2") + count(p, "storage zones delete 5001"); open != (n == 2) {
				t.Errorf("%d deletions", n)
			}
			clean(t, p, d.Dir)
		})
	}
}

// TestContinueOldZone has a record from before the region of the zone, and no zone yet.
func TestContinueOldZone(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := startLarge(t, fake.Large())
	die(t, p, d, false, "", "apps list", kill, nil)
	if count(p, "storage zones create") != 0 {
		t.Fatal("the zone is there")
	}
	edit(t, d, "ledger.json", `("name":\s*"`+planned(t, d, "s3")+`",\s*)"region":\s*"[A-Z]+",`, "$1")
	s, err := d.Continue(t.Context())
	good(t, d, s, err)
	if count(p, "storage zones create") != 1 || count(p, "--region DE --tier ssd") != 1 {
		t.Errorf("the zone is not in the region of an old record: %q", p.Calls())
	}
}

// TestContinueGuide compares the table of the guide with the steps.
func TestContinueGuide(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range moments {
		if m.step != "" && !strings.Contains(string(text), "| `"+m.step+"` |") {
			t.Errorf("the guide does not have the step %q", m.step)
		}
	}
}

// TestContinueRealImage kills the driver during the load in the real image. It is no evidence
// for bunny.net.
func TestContinueRealImage(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	p, d := realImage(t)
	d.Config = host.ScaleConfig(fake.Config.Profile, fake.Config.Registry, fake.Large())
	die(t, p, d, false, "", loading, shutdown, nil)
	s, err := d.Continue(t.Context())
	good(t, d, s, err)
	once(t, p)
	if s.Scale.Continued != 1 || !slices.Equal(s.Scale.ContinuedIn, []string{"load"}) {
		t.Errorf("%+v", s.Scale)
	}
}
