package host_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

func startLarge(t *testing.T, s scale.Spec) (*fake.Platform, *host.Driver) {
	t.Helper()
	p, d := start(t)
	d.Config, d.Time.Poll = host.ScaleConfig(fake.Config.Profile, fake.Config.Registry, s), 30*time.Millisecond
	return p, d
}

// good proves the complete evidence of a large run, and that it claims no loss.
func good(t *testing.T, d *host.Driver, s host.Summary, err error) {
	t.Helper()
	if err != nil || s.Result != "pass" || s.Cleanup != "complete" || !slices.Equal(s.Passed, []string{"restore-approval"}) || s.Scale == nil {
		t.Fatalf("%+v\n%v", s, err)
	}
	r := s.Scale
	if r.Integrity != "good" || r.RPO != "not-measured" || !slices.Contains(r.Open, scale.LossNotMeasured) || s.Failover != "not-tested" ||
		r.Confirmed < 22 || r.Uploaded < 10 || r.Missing != 0 || r.Source == nil || r.Destination == nil || r.Next <= r.Label || r.Writes != (r.During > 0) {
		t.Errorf("%+v", r)
	}
	report, err := scale.OpenReport(filepath.Join(d.Dir, "evidence"))
	if err != nil || report.Loss != nil || !slices.Equal(report.Missing(), []string{scale.LossNotMeasured}) {
		t.Errorf("%+v %v", report, err)
	}
	m, err := scale.ReadManifest(filepath.Join(d.Dir, "evidence/manifest.json"))
	if err != nil || m.Sum() != report.Manifest || m.Data != r.Data {
		t.Errorf("the manifest does not fit: %v", err)
	}
	var back host.Summary
	text, _ := os.ReadFile(filepath.Join(d.Dir, "evidence/summary.json"))
	if json.Unmarshal(text, &back) != nil || back.Scale == nil || back.Scale.RPO != "not-measured" {
		t.Errorf("%s", text)
	}
}

func TestScale(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := startLarge(t, fake.Large())
	s, err := d.Run(t.Context())
	good(t, d, s, err)
	clean(t, p, d.Dir)
	if len(s.Scale.Open) != 1 || !s.Scale.Writes || s.Scale.Uncertain != 0 || s.Scale.Late != 0 {
		t.Errorf("%+v", s.Scale)
	}
	step := regexp.MustCompile(`job\.sh (start [\w-]+)|^(apps (?:deploy|env \w+|undeploy|delete))|-v (n=1 )`)
	var got []string
	for _, call := range p.Calls() {
		if m := step.FindStringSubmatch(call); m != nil {
			got = append(got, strings.TrimSpace(strings.Join(m[1:], "")))
		}
	}
	want := []string{"apps deploy", "start load-parts", "apps env push", "n=1", "start tail", "start check-parts", "start archived", "apps undeploy", "apps delete",
		"apps deploy", "apps env set", "start check-parts", "apps undeploy", "apps delete"}
	if !slices.Equal(got, want) {
		t.Errorf("the order is %q", got)
	}
	// The copy of the files needs much of a small backup.
	if !regexp.MustCompile(`(?s)check\.sql\.b64.* -v n=\d+ .*job\.sh start tail`).MatchString(strings.Join(p.Calls(), "\n")) {
		t.Error("no order went out during the copy of the files")
	}
	// Only the image itself makes the backups and the restore.
	if count(p, "backup now")+count(p, "recover.sh")+count(p, "--read-only") > 0 {
		t.Error("the run used a different way")
	}
}

