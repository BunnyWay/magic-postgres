package host_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// startFull has the 80 GB specification, with a signature of the test.
func startFull(t *testing.T) (*fake.Platform, *host.Driver) {
	t.Helper()
	p, d := start(t)
	d.Config = host.ScaleConfig(fake.Config.Profile, fake.Config.Registry, fake.Full())
	return p, d
}

// changedRecover makes a repository with a different recover.sh.
func changedRecover(t *testing.T, d *host.Driver, old, other string) {
	t.Helper()
	repo, err := filepath.Abs(d.Repo)
	copied := t.TempDir()
	err = errors.Join(err, os.MkdirAll(filepath.Join(copied, "test/manualrestore"), 0o700), os.Symlink(filepath.Join(repo, "templates"), filepath.Join(copied, "templates")))
	for _, name := range []string{"seed.sql", "after-backup.sql", "recover.sh"} {
		text, bad := os.ReadFile(filepath.Join(repo, "test/manualrestore", name))
		if name == "recover.sh" && strings.Count(string(text), old) != 1 {
			t.Fatalf("recover.sh does not have %q one time", old)
		}
		text = []byte(strings.Replace(string(text), old, other, 1))
		err = errors.Join(err, bad, os.WriteFile(filepath.Join(copied, "test/manualrestore", name), text, 0o600))
	}
	if err != nil {
		t.Fatal(err)
	}
	d.Repo = copied
}

// TestFullRefused changes one number of a rule, or the specification. No command starts.
func TestFullRefused(t *testing.T) {
	t.Parallel()
	for old, other := range map[string]string{
		"size * 2 + 268435456": "size * 1 + 268435456",
		"bound_floor=6":        "bound_floor=5",
		"bound_needs=90":       "bound_needs=80",
		"bound_own=1073741824": "bound_own=1",
	} {
		p, d := startFull(t)
		changedRecover(t, d, old, other)
		_, err := d.Run(t.Context())
		if err == nil || !strings.Contains(err.Error(), "does not have the known rules") || len(p.Calls()) > 0 {
			t.Errorf("%s: %v %q", old, err, p.Calls())
		}
		if _, err := os.Stat(d.Dir); !os.IsNotExist(err) {
			t.Error("a refused run makes its folder")
		}
	}
	for name, change := range map[string]func(*scale.Spec){
		"at most":  func(s *scale.Spec) { s.Full = nil },
		"300 USD":  func(s *scale.Spec) { s.Budget.Limit = 301 },
		"only DE":  func(s *scale.Spec) { s.Region = "NY" },
		"platform": func(s *scale.Spec) { s.SourceVolume, s.RestoreVolume = 120e9, 120e9 },
	} {
		p, d := startFull(t)
		change(d.Config.Scale)
		if _, err := d.Run(t.Context()); err == nil || !strings.Contains(err.Error(), name) || len(p.Calls()) > 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestFull does the complete run with the numbers of 80 GB, and the real rules of recover.sh.
func TestFull(t *testing.T) {
	t.Parallel()
	p, d := startFull(t)
	s, err := d.Run(t.Context())
	good(t, d, s, err)
	clean(t, p, d.Dir)
	m, err := scale.ReadManifest(filepath.Join(d.Dir, "evidence/manifest.json"))
	if err != nil || m.Layout.Chunks != 2388 || len(m.Digests) != 3*2388 || len(s.Scale.Open) != 1 {
		t.Errorf("%d chunks, %q, %v", m.Layout.Chunks, s.Scale.Open, err)
	}
	for _, r := range []*host.Room{s.Scale.SourceRoom, s.Scale.CopyRoom} {
		if r == nil || !r.Enough || r.Free < 92e9 || r.Needs < 80e9 {
			t.Errorf("%+v", r)
		}
	}
	if count(p, " part check-source 9") != 1 || count(p, "output check-source") != 0 || count(p, "DRILL_FLOOR=6000000000 ") != 9 {
		t.Errorf("parts %d, starts with a floor %d", count(p, " part check-source "), count(p, "DRILL_FLOOR=6000000000 "))
	}
	if count(p, "DRILL_FLOOR=6000000000 DRILL_BOUNDED=90156495456 bash /tmp/drill/job.sh start latest ") != 1 || count(p, "DRILL_BOUNDED=") != 1 {
		t.Errorf("%d starts have the bounded copy", count(p, "DRILL_BOUNDED="))
	}
}

// TestFullUsualCopy has a good restore that did not use the bounded copy.
func TestFullUsualCopy(t *testing.T) {
	t.Parallel()
	p, d := startFull(t)
	p.Set(func(p *fake.Platform) { p.Faults.Recover = map[string]string{"latest": "result=pass\nmode=latest\n"} })
	s, err := d.Run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "copy_rule") || s.Result != "fail" || s.Cleanup != "complete" {
		t.Errorf("%+v %v", s, err)
	}
	clean(t, p, d.Dir)
}

// TestFullStops breaks the space at each moment. never is a command after it.
func TestFullStops(t *testing.T) {
	t.Parallel()
	for fault, c := range map[string]struct{ reason, never string }{
		"small room":       {"89.0 GB of free space, and the run can need 90.2 GB", "start watch"},
		"tight room":       {"91.0 GB of free space, and recover.sh wants 91.8 GB", "start watch"},
		"small copy":       {"89.0 GB of free space, and the run can need 90.2 GB", "start latest"},
		"other disk":       {"the container sees a volume with 500.0 GB", "start watch"},
		"low load":         {"too little free space, so the job load ended", "backup now"},
		"low latest":       {"too little free space, so the job latest ended", "start check-copy"},
		"low check-copy":   {"too little free space, so the job check-copy ended", ""},
		"low watch":        {"nobody watched the volume", "SIM3"},
		"full backup":      {"the volume has only 6.0 GB of free space", "start after-backup"},
		"low peak":         {"had only 5.0 GB of free space", ""},
		"low check-source": {"too little free space, so the job check-source ended", " -v n="},
	} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			p, d := startFull(t)
			p.Set(func(p *fake.Platform) { p.Faults.Scale = fault })
			s, err := d.Run(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.reason) || s.Result != "fail" || s.Cleanup != "complete" || s.Scale.Integrity != "not-proven" || s.Scale.RPO != "not-measured" {
				t.Errorf("%+v\n%v", s.Scale, err)
			}
			if c.never != "" && count(p, c.never) > 0 {
				t.Errorf("%q started", c.never)
			}
			clean(t, p, d.Dir)
		})
	}
}

