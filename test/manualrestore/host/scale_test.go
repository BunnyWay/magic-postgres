package host_test

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

func startLarge(t *testing.T) (*fake.Platform, *host.Driver) {
	t.Helper()
	p, d := start(t)
	d.Config = host.ScaleConfig(fake.Config.Profile, fake.Config.Registry, fake.Large())
	return p, d
}

// good proves the complete evidence of a large run, and that it claims no loss.
func good(t *testing.T, d *host.Driver, s host.Summary, err error) {
	t.Helper()
	if err != nil || s.Result != "pass" || s.Cleanup != "complete" || !slices.Equal(s.Passed, []string{"latest"}) || s.Scale == nil {
		t.Fatalf("%+v\n%v", s, err)
	}
	r := s.Scale
	if r.Integrity != "good" || r.RPO != "not-measured" || !slices.Contains(r.Open, scale.LossNotMeasured) || s.Failover != "not-tested" ||
		r.Confirmed != 30 || r.Missing != 0 || r.Uncertain != 0 || r.Source == nil || r.Destination == nil {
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
	t.Parallel()
	p, d := startLarge(t)
	d.Config.Scale.Region = "NY" // The stand-in still wants the zone in DE.
	s, err := d.Run(t.Context())
	good(t, d, s, err)
	clean(t, p, d.Dir)
	if len(s.Scale.Open) != 1 {
		t.Errorf("not proven: %q", s.Scale.Open)
	}
	step := regexp.MustCompile(`-f /tmp/drill/(seed\.sql)|magic-postgres (backup now)|job\.sh ((?:start|peak|stop) [\w-]+)|^(apps undeploy --id SIM2)|-v (n=1 )`)
	var got []string
	for _, call := range p.Calls() {
		if m := step.FindStringSubmatch(call); m != nil {
			got = append(got, strings.TrimSpace(strings.Join(m[1:], "")))
		}
	}
	want := []string{"seed.sql", "start watch", "start load", "start archived", "backup now", "start after-backup", "start tail", "start check-source", "n=1", "peak watch", "stop watch",
		"apps undeploy --id SIM2", "start watch", "start latest", "start check-copy", "peak watch", "stop watch", "apps undeploy --id SIM2"}
	if !slices.Equal(got, want) {
		t.Errorf("the order is %q", got)
	}
}

func TestScaleFailures(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set    func(*fake.Platform)
		reason string
		never  string
	}{
		"full volume":    {func(p *fake.Platform) { p.Faults.Scale = "full" }, "the job load failed with the code 3: the error of Postgres has the code 53100", "backup now"},
		"damaged source": {func(p *fake.Platform) { p.Faults.Scale = "source" }, "chunk 1 of documents is different", " -v n="},
		"damaged copy":   {func(p *fake.Platform) { p.Faults.Scale = "copy" }, "check of the copy: chunk 1 of documents is different", ""},
		"lost order":     {func(p *fake.Platform) { p.Faults.Scale = "lost order" }, "missing without a volume loss", ""},
		"nobody watches": {func(p *fake.Platform) { p.Faults.Scale = "no watch" }, "nobody watched the volume", "SIM3"},
		"no backup":      {func(p *fake.Platform) { p.Faults.Drop = map[string]int{"magic-postgres backup now": 1} }, "backup now", "start tail"},
		"cut load": {func(p *fake.Platform) {
			p.Faults.Cut = map[string]int{"job.sh start load": 1, "job.sh output load": 99}
		}, "output load: the command did not end normally", "backup now"},
		"no order arrives": {func(p *fake.Platform) { p.Faults.Drop = map[string]int{" -v n=": 99} }, "confirmed no order", "SIM3"},
		"failed restore": {func(p *fake.Platform) {
			p.Faults.Recover = map[string]string{"latest": "result=fail\nreason=the volume is too small\n"}
		}, "the volume is too small", "start check-copy"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := startLarge(t)
			p.Set(c.set)
			s, err := d.Run(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.reason) || s.Result != "fail" || s.Cleanup != "complete" ||
				s.Scale == nil || s.Scale.Integrity != "not-proven" || s.Scale.RPO != "not-measured" {
				t.Errorf("%+v\n%v", s.Scale, err)
			}
			if err != nil && strings.Contains(err.Error(), fake.Hunter) {
				t.Error("a raw line is in the error")
			}
			if c.never != "" && count(p, c.never) > 0 {
				t.Errorf("%q started", c.never)
			}
			clean(t, p, d.Dir)
		})
	}
}