// TestScaleFull has the numbers of 80 GB.
func TestScaleFull(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := startLarge(t, fake.Full())
	d.CLI = p.CLI() // Exercise every command through the executable.
	var approval time.Time
	p.Set(func(p *fake.Platform) {
		p.Hook = func(call string) {
			if strings.Contains(call, "apps env set") {
				approval = time.Now()
			}
		}
	})
	s, err := d.Run(t.Context())
	good(t, d, s, err)
	clean(t, p, d.Dir)
	if at := s.Scale.Destination.Began; at.IsZero() || at.After(approval) {
		t.Errorf("the time without a look on the new volume begins at %v, after the approval at %v", at, approval)
	}
	m, err := scale.ReadManifest(filepath.Join(d.Dir, "evidence/manifest.json"))
	if err != nil || m.Layout.Chunks != 2388 || len(m.Digests) != 3*2388 || len(s.Scale.Open) != 1 {
		t.Errorf("%d chunks, %q, %v", m.Layout.Chunks, s.Scale.Open, err)
	}
	if r := s.Scale; r.Needs < 80e9 || r.Source.LeastFree < r.Needs || r.Destination.Looks < 1 {
		t.Errorf("%+v", r)
	}
	if count(p, " part check-parts 9") != 2 || count(p, "output check-parts") != 0 || count(p, "DRILL_FLOOR=6000000000 ") != 5 {
		t.Errorf("parts %d, starts with a floor %d", count(p, " part check-parts "), count(p, "DRILL_FLOOR=6000000000 "))
	}
}

func TestScaleFailures(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	const check = "SIM3 .*job.sh start check-parts"
	for name, c := range map[string]struct {
		full   bool
		set    func(*fake.Faults)
		reason string
		never  string
	}{
		"full":            {reason: "the job load-parts failed with the code 3: the error of Postgres has the code 53100", never: "env push"},
		"source":          {reason: "chunk 1 of documents is different: 16999 rows", never: "SIM3"},
		"copy":            {reason: "check of the copy: chunk 1 of documents is different: 16999 rows"},
		"lost order":      {reason: "for example order 1, but they were confirmed before the last upload"},
		"refused restore": {reason: "restore: the image refused the restore with MP417", never: check},
		"no refusal":      {reason: "the image did not wait for the approval: MP202", never: "env set"},
		"no next backup":  {reason: "after the restore: "},
		"cut load": {set: func(f *fake.Faults) {
			f.Cut = map[string]int{"job.sh start load-parts": 1, "job.sh output load-parts": 99}
		}, reason: "output load-parts: the command did not end normally", never: "env push"},
		"no order arrives": {set: func(f *fake.Faults) { f.Drop = map[string]int{" -v n=": 9999} }, reason: "confirmed no order", never: "SIM3"},
		"small room":       {full: true, reason: "86.0 GB of free space, and the run can need", never: "job.sh start"},
		"other disk":       {full: true, reason: "the container sees a volume with 500.0 GB", never: "job.sh start"},
		"low load-parts":   {full: true, reason: "too little free space, so the job load-parts ended", never: "env push"},
		"full backup":      {full: true, reason: "the volume has only 6.0 GB of free space", never: "SIM3"},
		"full restore":     {full: true, reason: "restore: the volume has only 6.0 GB of free space", never: check},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spec := fake.Large()
			if c.full {
				spec = fake.Full()
			}
			p, d := startLarge(t, spec)
			p.Set(func(p *fake.Platform) {
				if p.Faults.Scale = name; c.set != nil {
					c.set(&p.Faults)
				}
			})
			var s host.Summary
			var err error
			if name == "no next backup" {
				s, err = noNextBackup(t, d)
			} else {
				s, err = d.Run(t.Context())
			}
			if err == nil || !strings.Contains(err.Error(), c.reason) || s.Result != "fail" || s.Cleanup != "complete" ||
				s.Scale == nil || s.Scale.Integrity != "not-proven" || s.Scale.RPO != "not-measured" {
				t.Errorf("%+v\n%v", s.Scale, err)
			}
			if err != nil && strings.Contains(err.Error(), fake.Hunter) {
				t.Error("a raw line is in the error")
			}
			if c.never != "" && slices.ContainsFunc(p.Calls(), regexp.MustCompile(c.never).MatchString) {
				t.Errorf("%q started", c.never)
			}
			clean(t, p, d.Dir)
		})
	}
}

// noNextBackup stops the wait only after the driver rejects the old backup.
func noNextBackup(t *testing.T, d *host.Driver) (host.Summary, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// A longer command limit lets us check the deadline of the run on the status command.
	d.Time.Call = 2 * time.Hour
	looks := 0
	d.CLI = watchCLI{d.CLI, func(ctx context.Context, call string) {
		if !strings.Contains(call, "--id SIM3 ") || !strings.Contains(call, "magic-postgres status") {
			return
		}
		looks++
		if looks == 2 {
			report, err := scale.OpenReport(filepath.Join(d.Dir, "evidence"))
			if err != nil {
				t.Fatal(err)
			}
			if end, _ := ctx.Deadline(); !end.Equal(report.Expires) {
				t.Errorf("status has the wrong deadline: %v, want %v", end, report.Expires)
			}
			cancel()
		}
	}}
	s, err := d.Run(ctx)
	if looks != 2 || !errors.Is(err, context.Canceled) {
		t.Errorf("the driver did not wait for a new backup: %d status commands, %v", looks, err)
	}
	return s, err
}

