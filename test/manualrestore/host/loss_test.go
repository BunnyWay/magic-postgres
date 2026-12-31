package host_test

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

func lossOf(d *host.Driver, class rpo.Class) *host.Driver {
	c := fake.Config
	d.Config = host.LossConfig(rpo.Spec{Class: class, Profile: c.Profile, Registry: c.Registry, Region: platform.Regions[0].Apps, Image: c.Image, Minutes: 30, Cleanup: 10, Allowance: 1})
	return d
}

func startLoss(t *testing.T) (*fake.Platform, *host.Driver) {
	t.Helper()
	p, d := startProcess(t)
	p.Set(func(p *fake.Platform) {
		p.Class = "local-stand-in"
		p.WaitForOrder = func(last int) { waitForOrder(t, d, last) }
	})
	return p, quick(d)
}

// The writer and the crash use separate connections. Only the journal proves delivery.
// Wait for the last order before the crash, even if the writer keeps its connection open.
func waitForOrder(t *testing.T, d *host.Driver, last int) {
	path := filepath.Join(d.Dir, "evidence", rpo.JournalFile)
	limit := time.After(d.Time.Ready)
	for {
		j, err := scale.ReadJournal(path)
		if err != nil {
			t.Error(err)
			return
		}
		if len(j.Orders) >= last && !j.Orders[last-1].Confirmed.IsZero() {
			return
		}
		select {
		case <-t.Context().Done(): // The test can kill the driver.
			return
		case <-limit:
			t.Errorf("the journal lacks the confirmation of order %d", last)
			return
		case <-time.After(d.Time.Poll):
		}
	}
}

func quick(d *host.Driver) *host.Driver {
	d.Class = "local-stand-in"
	// The checker counts only orders from 2 seconds after the backup.
	d.Time.Write, d.Time.Settle = 2500*time.Millisecond, time.Millisecond
	return lossOf(d, rpo.Simulated)
}

// short is the only problem of a rehearsal: the orders do not run for a minute.
const short = "without a pause of 5s. More than 1m0s is necessary"

func TestLoss(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := startLoss(t)
	s, err := d.Run(t.Context())
	if err == nil || s.Loss == nil || len(s.Loss.Problems) != 1 || !strings.Contains(s.Loss.Problems[0], short) || s.Cleanup != "complete" {
		t.Fatalf("%+v\n%v", s.Loss, err)
	}
	if l := s.Loss.Loss; l.Confirmed < 20 || l.Survived < 10 || l.Uncertain > 1 {
		t.Errorf("%+v", l)
	}
	clean(t, p, d.Dir)
	if text, _ := os.ReadFile(filepath.Join(d.Dir, "evidence/summary.json")); !strings.Contains(string(text), `"window_ns": `) {
		t.Errorf("the summary has no verdict: %s", text)
	}
	// The source is gone before the copy exists, and only the crash permits this.
	var got []string
	for _, call := range p.Calls() {
		for _, step := range []string{"stream.sql)", "kill -STOP", "undeploy --id SIM2", "delete --id SIM2", "apps deploy", "start latest"} {
			if strings.Contains(call, step) {
				got = append(got, step)
			}
		}
	}
	want := []string{"apps deploy", "stream.sql)", "kill -STOP", "undeploy --id SIM2", "delete --id SIM2", "apps deploy", "start latest"}
	if !slices.Equal(got, want) {
		t.Errorf("the order is %q", got)
	}
}

func TestLossFailures(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	for fault, c := range map[string]struct{ reason, never string }{
		"writer ends": {"the writer", "kill -STOP"},
		"no answers":  {"the writer", "kill -STOP"},
		"no crash":    {"there was no crash", "SIM3"},
		"late upload": {"changed after the crash", "SIM3"},
		// The driver ends the connection, and the run continues.
		"writer hangs": {short, "nothing"},
	} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			p, d := startLoss(t)
			p.Set(func(p *fake.Platform) { p.Faults.Loss = fault })
			s, err := d.Run(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.reason) || s.Result != "fail" || s.Cleanup != "complete" {
				t.Errorf("%+v\n%v", s, err)
			}
			if err != nil && strings.Contains(err.Error(), fake.Hunter) {
				t.Error("a raw line is in the error")
			}
			if count(p, c.never) > 0 {
				t.Errorf("%q started", c.never)
			}
			clean(t, p, d.Dir)
		})
	}
}

