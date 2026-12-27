package main

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake"
	"github.com/BunnyWay/magic-postgres/test/platform"
)

func TestMain(m *testing.M) {
	if code, ok := fake.Main(); ok {
		syscall.Exit(code)
	}
	limits.Poll, limits.Late, limits.Ready, limits.Gone = time.Millisecond, 200*time.Millisecond, 20*time.Second, 20*time.Second
	os.Exit(m.Run())
}

// skipSlow is host.SkipSlow, which only the tests of that package can use.
func skipSlow(t *testing.T) {
	t.Helper()
	if testing.Short() && os.Getenv("DRILL_TESTS") != "1" {
		t.Skip("slow: set DRILL_TESTS=1")
	}
}

func TestCommands(t *testing.T) {
	region, unlisted := string(platform.Regions[0].Apps), fmt.Sprintf("must be one of %v", platform.RegionNames())
	image := "bunnyway/magic-postgres:19.0-v2.rc1@sha256:" + strings.Repeat("ab", 32)
	for _, c := range []struct {
		args, want string
		code       int
	}{
		{"plan -profile default -registry 42 -region " + region + " -image " + image, "Dry run. Nothing starts", 0},
		{"plan -profile default -registry 42 -image " + image, unlisted, 1},
		{"plan -profile default -registry 42 -region XX -image " + image, unlisted, 1},
		{"plan -registry 42 -image " + image, "a value is missing", 1},
		{"plan -profile default -registry 42 -image postgres:19", "with a tag and a digest", 1},
		{"plan -profile default -registry 42 -gb 50 -image " + image, "at most", 1},
		{"run", "a tag and a digest", 1},
		{"rehearse -repo ../../../../.. -dir relative", "absolute path", 1},
		{"cleanup -dir /nowhere", "not usable", 1},
		{"cleanup -dir /nowhere extra", "", 2},
		{"continue -repo ../../../../.. -dir /nowhere", "not usable", 1},
		{"continue -dir /nowhere -spec other", "", 2},
		{"other", "Dry run", 2},
	} {
		if code, out := do(strings.Fields(c.args)...); code != c.code || !strings.Contains(out, c.want) {
			t.Errorf("%s: %d\n%s", c.args, code, out)
		}
	}
}

func do(args ...string) (int, string) {
	var out strings.Builder
	code := run(args, &out, &out)
	return code, out.String()
}