func TestFullPause(t *testing.T) {
	t.Parallel()
	p, d := startFull(t)
	p.Set(func(p *fake.Platform) { p.Faults.Scale = "long pause" })
	s, err := d.Run(t.Context())
	if err != nil || len(s.Scale.Open) != 3 || !strings.Contains(strings.Join(s.Scale.Open, "\n"), "nobody looked for 141 seconds") {
		t.Errorf("%v %+v", err, s.Scale)
	}
}

// TestFullParts damages one part of a long output. The sum shows it, and a new read
// repairs it.
func TestFullParts(t *testing.T) {
	t.Parallel()
	for fault, set := range map[string]func(*fake.Faults, map[string]int){
		"a line is missing": func(f *fake.Faults, m map[string]int) { f.Thin = m },
		"the part is cut":   func(f *fake.Faults, m map[string]int) { f.Cut = m },
	} {
		p, d := startFull(t)
		p.Set(func(p *fake.Platform) { set(&p.Faults, map[string]int{"part tail 4": 1}) })
		s, err := d.Run(t.Context())
		if err != nil || s.Result != "pass" || count(p, "part tail 0") != 2 {
			t.Errorf("%s: %v, %d reads", fault, err, count(p, "part tail 0"))
		}
	}
}

// TestProbe reads the free space with the real recover.sh, and loads nothing.
func TestProbe(t *testing.T) {
	t.Parallel()
	p, d := startFull(t)
	d.Probe = true
	s, err := d.Run(t.Context())
	if err != nil || s.Result != "room-proven" || len(s.Passed) > 0 || s.Cleanup != "complete" || s.Scale.Integrity != "not-proven" || s.Scale.CopyRoom != nil {
		t.Fatalf("%+v %v", s, err)
	}
	if r := s.Scale.SourceRoom; r == nil || r.Free != 92739002308 || r.Recover != 91756328424 || !r.Enough {
		t.Errorf("%+v", r)
	}
	for _, never := range []string{"seed.sql", "backup now", "job.sh start", "SIM3"} {
		if count(p, never) > 0 {
			t.Errorf("%q started", never)
		}
	}
	clean(t, p, d.Dir)

	p, d = startFull(t)
	d.Probe = true
	p.Set(func(p *fake.Platform) { p.Faults.Scale = "small room" })
	if s, err := d.Run(t.Context()); err == nil || s.Result != "fail" || s.Cleanup != "complete" || s.Scale.SourceRoom == nil {
		t.Errorf("%+v %v", s, err)
	}
	clean(t, p, d.Dir)

	p, d = startLarge(t)
	d.Probe = true
	if _, err := d.Run(t.Context()); err == nil || len(p.Calls()) > 0 {
		t.Errorf("a preflight without full_volume: %v", err)
	}
}

// TestFullInterrupted ends the run in the new steps. The time limit works the same way.
func TestFullInterrupted(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"job.sh room watch", "status load", "part check-source 3", "part check-copy 3"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			p, d := startFull(t)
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
			// A new process also accepts the ledger of a full run.
			if err := d.Cleanup(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
}