// TestLossUnknownCrash loses the answer of the crash. It never starts again, and the
// look shows what happened.
func TestLossUnknownCrash(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := startLoss(t)
	p.Set(func(p *fake.Platform) { p.Faults.Lose = map[string]int{"kill -STOP": 1} })
	s, err := d.Run(t.Context())
	if err == nil || s.Loss == nil || len(s.Loss.Problems) != 1 || !strings.Contains(s.Loss.Problems[0], short) || count(p, "kill -STOP") != 1 {
		t.Errorf("%+v %v", s.Loss, err)
	}
	clean(t, p, d.Dir)
}

// TestLossInterrupted ends the run in each step. A new process then finds nothing.
func TestLossInterrupted(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	for _, at := range []string{"status load", "stream.sql)", "kill -STOP", "s3_last=", "apps delete --id SIM2", "status latest"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			p, d := startLoss(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p.Set(func(p *fake.Platform) {
				p.Hook = func(call string) {
					if strings.Contains(call, at) {
						cancel()
					}
				}
			})
			if s, err := d.Run(ctx); err == nil || s.Result != "fail" || s.Cleanup != "complete" || s.Loss != nil {
				t.Errorf("%+v %v", s, err)
			}
			clean(t, p, d.Dir)
			if err := d.Cleanup(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestLossKilled kills the driver. Then a new process cleans up with the ledger.
func TestLossKilled(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"stream.sql)", "kill -STOP", "apps delete --id SIM2"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			p, d := startLoss(t)
			link := filepath.Join(p.Dir, "driver")
			if err := os.Symlink(self, link); err != nil {
				t.Fatal(err)
			}
			cmd, started, once := exec.Command(link, filepath.Join(p.Dir, "bunny"), d.Dir, "loss"), make(chan struct{}), sync.Once{}
			p.Set(func(p *fake.Platform) {
				p.Hook = func(call string) {
					if strings.Contains(call, at) {
						once.Do(func() { <-started; cmd.Process.Kill() })
					}
				}
			})
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			close(started)
			if err := cmd.Wait(); err == nil || err.Error() != "signal: killed" {
				t.Fatalf("the driver was not killed: %v", err)
			}
			if err := d.Cleanup(t.Context()); err != nil {
				t.Error(err)
			}
			clean(t, p, d.Dir)
		})
	}
}

func TestLossRefused(t *testing.T) {
	t.Parallel()
	for want, change := range map[string]func(*host.Driver){
		"allowance_usd":  func(d *host.Driver) { d.Config.Loss.Allowance = 6 },
		"do not fit":     func(d *host.Driver) { d.Config.GB = 3 },
		"stay apart":     func(d *host.Driver) { d.Config.Loss.Class = rpo.Platform },
		"run: use 8 hex": func(d *host.Driver) { d.Config.Loss.Run = "../x" },
	} {
		p, d := startLoss(t)
		change(d)
		if _, err := d.Run(t.Context()); err == nil || !strings.Contains(err.Error(), want) || len(p.Calls()) > 0 {
			t.Errorf("%s: %v", want, err)
		}
	}
}

// TestLossRealImage connects the real crash with a real recovery, in the real image and
// with the local S3 stand-in. RPO_TEST_IMAGE can name an image on this computer.
func TestLossRealImage(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image := os.Getenv("RPO_TEST_IMAGE")
	if image == "" {
		image = docker.Build(t, "../../..")
	}
	_, d := realApps(t, image)
	d.Time.Write, d.Time.Settle = 75*time.Second, 35*time.Second // BACKUP_INTERVAL is 30 seconds.
	lossOf(d, rpo.LocalImage)
	liveOptions(d)
	s, err := d.Run(t.Context())
	if err != nil || s.Result != "pass" || s.Loss == nil || s.Loss.Result != string(rpo.LocalImage) {
		t.Fatalf("%+v\n%+v\n%v", s, s.Loss, err)
	}
	sameFields(t, d, crashFolder)
	v, err := rpo.Check(filepath.Join(d.Dir, "evidence"))
	if err != nil || len(v.Problems) > 0 {
		t.Errorf("%+v %v", v, err)
	}
	t.Logf("%s: %+v", cmp.Or(os.Getenv("RPO_TEST_IMAGE"), "new image"), *v.Loss)
	if to := os.Getenv("RPO_TEST_EVIDENCE"); to != "" {
		if err := os.CopyFS(to, os.DirFS(filepath.Join(d.Dir, "evidence"))); err != nil {
			t.Error(err)
		}
	}
}