// TestScaleOrders loses one answer. The order is then uncertain, and not missing.
func TestScaleOrders(t *testing.T) {
	t.Parallel()
	p, d := startLarge(t)
	p.Set(func(p *fake.Platform) { p.Faults.Lose = map[string]int{" -v n=7 ": 1} })
	s, err := d.Run(t.Context())
	if err != nil || s.Scale.Confirmed != 29 || s.Scale.Uncertain != 1 || s.Scale.Missing != 0 {
		t.Errorf("%+v %v", s.Scale, err)
	}
	clean(t, p, d.Dir)
}

// TestScaleInterrupted ends the run in each long step. The time limit works the same way.
func TestScaleInterrupted(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"start watch", "status load", "status tail", " -v n=3 ", "peak watch", "status latest", "status check-copy"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			p, d := startLarge(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p.Set(func(p *fake.Platform) {
				p.Hook = func(call string) {
					if strings.Contains(call, at) {
						cancel()
					}
				}
			})
			if s, err := d.Run(ctx); err == nil || s.Result != "fail" || s.Cleanup != "complete" {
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

func TestScaleRefused(t *testing.T) {
	t.Parallel()
	for want, change := range map[string]func(*scale.Spec){
		"size: 10.0 GB at most":  func(s *scale.Spec) { s.Size, s.AllowLarge, s.SourceVolume, s.RestoreVolume = 11e9, true, 40e9, 40e9 },
		"allow_large":            func(s *scale.Spec) { s.Size, s.SourceVolume, s.RestoreVolume = 10e9, 30e9, 30e9 },
		"two chunks":             func(s *scale.Spec) { s.Size = 45e6 },
		"source_volume: 6.0 GB":  func(s *scale.Spec) { s.Size, s.AllowLarge = 2e9, true },
		"40 GB at most":          func(s *scale.Spec) { s.SourceVolume, s.RestoreVolume = 41e9, 41e9 },
		"same number":            func(s *scale.Spec) { s.RestoreVolume = 3e9 },
		"only DE":                func(s *scale.Spec) { s.Region, s.Runtime = "local", "docker" },
		"max_hours: 12":          func(s *scale.Spec) { s.MaxHours = 13 },
		"25 USD at most":         func(s *scale.Spec) { s.Budget.Limit = 26 },
		"budget: not set":        func(s *scale.Spec) { s.Budget = nil },
		"spent is not set":       func(s *scale.Spec) { s.Budget.Spent = nil },
		"seed":                   func(s *scale.Spec) { s.Seed = "'; drop" },
		"disposable":             func(s *scale.Spec) { s.Disposable = false },
		"image: use a name with": func(s *scale.Spec) { s.Image = "x" },
	} {
		s := fake.Large()
		change(&s)
		p, d := start(t)
		d.Config = host.ScaleConfig(fake.Config.Profile, fake.Config.Registry, s)
		if _, err := d.Run(t.Context()); err == nil || !strings.Contains(err.Error(), want) || len(p.Calls()) > 0 {
			t.Errorf("%s: %v", want, err)
		}
	}
}

// TestScaleRealImage does the large run with 75 MB, the image of the project, and the
// local S3 stand-in. It is no evidence for bunny.net, or for 10 GB.
func TestScaleRealImage(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	_, d := realImage(t)
	d.Config = host.ScaleConfig(fake.Config.Profile, fake.Config.Registry, fake.Large())
	s, err := d.Run(t.Context())
	good(t, d, s, err)
	r := s.Scale
	t.Logf("%+v\nsource %+v\ndestination %+v", r, r.Source, r.Destination)
	for name, v := range map[string]float64{"load": r.Seconds.Load, "backup": r.Seconds.Backup, "tail": r.Seconds.Tail, "transfer": r.Seconds.Transfer, "replay": r.Seconds.Replay,
		"ready": r.Seconds.Ready, "stop": r.Seconds.Stop, "destination": r.Seconds.Destination} {
		if v <= 0 {
			t.Errorf("%s has no time", name)
		}
	}
	// The container sees a volume with 2 GB, so only the loss of writes stays open.
	if !slices.Equal(r.Open, []string{scale.LossNotMeasured}) {
		t.Errorf("not proven: %q", r.Open)
	}
	// One of the two chunks is in the backup, and the other one only in change files.
	if r.Backup < 50e6 || r.Backup > 65e6 || r.Data < 70e6 || r.Tail < 33e6 || r.Source.MostWAL < 1e6 || r.Destination.MostUsed-r.Destination.FirstUsed < 70e6 {
		t.Error("a size is too small")
	}
}