// TestScaleUnknown loses answers. An order is then uncertain, and not missing. The
// container and the log tell if the settings arrived. An order after the last upload can
// be missing.
func TestScaleUnknown(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := startLarge(t, fake.Large())
	p.Set(func(p *fake.Platform) {
		p.Faults.Scale = "late loss"
		p.Faults.Lose = map[string]int{" -v n=7 ": 1, "apps env push": 1, "apps env set": 1}
	})
	s, err := d.Run(t.Context())
	good(t, d, s, err)
	if s.Scale.Uncertain != 1 || s.Scale.Late != 3 {
		t.Errorf("%+v", s.Scale)
	}
	clean(t, p, d.Dir)
}

// TestScaleInterrupted ends the run in each long step. The time limit works the same way.
func TestScaleInterrupted(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	for _, at := range []string{"SIM2 .*status load-parts", "part check-parts 3", "env push", "SIM2 .*status tail", " -v n=3 ", "undeploy --id SIM2", "delete --id SIM2",
		"SIM3/logs.search=MP420", "env set", "SIM3/logs.search=MP406", "SIM3 .*status check-parts", "SIM3 .*magic-postgres status"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			p, d := startLarge(t, fake.Full())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			moment := regexp.MustCompile(at)
			p.Set(func(p *fake.Platform) {
				p.Hook = func(call string) {
					if moment.MatchString(call) {
						cancel()
					}
				}
			})
			if s, err := d.Run(ctx); err == nil || s.Result != "fail" || s.Cleanup != "complete" || ctx.Err() == nil {
				t.Errorf("%+v %v", s, err)
			}
			clean(t, p, d.Dir)
			// A new process also accepts the ledger of a large run.
			if err := d.Cleanup(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestScaleFast has backups that begin and end in the same second.
func TestScaleFast(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := startLarge(t, fake.Large())
	p.Set(func(p *fake.Platform) { p.Faults.Scale = "fast backup" })
	s, err := d.Run(t.Context())
	good(t, d, s, err)
	if s.Scale.Seconds.Backup != 1 || s.Scale.Seconds.Next != 1 {
		t.Errorf("%+v", s.Scale.Seconds)
	}
}

// TestScaleBusy has a platform that shows an app with new settings late as active. The first look at
// the free space and the first order do not wait for it, but the next step does.
func TestScaleBusy(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := startLarge(t, fake.Large())
	p.Set(func(p *fake.Platform) { p.Faults.Busy = 8 })
	s, err := d.Run(t.Context())
	good(t, d, s, err)
	for _, c := range []struct{ change, id, early, next string }{{"apps env push", "SIM2", "df --output", "start tail"}, {"apps env push", "SIM2", " -v n=1 ", "start tail"},
		{"apps env set", "SIM3", "df --output", "search=MP407"}} {
		calls, shows, look := p.Calls(), 0, 0
		for _, call := range calls[slices.IndexFunc(calls, func(call string) bool { return strings.Contains(call, c.change) }):] {
			if strings.Contains(call, "apps show --id "+c.id) {
				shows++
			} else if look == 0 && strings.Contains(call, c.early) {
				look = shows
			} else if strings.Contains(call, c.next) {
				break
			}
		}
		if look != 1 || shows <= 8 {
			t.Errorf("%s: the first %q came after %d answers, and the next step after %d", c.change, c.early, look, shows)
		}
	}
}

// TestScaleParts damages one part of a long output. The sum shows it, and a new read
// repairs it.
func TestScaleParts(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	for fault, set := range map[string]func(*fake.Faults, map[string]int){
		"a line is missing": func(f *fake.Faults, m map[string]int) { f.Thin = m },
		"the part is cut":   func(f *fake.Faults, m map[string]int) { f.Cut = m },
	} {
		p, d := startLarge(t, fake.Full())
		p.Set(func(p *fake.Platform) { set(&p.Faults, map[string]int{"part tail 4": 1}) })
		s, err := d.Run(t.Context())
		if err != nil || s.Result != "pass" || count(p, "part tail 0") != 2 {
			t.Errorf("%s: %v, %d reads", fault, err, count(p, "part tail 0"))
		}
	}
}

func TestScaleRefused(t *testing.T) {
	t.Parallel()
	small := map[string]func(*scale.Spec){
		"size: 10.0 GB at most":  func(s *scale.Spec) { s.Size, s.AllowLarge, s.SourceVolume, s.RestoreVolume = 11e9, true, 40e9, 40e9 },
		"allow_large":            func(s *scale.Spec) { s.Size, s.SourceVolume, s.RestoreVolume = 10e9, 30e9, 30e9 },
		"two chunks":             func(s *scale.Spec) { s.Size = 45e6 },
		"source_volume: 6.0 GB":  func(s *scale.Spec) { s.Size, s.AllowLarge = 2e9, true },
		"40 GB at most":          func(s *scale.Spec) { s.SourceVolume, s.RestoreVolume = 41e9, 41e9 },
		"same number":            func(s *scale.Spec) { s.RestoreVolume = 3e9 },
		"must be one of":         func(s *scale.Spec) { s.Region = "XX" },
		"only magic-containers":  func(s *scale.Spec) { s.Runtime = "docker" },
		"max_hours: 12":          func(s *scale.Spec) { s.MaxHours = 13 },
		"25 USD at most":         func(s *scale.Spec) { s.Budget.Limit = 26 },
		"budget: not set":        func(s *scale.Spec) { s.Budget = nil },
		"seed":                   func(s *scale.Spec) { s.Seed = "'; drop" },
		"disposable":             func(s *scale.Spec) { s.Disposable = false },
		"image: use a name with": func(s *scale.Spec) { s.Image = "x" },
	}
	full := map[string]func(*scale.Spec){
		"size: 10.0 GB at most": func(s *scale.Spec) { s.Full = false },
		"300 USD":               func(s *scale.Spec) { s.Budget.Limit = 301 },
		"must be one of":        func(s *scale.Spec) { s.Region = "XX" },
		"platform":              func(s *scale.Spec) { s.SourceVolume, s.RestoreVolume = 120e9, 120e9 },
		"max_hours: 21":         func(s *scale.Spec) { s.MaxHours = 22 },
	}
	try := func(want string, s scale.Spec, change func(*scale.Spec)) {
		change(&s)
		p, d := startLarge(t, s)
		if _, err := d.Run(t.Context()); err == nil || !strings.Contains(err.Error(), want) || len(p.Calls()) > 0 {
			t.Errorf("%s: %v", want, err)
		}
	}
	for want, change := range small {
		try(want, fake.Large(), change)
	}
	for want, change := range full {
		try(want, fake.Full(), change)
	}
}

// TestScaleRealImage does the large run with 75 MB, the image of the project, and the
// local S3 stand-in. It is no evidence for bunny.net, or for 80 GB.
func TestScaleRealImage(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	_, d := realImage(t)
	d.Config = host.ScaleConfig(fake.Config.Profile, fake.Config.Registry, fake.Large())
	liveOptions(d)
	s, err := d.Run(t.Context())
	good(t, d, s, err)
	sameFields(t, d, largeFolder)
	r := s.Scale
	t.Logf("%+v\nsource %+v\ndestination %+v", r, r.Source, r.Destination)
	for name, v := range map[string]float64{"load": r.Seconds.Load, "backup": r.Seconds.Backup, "tail": r.Seconds.Tail, "check of the source": r.Seconds.CheckSource,
		"restore": r.Seconds.Restore, "ready": r.Seconds.Ready, "check of the copy": r.Seconds.CheckCopy, "next backup": r.Seconds.Next, "all": r.Seconds.All} {
		if v <= 0 {
			t.Errorf("%s has no time", name)
		}
	}
	// One of the two chunks is in the backup, and perhaps the other one only in change files.
	if r.Data < 70e6 || r.Tail < 33e6 || r.Destination.MostUsed < 70e6 {
		t.Error("a size is too small")
	}
}
