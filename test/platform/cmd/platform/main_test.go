package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

type rig struct {
	t   *testing.T
	dir string
}

func (r rig) run(args ...string) (string, error) {
	r.t.Helper()
	var out bytes.Buffer
	err := run(r.t.Context(), append(args, "-dir", r.dir), strings.NewReader(""), &out)
	return out.String(), err
}

func (r rig) ok(args ...string) string {
	r.t.Helper()
	out, err := r.run(args...)
	if err != nil {
		r.t.Fatalf("%q: %v\n%s", args, err, out)
	}
	return out
}

func (r rig) refused(want string, args ...string) {
	r.t.Helper()
	if out, err := r.run(args...); err == nil || !strings.Contains(err.Error(), want) {
		r.t.Fatalf("%q: want an error with %q, got %v\n%s", args, want, err, out)
	}
}

func file(t *testing.T, name string, value any) string {
	t.Helper()
	text, ok := value.([]byte)
	if !ok {
		var err error
		if text, err = json.Marshal(value); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, text, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

const manifest = `{"mediaType": "application/vnd.oci.image.manifest.v1+json", "config": {}, "layers": [{}]}`

// spec has invented prices.
func spec(t *testing.T) string {
	s, err := platform.Example(platform.Sidecar)
	if err != nil {
		t.Fatal(err)
	}
	v := 0.001
	s.Profile, s.Disposable = "magic-test", true
	s.Image = fmt.Sprintf("%s:v1@sha256:%x", platform.Repository, sha256.Sum256([]byte(manifest)))
	s.Allowance = nil
	s.Prices = platform.Prices{Read: time.Now(), Source: "invented", VolumeGBHour: &v, StorageGBHour: &v, ComputeHour: &v, TransferGB: &v, EndpointHour: &v}
	return file(t, "spec.json", s)
}

// completed is a template of this repository with invented values.
func completed(t *testing.T, specFile, name, zone string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "templates", "sidecar", "app.template.jsonc"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(specFile)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := platform.ReadSpec(f)
	if err != nil {
		t.Fatal(err)
	}
	return strings.NewReplacer(
		platform.Repository+":REPLACE_TAG@sha256:REPLACE_DIGEST", s.Image,
		"REPLACE_APP_NAME", name, "REPLACE_REGION", s.Region, "REPLACE_BACKUP_NAME", name,
		"REPLACE_GHCR_REGISTRY_ID", "11", "REPLACE_APP_REGISTRY_ID", "12",
		"REPLACE_S3_ENDPOINT", "https://s3.example.com", "REPLACE_STORAGE_ZONE", zone, `"REPLACE_SIZE_GB"`, "5",
		"REPLACE_APP_IMAGE", "ghcr.io/example/app", "REPLACE_APP_TAG", "v2", "REPLACE_APP_DIGEST", strings.Repeat("ab", 32),
	).Replace(string(text))
}

// TestRecord does a complete run by hand. All IDs are invented by this test.
func TestRecord(t *testing.T) {
	r := rig{t, t.TempDir()}
	s := spec(t)
	spend := func() []string { return []string{"-usd", "1.5", "-basis", "measured", "-at", now(), "-source", "test"} }
	r.refused("spent", "start", "-spec", s)
	r.refused("spent", "start", "-spec", s, "-at", now(), "-source", "test")
	r.ok(append([]string{"start", "-spec", s}, spend()...)...)
	r.refused("open", append([]string{"start", "-spec", s}, spend()...)...)

	m := file(t, "manifest.json", []byte(manifest))
	r.refused("public", "image", "-manifest", m, "-anonymous-status", "200", "-source", "test")
	r.refused("private", "image", "-manifest", m, "-anonymous-status", "500", "-source", "test")
	r.refused("private", "image", "-manifest", m, "-source", "test")
	r.ok("image", "-manifest", m, "-anonymous-status", "401", "-source", "test")

	list := func(kind platform.Kind, app string, found ...platform.Resource) string {
		return file(t, "list.json", platform.Listing{Kind: kind, App: app, At: time.Now(), Complete: true, Source: "test", Resources: found})
	}
	r.ok("list", "-file", list(platform.App, ""))
	r.ok("list", "-file", list(platform.Zone, ""))
	zone := strings.TrimSpace(r.ok("plan", "-kind", "zone", "-role", "backup"))
	r.ok("begin", "-kind", "zone", "-name", zone)
	r.ok("list", "-file", list(platform.Zone, "", platform.Resource{ID: "TEST-z1", Name: zone}))
	name := strings.TrimSpace(r.ok("plan", "-kind", "app", "-role", "db"))
	config := completed(t, s, name, zone)
	r.ok("config", "-name", name, "-file", file(t, "bunny.jsonc", []byte(config)))
	// The check before does not count: the creation needs the file itself.
	r.refused("completed template", "begin", "-kind", "app", "-name", name)
	r.refused("volume", "begin", "-kind", "app", "-name", name, "-file",
		file(t, "bunny.jsonc", []byte(strings.Replace(config, `"size": 5`, `"size": 100`, 1))))
	out := r.ok("begin", "-kind", "app", "-name", name, "-file", file(t, "bunny.jsonc", []byte(config)))
	for _, want := range []string{"apps deploy", "--profile magic-test", "does not run it", "unknown:"} {
		if !strings.Contains(out, want) {
			t.Errorf("begin does not say %q:\n%s", want, out)
		}
	}
	r.refused("plan", "begin", "-kind", "app", "-name", name, "-file", file(t, "bunny.jsonc", []byte(config)))

	app := platform.Resource{ID: "TEST-a1", Name: name}
	r.ok("list", "-file", list(platform.App, "", app))
	r.ok("list", "-file", list(platform.Volume, "TEST-a1", platform.Resource{ID: "TEST-v1", Name: name + "-data"}))
	r.ok("facts", "-file", file(t, "facts.json", platform.Facts{App: "TEST-a1", At: time.Now(), Source: "test", Region: "DE"}))
	output := file(t, "output.txt", []byte("password=hunter2"))
	r.ok("case", "-name", "connect-inside", "-app", "TEST-a1", "-result", "pass", "-at", now(), "-source", "test", "-output", output)
	r.refused("pass or fail", "case", "-name", "connect-inside", "-app", "TEST-a1", "-at", now(), "-source", "test", "-output", output)

	r.ok("pause", "-reason", "look")
	r.refused("paused", "plan", "-kind", "app", "-role", "db")
	r.refused("cost", "resume")
	status := r.ok("status")
	for _, want := range []string{"PAUSED", "TEST-a1", "TEST-v1", "work until", "1.50 USD"} {
		if !strings.Contains(status, want) {
			t.Errorf("the status does not have %q:\n%s", want, status)
		}
	}

	r.refused("not everything is gone", "close")
	if out := r.ok("delete", "-kind", "volume", "-id", "TEST-v1"); !strings.Contains(out, "apps volumes remove TEST-v1 --id TEST-a1") {
		t.Errorf("wrong command:\n%s", out)
	}
	r.ok("list", "-file", list(platform.Volume, "TEST-a1"))
	r.refused("does not own", "delete", "-kind", "app", "-id", "TEST-other")
	r.ok("delete", "-kind", "app", "-id", "TEST-a1")
	r.ok("list", "-file", list(platform.App, ""))
	r.ok("delete", "-kind", "zone", "-id", "TEST-z1")
	r.ok("list", "-file", list(platform.Zone, ""))
	// The proof needs a later list, and the clock of this test is real.
	r.refused("list", "close")

	evidence, err := r.run("evidence")
	if err == nil || !strings.Contains(evidence, `"verdict": "incomplete"`) || strings.Contains(evidence, "hunter2") {
		t.Errorf("wrong evidence, %v:\n%s", err, evidence)
	}
}

func TestDryRun(t *testing.T) {
	r := rig{t, filepath.Join(t.TempDir(), "new")}
	args := []string{"dry-run", "-spec", spec(t), "-usd", "0", "-basis", "measured", "-at", now(), "-source", "test"}
	out := r.ok(args...)
	for _, op := range platform.Ops {
		if !strings.Contains(out, "bunny "+string(op)) {
			t.Errorf("no step %q", op)
		}
	}
	for _, want := range []string{"at most", "--profile magic-test", "unknown:"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if _, err := os.Stat(r.dir); err == nil {
		t.Error("the dry run writes files")
	}
	args[4] = "499.9"
	r.refused("together", args...)
}

// practical is a specification with an allowance, and without prices.
func practical(t *testing.T) string {
	s, err := platform.Example(platform.Sidecar)
	if err != nil {
		t.Fatal(err)
	}
	s.Profile, s.Disposable = "default", true
	s.Image = fmt.Sprintf("%s:v1@sha256:%x", platform.Repository, sha256.Sum256([]byte(manifest)))
	s.Allowance.USD, s.Allowance.Source = 6, "twice a similar app"
	return file(t, "spec.json", s)
}

// TestPractical shows the origin of each amount, and what the next run inherits.
func TestPractical(t *testing.T) {
	r := rig{t, t.TempDir()}
	s := practical(t)
	spend := func(usd string) []string {
		return []string{"-spec", s, "-usd", usd, "-basis", "allocated", "-at", now(), "-source", "no earlier run"}
	}
	r.refused("basis", "dry-run", "-spec", s, "-usd", "0", "-at", now(), "-source", "test")
	out := r.ok(append([]string{"dry-run"}, spend("0")...)...)
	for _, want := range []string{"at most 6.00 USD", "allowance", "2.00 USD for the cleanup", "--profile default"} {
		if !strings.Contains(out, want) {
			t.Errorf("the dry run does not say %q:\n%s", want, out)
		}
	}
	out = r.ok(append([]string{"start"}, spend("0")...)...)
	for _, want := range []string{"allowance", "allocated and not measured", "no earlier run", "at most 6.00 of 500 USD"} {
		if !strings.Contains(out, want) {
			t.Errorf("the status does not say %q:\n%s", want, out)
		}
	}
	r.refused("6.00 USD", append([]string{"dry-run"}, spend("0")...)...)
	name := strings.TrimSpace(r.ok("plan", "-kind", "app", "-role", "db"))
	r.refused("form", "config", "-name", name, "-file", file(t, "bunny.jsonc", []byte(`{"password": "hunter2"}`)))
	r.ok("close")
	r.refused("6.00 USD", append([]string{"start"}, spend("5.99")...)...)
	r.ok(append([]string{"start"}, spend("6")...)...)
}

// TestRunIsOff shows that no command starts a real run.
func TestRunIsOff(t *testing.T) {
	r := rig{t, t.TempDir()}
	r.refused("only plans", "run")
	if _, err := r.run("run"); !strings.Contains(err.Error(), platform.Gaps[0].Missing) {
		t.Errorf("the refusal does not name the missing work: %v", err)
	}
}

func TestSimulate(t *testing.T) {
	for _, template := range []string{"sidecar", "standalone", "scale"} {
		r := rig{t, t.TempDir()}
		out := r.ok("simulate", "-template", template)
		if !strings.HasPrefix(out, "SIMULATED") || !strings.Contains(out, `"verdict": "simulated"`) {
			t.Errorf("%s: the output is not clearly a simulation:\n%s", template, out)
		}
		if template == "scale" && !strings.Contains(out, "scale load -dir") {
			t.Errorf("no steps for the scale test:\n%s", out)
		}
		r = rig{t, t.TempDir()}
		if out := r.ok("simulate", "-measured", "-template", template); !strings.Contains(out, `"allocated_basis": "prices"`) {
			t.Errorf("%s: no simulation with prices:\n%s", template, out)
		}
		r.refused("simulation", "start", "-spec", spec(t), "-usd", "1", "-basis", "measured", "-at", now(), "-source", "test")
	}
}

func TestWrongUse(t *testing.T) {
	r := rig{t, t.TempDir()}
	for _, args := range [][]string{{"x"}, {"status", "rm"}, {"plan", "-command", "x"}, {"start"}, {"list"}} {
		if out, err := r.run(args...); err == nil {
			t.Errorf("%q: no error\n%s", args, out)
		}
	}
	if err := run(t.Context(), []string{"status"}, nil, &bytes.Buffer{}); err == nil {
		t.Error("no folder, and no error")
	}
}

// TestNoWayOut keeps the planning command offline. The separate TLS canary
// can use a PostgreSQL client; the planning command must not import it.
func TestNoWayOut(t *testing.T) {
	const module = "github.com/BunnyWay/magic-postgres/test/platform"
	root := filepath.Join("..", "..")
	files, starts := 0, 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		files++
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		reader := path == filepath.Join(root, "bunny", "bunny.go")
		transport := path == filepath.Join(root, "tls", "client.go")
		tlsFiles := map[string]bool{"client.go": true, "driver.go": true, "endpoint.go": true, "spec.go": true, "store.go": true, "witness.go": true}
		tlsAddress := filepath.Dir(path) == filepath.Join(root, "tls") && tlsFiles[filepath.Base(path)]
		for _, i := range f.Imports {
			name := strings.Trim(i.Path.Value, `"`)
			if name == "os/exec" && reader {
				starts++
				continue
			}
			if name == "net/netip" && tlsAddress {
				continue
			}
			if transport && (name == "net" || name == "github.com/jackc/pgx/v5" || name == "github.com/jackc/pgx/v5/pgconn" || name == "github.com/jackc/pgx/v5/pgproto3") {
				continue
			}
			if (name == module+"/tls" || strings.HasPrefix(name, module+"/tls/")) && path != filepath.Join(root, "tls", "cmd", "tls", "main.go") {
				t.Errorf("%s imports the live TLS canary", path)
			}
			if name == "os/exec" || name == "net" || strings.HasPrefix(name, "net/") || name == "plugin" || name == "unsafe" || strings.Contains(name, "pgx") {
				t.Errorf("%s imports %s", path, name)
			}
			if name == module+"/bunny" {
				t.Errorf("%s uses the real CLI", path)
			}
			if reader && strings.HasPrefix(name, module+"/fake") {
				t.Errorf("%s uses the stand-in", path)
			}
		}
		return nil
	})
	if err != nil || files < 9 || starts != 1 {
		t.Errorf("%d files, %d of them start a program, %v", files, starts, err)
	}
}