// account starts the stand-in with the recorded names, as if it is the real CLI. The
// folder is not below the usual one for tests: that one can have a .env above it.
func account(t *testing.T) (p *fake.Platform, dir string, program []string) {
	t.Helper()
	p, err := fake.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	p.Set(func(p *fake.Platform) { p.Shape, p.Class = host.Recorded, host.RealClass })
	up, err := os.MkdirTemp("/tmp", "drill-cmd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(up) })
	dir = filepath.Join(up, "run")
	return p, dir, []string{"-dir", dir, "-cli", filepath.Join(p.Dir, "bunny"), "-home", p.Dir}
}

var foreign = []string{"production-app", "production-zone"}

// TestRun uses the complete way of a real run, but only with the stand-in.
func TestRun(t *testing.T) {
	skipSlow(t)
	p, dir, program := account(t)
	args := append([]string{"run", "-profile", fake.Config.Profile, "-registry", fake.Config.Registry, "-region", string(fake.Config.Region), "-image", fake.Config.Image, "-repo", "../../../../.."}, program...)
	host.Blockers = []string{"a test"}
	code, out := do(args...)
	host.Blockers = nil
	if code != 1 || !strings.Contains(out, "Blocks a real run:\n- a test") || len(p.Calls()) > 0 {
		t.Fatalf("a run with a blocker: %d %q\n%s", code, p.Calls(), out)
	}

	link := filepath.Join(filepath.Dir(dir), ".bunny")
	if err := os.Mkdir(link, 0o700); err != nil {
		t.Fatal(err)
	}
	if code, out := do(args...); code != 1 || !strings.Contains(out, "has .bunny") || len(p.Calls()) > 0 {
		t.Fatalf("a run below a linked folder: %d %q\n%s", code, p.Calls(), out)
	}
	os.Remove(link)

	code, out = do(args...)
	if code != 0 || !strings.Contains(out, "result=pass class=manual-remote-storage automatic_failover=not-tested modes=[pitr latest] cleanup=complete") {
		t.Fatalf("%d\n%s", code, out)
	}
	if left := p.Left(); !slices.Equal(left, foreign) {
		t.Errorf("left: %q", left)
	}
	for _, s := range []string{fake.WriteKey, fake.ReadKey, fake.Hunter} {
		if strings.Contains(out, s) || strings.Contains(strings.Join(p.Calls(), "\n"), s) {
			t.Error("a secret is in the output or in a command")
		}
	}
	text, _ := os.ReadFile(filepath.Join(dir, "evidence/summary.json"))
	if !strings.Contains(string(text), `"source_stop_proves": "only a condition of this drill`) {
		t.Errorf("%s", text)
	}
	if code, out := do(append([]string{"cleanup"}, program...)...); code != 0 {
		t.Errorf("a second cleanup: %d\n%s", code, out)
	}
}

// TestCleanup removes a zone after a creation without an answer, and never a
// different resource.
func TestCleanup(t *testing.T) {
	name := "mpg-drill-0123abcd-s3"
	for _, c := range []struct {
		title, state, id, want string
		create                 bool
		code                   int
		left                   []string
	}{
		{"the creation had an effect", "creating", "", "cleanup=complete", true, 0, foreign},
		{"the creation had no effect", "creating", "", "cleanup=complete", false, 0, foreign},
		{"known ID", "owned", "5001", "cleanup=complete", true, 0, foreign},
		{"the ID of a different zone", "owned", "11", "NOT REMOVED: zone " + name, false, 1, foreign},
		{"a different ID", "owned", "4999", "NOT REMOVED: zone " + name, true, 1, append(slices.Clone(foreign), name)},
	} {
		t.Run(c.title, func(t *testing.T) {
			p, dir, program := account(t)
			for _, d := range []string{"", "empty", "private"} {
				if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if c.create {
				if r, err := p.CLI().Run(t.Context(), dir, strings.Fields("storage zones create "+name+" --region XX --tier ssd --s3 --no-link --force --profile SIMULATED --output json")); err != nil || r.Code != 0 {
					t.Fatal(r.Code, err)
				}
			}
			config, _ := json.Marshal(fake.Config)
			ledger := fmt.Sprintf(`{"run":"0123abcd","simulated":false,"config":%s,
				"zone":{"kind":"zone","name":%q,"state":%q,"id":%q,"began":"2026-12-24T10:00:00Z"},
				"source":{"kind":"app","name":"mpg-drill-0123abcd-src","dir":"source","state":"planned"},
				"destination":{"kind":"app","name":"mpg-drill-0123abcd-dst","dir":"destination","state":"planned"}}`, config, name, c.state, c.id)
			if err := os.WriteFile(filepath.Join(dir, "ledger.json"), []byte(ledger), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out := do(append([]string{"cleanup"}, program...)...)
			if code != c.code || !strings.Contains(out, c.want) {
				t.Errorf("%d\n%s", code, out)
			}
			if left := p.Left(); !slices.Equal(left, c.left) {
				t.Errorf("left: %q", left)
			}
			if _, err := os.Stat(filepath.Join(dir, "private")); !os.IsNotExist(err) {
				t.Error("the private folder still exists")
			}
		})
	}
}

// TestScale gives a specification to each command, and keeps the example refused
// until somebody fills it in.
func TestScale(t *testing.T) {
	skipSlow(t)
	p, dir, program := account(t)
	text, _ := json.Marshal(fake.Large())
	spec := filepath.Join(filepath.Dir(dir), "spec.json")
	if err := os.WriteFile(spec, text, 0o600); err != nil {
		t.Fatal(err)
	}
	who := []string{"-profile", fake.Config.Profile, "-registry", fake.Config.Registry}
	if code, out := do(append([]string{"plan", "-spec", spec}, who...)...); code != 0 || !strings.Contains(out, "restore: by the image, with RESTORE_APPROVAL") || !strings.Contains(out, "at most 1.00 USD (allowance)") {
		t.Errorf("%d\n%s", code, out)
	}
	if code, out := do(append([]string{"plan", "-spec", spec, "-gb", "3"}, who...)...); code != 1 || !strings.Contains(out, "do not use -image, -region, and -gb") {
		t.Errorf("%d\n%s", code, out)
	}
	if code, out := do(append([]string{"plan", "-spec", "../../scale.example.json"}, who...)...); code != 1 || !strings.Contains(out, "region:") || !strings.Contains(out, "image:") || !strings.Contains(out, "allowance") {
		t.Errorf("the example: %d\n%s", code, out)
	}
	if code, out := do("rehearse", "-dir", dir+"-rehearsal", "-repo", "../../../../..", "-spec", spec); code != 0 || !strings.Contains(out, "SIMULATED result=pass modes=[restore-approval] cleanup=complete") {
		t.Errorf("%d\n%s", code, out)
	}
	// This process gets the signal during the load, like at the end of the computer.
	during := func(p *fake.Platform, s syscall.Signal) {
		var once sync.Once
		p.Set(func(p *fake.Platform) {
			p.Hook = func(call string) {
				if strings.Contains(call, "job.sh status load-parts") {
					once.Do(func() { syscall.Kill(os.Getpid(), s) })
				}
			}
		})
	}
	during(p, syscall.SIGTERM)
	args := append(append([]string{"run", "-spec", spec, "-repo", "../../../../.."}, who...), program...)
	if code, out := do(args...); code != kept || !strings.Contains(out, "its resources stay") || len(p.Left()) != 4 {
		t.Fatalf("SIGTERM: %d %q\n%s", code, p.Left(), out)
	}
	code, out := do(append([]string{"continue", "-repo", "../../../../.."}, program...)...)
	if code != 0 || !strings.Contains(out, "modes=[restore-approval] cleanup=complete\ndata=75.0 MB integrity=good rpo=not-measured continued=1\n") {
		t.Fatalf("%d\n%s", code, out)
	}
	if left := p.Left(); !slices.Equal(left, foreign) {
		t.Errorf("left: %q", left)
	}

	p, _, program = account(t)
	during(p, syscall.SIGINT)
	args = append(append([]string{"run", "-spec", spec, "-repo", "../../../../.."}, who...), program...)
	if code, out := do(args...); code != 1 || !slices.Equal(p.Left(), foreign) {
		t.Errorf("Ctrl-C: %d %q\n%s", code, p.Left(), out)
	}
}

// TestFull shows the plan of the run with 80 GB. It starts nothing.
func TestFull(t *testing.T) {
	s := fake.Full()
	s.Budget.Limit, s.Budget.Allowance.USD = 270, 270
	text, _ := json.Marshal(s)
	spec := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(spec, text, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out := do("plan", "-spec", spec, "-profile", fake.Config.Profile, "-registry", fake.Config.Registry)
	for _, want := range []string{"80.0 GB in 2388 chunks", "2 with 100 GB", "so 23 hours together", "at most 270.00 USD", "Below 6.0 GB, the run stops", `"BACKUPS": "off"`} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("%d: the plan does not have %q:\n%s", code, want, out)
		}
	}
}
