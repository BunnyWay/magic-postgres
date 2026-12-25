package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/reference"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// TestMain makes the test binary the real command, so that a test can start
// several processes.
func TestMain(m *testing.M) {
	if os.Getenv("SCALE_TEST_COMMAND") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

// TestRefusals shows that the commands refuse before they connect.
func TestRefusals(t *testing.T) {
	dir := t.TempDir()
	spec := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(spec, []byte(`{"size": "80GB"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	typo := filepath.Join(t.TempDir(), "typo.json")
	if err := os.WriteFile(typo, []byte(`{"sise": "80GB"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		args []string
		dsn  string
		want string
	}{
		"no command":       {nil, "x", "usage"},
		"unknown command":  {[]string{"laod"}, "x", "usage"},
		"no folder":        {[]string{"load"}, "x", "-dir"},
		"no preflight":     {[]string{"load", "-dir", dir}, "x", "preflight"},
		"large by mistake": {[]string{"preflight", "-dir", dir, "-spec", spec}, "", "allow_large"},
		"unknown setting":  {[]string{"preflight", "-dir", dir, "-spec", typo}, "", "sise"},
		"extra argument":   {[]string{"preflight", "-dir", dir, "80GB"}, "", "80GB"},
	} {
		var out bytes.Buffer
		err := run(t.Context(), c.args, c.dsn, nil, &out)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
	if files, _ := os.ReadDir(dir); len(files) != 0 {
		t.Errorf("a refused preflight leaves %v", files)
	}
	if err := run(t.Context(), []string{"preflight", "-dir", dir}, "", nil, new(bytes.Buffer)); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"load", "-dir", dir}, "", nil, new(bytes.Buffer)); err == nil || !strings.Contains(err.Error(), "SCALE_DSN") {
		t.Errorf("a load without a connection text: %v", err)
	}
}

// TestSmoke is a small, complete run: load, backup, writes, volume loss,
// restore, and verification. It uses the commands like the operator of a large
// run, and the same limit for the loss. So it writes for more than 1 minute
// after the backup.
func TestSmoke(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := reference.NewS3(t)
	d := reference.Start(t, s)
	dir := filepath.Join(t.TempDir(), "run")
	var out bytes.Buffer
	try := func(dsn, stdin string, args ...string) error {
		t.Helper()
		args = append(args[:1:1], append([]string{"-dir", dir}, args[1:]...)...)
		return run(t.Context(), args, dsn, strings.NewReader(stdin), &out)
	}
	do := func(dsn, stdin string, args ...string) {
		t.Helper()
		if err := try(dsn, stdin, args...); err != nil {
			t.Fatalf("%s: %v\n%s", args[0], err, &out)
		}
	}
	read := func() (r scale.Report) {
		t.Helper()
		text, err := os.ReadFile(filepath.Join(dir, "report.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(text, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}

	source := d.DSN()
	do("", "", "preflight")
	// With files of 1 MB, Postgres sets this to only 64 MB. A larger value halves
	// the change files, and so the time of this test.
	admin, err := pgx.Connect(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	for _, sql := range []string{"alter system set max_wal_size = '1GB'", "select pg_reload_conf()"} {
		if _, err := admin.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	do(source, "", "load")
	first := read()
	if p := first.Phases[0]; p.Bytes < 120e6 || p.Bytes > 150e6 || first.Spec.CheckSize(p.Bytes+8e6) != nil {
		t.Errorf("the load measured %v", p.Bytes)
	}
	// A load that continues without new work has no speed of the earlier work.
	do(source, "", "load")
	if p := read().Phases[1]; p.Bytes > 1e6 || p.Incomplete {
		t.Errorf("a load without new work wrote %+v", p)
	}
	do(source, "", "archived", "-limit", "1m")
	var waiting int
	if err := admin.QueryRow(t.Context(), "select count(*) from pg_ls_archive_statusdir() where name like '%.ready'").Scan(&waiting); err != nil || waiting != 0 {
		t.Errorf("%d change files wait for S3 (%v)", waiting, err)
	}

	// Writes run during the backup and after it.
	writing := make(chan error, 1)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() {
		writing <- run(ctx, []string{"write", "-dir", dir, "-for", "10m", "-rate", "50"}, source, nil, new(bytes.Buffer))
	}()
	start := time.Now()
	d.Backup("full")
	do("", "", "phase", "-name", "backup", "-start", start.Format(time.RFC3339Nano), "-source", "runner clock")
	backup := time.Now()
	do(source, "", "verify", "-as", "source")
	// The clock can differ by 2 seconds, so 1 minute is not enough.
	time.Sleep(time.Until(backup.Add(65 * time.Second)))
	d.Kill()
	do("", "", "lost")
	time.Sleep(100 * time.Millisecond)
	stop()
	if err := <-writing; err != nil {
		t.Fatal(err)
	}
	if err := try(source, "", "report"); err == nil {
		t.Error("a report without a restore is complete")
	}

	restored := reference.Takeover(t, s)
	do(restored.DSN(), "", "ready", "-limit", "1m")
	do("", restored.Logs(), "log")
	do(restored.DSN(), "", "verify", "-as", "restored")
	do(restored.DSN(), "", "write", "-for", "1s")
	do(restored.DSN(), "", "verify", "-as", "restored")
	do("", "", "report")
	if !strings.Contains(out.String(), "archive  ") {
		t.Error("the report has no phase for the change files")
	}
	t.Logf("output:\n%s", &out)

	r := read()
	if l := r.Loss; r.Restored.Server.Timeline <= r.Source.Server.Timeline || l.Confirmed < 2000 || l.AfterBackup < 1000 ||
		l.Active < time.Minute || l.Window > time.Minute || l.Uncertain < 1 {
		t.Errorf("timeline %d, loss %+v", r.Restored.Server.Timeline, l)
	}

	// No file and no output contains the password.
	u, _ := url.Parse(source)
	password, _ := u.User.Password()
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, path := range files {
		text, err := os.ReadFile(path)
		if err != nil || bytes.Contains(text, []byte(password)) {
			t.Errorf("%s contains the password (%v)", path, err)
		}
	}
	if len(files) != 5 || strings.Contains(out.String(), password) {
		t.Errorf("files %q, or the password is in the output", files)
	}

	// A verification that cannot connect removes the good result.
	if err := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		return run(ctx, []string{"verify", "-dir", dir, "-as", "restored"}, "postgres://a:b@127.0.0.1:1/c", nil, new(bytes.Buffer))
	}(); err == nil {
		t.Error("a verification without a database succeeds")
	}
	if err := try("", "", "report"); err == nil || !strings.Contains(err.Error(), "restored copy is not verified") {
		t.Errorf("the report hides a failed verification: %v", err)
	}

	// One wrong byte in the copy fails the run.
	c, err := pgx.Connect(t.Context(), restored.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(t.Context())
	if _, err := c.Exec(t.Context(), "update magic_scale.files set body = set_byte(body, 0, get_byte(body, 0) # 1) where id = 301"); err != nil {
		t.Fatal(err)
	}
	if err := try(restored.DSN(), "", "verify", "-as", "restored"); err == nil || !strings.Contains(err.Error(), "chunk 1 of files") {
		t.Errorf("a wrong byte passes: %v", err)
	}
	if err := try("", "", "report"); err == nil || !strings.Contains(err.Error(), "chunk 1 of files") {
		t.Errorf("the report hides the wrong byte: %v", err)
	}
}

// platform is a small run on the platform. No test creates its resources.
const platform = `{"size": "128MiB", "disposable": true, "region": "DE", "runtime": "magic-containers",
	"image": "registry.example/magic-postgres@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	"source_volume": "1GB", "restore_volume": "1GB", "volume_speed": "10MB", "max_hours": 2,
	"budget": {"currency": "USD", "limit": 5, "spent": 0,
		"volume_gb_hour": 0.0002, "storage_gb_hour": 0.0001, "compute_hour": 0.1, "transfer_gb": 0.01}}`

// specFile returns a file with a specification.
func specFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// started returns the folder of a new run on the platform, and its report.
func started(t *testing.T) (string, *scale.Report) {
	t.Helper()
	dir := t.TempDir()
	if err := run(t.Context(), []string{"preflight", "-dir", dir, "-spec", specFile(t, platform)}, "", nil, new(bytes.Buffer)); err != nil {
		t.Fatal(err)
	}
	r, err := scale.OpenReport(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, r
}

// TestLocalOnly shows that a run without a budget says so, stays on this
// computer, and plans nothing.
func TestLocalOnly(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	do := func(dsn string, args ...string) error {
		out.Reset()
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		return run(ctx, append(args, "-dir", dir), dsn, strings.NewReader(""), &out)
	}
	const label = "local only, cost not checked"
	if err := do("", "preflight"); err != nil || !strings.Contains(out.String(), label) || strings.Contains(out.String(), "USD") {
		t.Errorf("preflight: %v\n%s", err, &out)
	}
	if err := do("", "report"); err == nil || !strings.Contains(out.String(), label) {
		t.Errorf("report: %v\n%s", err, &out)
	}
	text, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fields struct{ Estimate map[string]any }
	if err := json.Unmarshal(text, &fields); err != nil {
		t.Fatal(err)
	}
	if cost, ok := fields.Estimate["cost"]; !ok || cost != nil || fields.Estimate["checked"] != false {
		t.Errorf("the report has the estimate %v", fields.Estimate)
	}
	r, err := scale.OpenReport(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := do("", "plan", "-kind", "app", "-name", r.Run+"-db"); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Errorf("plan: %v", err)
	}
	for _, dsn := range []string{
		"postgres://a:secret@db.example/c", "postgres://a:secret@192.0.2.1/c", "postgres://a:secret@127.0.0.1,192.0.2.1/c",
		"host=db.example user=a password=secret",
	} {
		for _, command := range [][]string{{"load"}, {"write"}, {"ready"}, {"archived"}, {"verify", "-as", "source"}} {
			if err := do(dsn, command...); err == nil || !strings.Contains(err.Error(), "local only") || strings.Contains(err.Error(), "secret") {
				t.Errorf("%s with %s: %v", command[0], dsn, err)
			}
		}
	}
	for _, dsn := range []string{"postgres://a:b@127.0.0.1:1/c", "postgres://a:b@localhost:1/c", "postgres://a:b@[::1]:1/c", "host=/nowhere user=a"} {
		if err := do(dsn, "archived"); err == nil || strings.Contains(err.Error(), "local only") {
			t.Errorf("archived with %s: %v", dsn, err)
		}
	}

	dir = t.TempDir()
	if err := do("", "preflight", "-spec", specFile(t, platform)); err != nil || strings.Contains(out.String(), label) || !strings.Contains(out.String(), "USD") {
		t.Errorf("preflight of a platform run: %v\n%s", err, &out)
	}
	if err := do("postgres://a:b@192.0.2.1:1/c", "archived"); err == nil || strings.Contains(err.Error(), "local only") {
		t.Errorf("a platform run with a database on the platform: %v", err)
	}
}

// TestCostLabels shows that the output never presents an estimate as a measured
// cost, and that the report file keeps the origin.
func TestCostLabels(t *testing.T) {
	const prices = `"volume_gb_hour": 0.0002, "storage_gb_hour": 0.0001, "compute_hour": 0.1, "transfer_gb": 0.01`
	for name, c := range map[string]struct {
		budget, basis string
		want          []string
	}{
		"prices": {`"spent": 0, ` + prices, "prices",
			[]string{"USD, calculated from the prices", "earlier runs: 0.00 USD, origin not stated"}},
		"measured": {`"spent": 12.5, "spent_basis": "measured", "spent_source": "billing page", ` + prices, "prices",
			[]string{"calculated from the prices", "earlier runs: 12.50 USD, measured (billing page)"}},
		"allowance": {`"spent": 12.5, "spent_basis": "allocated", "spent_source": "runs 1 and 2", "allowance": {"usd": 4, "source": "similar app"}`, "allowance",
			[]string{"at most 4.00 USD, an allowance and not a calculation (similar app)", "earlier runs: 12.50 USD, allocated and not measured (runs 1 and 2)"}},
	} {
		before, _, _ := strings.Cut(platform, `"spent"`)
		dir := t.TempDir()
		var out bytes.Buffer
		if err := run(t.Context(), []string{"preflight", "-dir", dir, "-spec", specFile(t, before+c.budget+"}}")}, "", nil, &out); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		text, err := os.ReadFile(filepath.Join(dir, "report.json"))
		if err != nil {
			t.Fatal(err)
		}
		var fields struct{ Estimate map[string]any }
		if err := json.Unmarshal(text, &fields); err != nil {
			t.Fatal(err)
		}
		if fields.Estimate["basis"] != c.basis || fields.Estimate["checked"] != true {
			t.Errorf("%s: the report has the estimate %v", name, fields.Estimate)
		}
		preflight := out.String()
		out.Reset()
		if err := run(t.Context(), []string{"report", "-dir", dir}, "", nil, &out); err == nil {
			t.Errorf("%s: an empty run passes", name)
		}
		for _, want := range c.want {
			if !strings.Contains(preflight, want) || !strings.Contains(out.String(), want) {
				t.Errorf("%s: no %q in\n%s\nor in\n%s", name, want, preflight, &out)
			}
		}
	}
}

// TestReadmeExample shows that the command refuses the example of the README.
func TestReadmeExample(t *testing.T) {
	text, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, example, _ := strings.Cut(string(text), "```json\n")
	example, _, _ = strings.Cut(example, "```")
	spec := filepath.Join(t.TempDir(), "spec.json")
	for text, want := range map[string]string{example: "image", example + "{}": "one value"} {
		if err := os.WriteFile(spec, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(t.TempDir(), "run")
		if err := run(t.Context(), []string{"preflight", "-dir", dir, "-spec", spec}, "", nil, new(bytes.Buffer)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
		if _, err := os.Stat(dir); err == nil {
			t.Error("a refused run creates its folder")
		}
	}
}

// TestProcesses starts many commands at the same time, each in its own process.
func TestProcesses(t *testing.T) {
	dir, r := started(t)
	var group sync.WaitGroup
	const n = 12
	command := func(args ...string) {
		group.Go(func() {
			c := exec.Command(os.Args[0], append(args[:1:1], append([]string{"-dir", dir}, args[1:]...)...)...)
			c.Env = append(os.Environ(), "SCALE_TEST_COMMAND=1")
			if out, err := c.CombinedOutput(); err != nil {
				t.Errorf("%s: %v\n%s", args[0], err, out)
			}
		})
	}
	for i := range n {
		command("plan", "-kind", "app", "-name", fmt.Sprintf("%s-%d", r.Run, i))
	}
	// Two attempts of the same phase replace each other, so each has its own.
	names := []string{"archive", "backup", "transfer", "replay"}
	for _, name := range names {
		command("phase", "-name", name, "-start", time.Now().Add(-time.Minute).Format(time.RFC3339), "-source", "test")
	}
	group.Wait()
	for i := range n {
		command("own", "-kind", "app", "-id", fmt.Sprint(i), "-name", fmt.Sprintf("%s-%d", r.Run, i))
	}
	group.Wait()
	r, err := scale.OpenReport(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Planned) != n || len(r.Resources) != n {
		t.Errorf("%d names and %d resources, and not %d of each", len(r.Planned), len(r.Resources), n)
	}
	for _, name := range names {
		if _, ok := r.Measured(scale.PhaseName(name)); !ok {
			t.Errorf("the phase %q is lost", name)
		}
	}
}

// TestFailedAttempt shows that a command that fails early removes the result of
// the command before it.
func TestFailedAttempt(t *testing.T) {
	dir, _ := started(t)
	phase := func(start string) error {
		return run(t.Context(), []string{"phase", "-dir", dir, "-name", "backup", "-start", start, "-source", "test"}, "", nil, new(bytes.Buffer))
	}
	const missing = `"backup" is not measured`
	report := func() string {
		return fmt.Sprint(run(t.Context(), []string{"report", "-dir", dir}, "", nil, new(bytes.Buffer)))
	}
	if err := phase(time.Now().Add(-time.Minute).Format(time.RFC3339)); err != nil || strings.Contains(report(), missing) {
		t.Fatalf("a good phase: %v, %s", err, report())
	}
	if err := phase("yesterday"); err == nil || !strings.Contains(report(), missing) {
		t.Errorf("after a wrong time: %v, %s", err, report())
	}
	if err := run(t.Context(), []string{"verify", "-dir", dir, "-as", "source"}, "x", nil, new(bytes.Buffer)); err == nil {
		t.Error("a verification without a manifest succeeds")
	}
	if r, err := scale.OpenReport(dir); err != nil || len(r.Phases) != 3 || !r.Phases[2].Incomplete {
		t.Errorf("the failed verification is not recorded: %+v, %v", r, err)
	}
}

// TestReadyNeedsSource shows that the wait has a verified source to compare with,
// and that nobody can record the phase by hand.
func TestReadyNeedsSource(t *testing.T) {
	dir, _ := started(t)
	do := func(args ...string) error {
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		return run(ctx, append(args, "-dir", dir), "postgres://a:b@127.0.0.1:1/c", nil, new(bytes.Buffer))
	}
	if err := do("lost"); err != nil {
		t.Fatal(err)
	}
	if err := do("ready"); err == nil || !strings.Contains(err.Error(), "source is not verified") {
		t.Errorf("ready without a verified source: %v", err)
	}
	if err := do("phase", "-name", "ready", "-start", time.Now().Add(-time.Second).Format(time.RFC3339), "-source", "test"); err != nil {
		t.Fatal(err)
	}
	if err := do("report"); err == nil || !strings.Contains(err.Error(), "ready: ") {
		t.Errorf("a phase from a different tool passes: %v", err)
	}
}

// TestWriterStops shows that nobody can verify the copy while orders change it.
func TestWriterStops(t *testing.T) {
	dir, _ := started(t)
	const nobody = "postgres://a:b@127.0.0.1:1/c"
	verify := func() string {
		return fmt.Sprint(run(t.Context(), []string{"verify", "-dir", dir, "-as", "restored"}, nobody, nil, new(bytes.Buffer)))
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	writing := make(chan error, 1)
	go func() {
		writing <- run(ctx, []string{"write", "-dir", dir, "-for", "1m"}, nobody, nil, new(bytes.Buffer))
	}()
	// The writer creates the journal after it has the lock.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "journal.jsonl")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the writer does not start")
		}
	}
	const active = "writer is active"
	if err := verify(); !strings.Contains(err, active) {
		t.Errorf("a verification during the writes: %v", err)
	}
	if r, err := scale.OpenReport(dir); err != nil || len(r.Phases) != 1 || !r.Phases[0].Incomplete {
		t.Errorf("the refused verification is not recorded: %+v, %v", r, err)
	}
	stop()
	<-writing
	if err := verify(); strings.Contains(err, active) || !strings.Contains(err, "manifest") {
		t.Errorf("a verification after the writes: %v", err)
	}
}

// TestExpiry shows that the time limit of the run stops everything that costs
// money, and never the cleanup.
func TestExpiry(t *testing.T) {
	t.Parallel()
	const nobody = "postgres://a:b@127.0.0.1:1/c"
	dir, r := started(t)
	do := func(args ...string) error {
		return run(t.Context(), append(args, "-dir", dir), nobody, strings.NewReader(""), new(bytes.Buffer))
	}
	expire := func(at time.Time) {
		t.Helper()
		path := filepath.Join(dir, "report.json")
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(text, &fields); err != nil {
			t.Fatal(err)
		}
		fields["expires"] = at
		fields["source"] = map[string]any{"server": map[string]any{"system_id": "1", "timeline": 1}}
		if text, err = json.Marshal(fields); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := do("plan", "-kind", "app", "-name", r.Run+"-db"); err != nil {
		t.Fatal(err)
	}
	if err := do("lost"); err != nil {
		t.Fatal(err)
	}
	// The limit stops a running command.
	expire(time.Now().Add(time.Second))
	start := time.Now()
	if err := do("ready"); err == nil || !strings.Contains(err.Error(), "time limit") || time.Since(start) > 10*time.Second {
		t.Errorf("ready after %v: %v", time.Since(start), err)
	}
	before, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"load"}, {"verify", "-as", "source"}, {"archived"}, {"write", "-for", "1s"}, {"ready"},
		{"plan", "-kind", "app", "-name", r.Run + "-late"}, {"own", "-kind", "app", "-id", "2", "-name", r.Run + "-late"},
	} {
		want := "time limit"
		if args[0] == "own" {
			want = "found" // It leads to the command for a resource without a plan.
		}
		if err := do(args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s after the time limit: %v", args[0], err)
		}
	}
	if after, err := os.ReadFile(filepath.Join(dir, "report.json")); err != nil || !bytes.Equal(before, after) {
		t.Errorf("a refused command changes the report (%v)", err)
	}
	if err := do("own", "-kind", "app", "-id", "1", "-name", r.Run+"-db"); err != nil {
		t.Errorf("own after the time limit: %v", err)
	}
	if err := do("found", "-kind", "app", "-id", "2", "-name", r.Run+"-late", "-reason", "created at the time limit"); err != nil {
		t.Errorf("found after the time limit: %v", err)
	}
	if err := do("cleanup"); err != nil {
		t.Errorf("cleanup after the time limit: %v", err)
	}
	if err := do("report"); err == nil || strings.Contains(err.Error(), "time limit") {
		t.Errorf("report after the time limit: %v", err)
	}
}

func TestCleanupList(t *testing.T) {
	dir, r := started(t)
	var out bytes.Buffer
	do := func(args ...string) error { return run(t.Context(), append(args, "-dir", dir), "", nil, &out) }
	if err := do("plan", "-kind", "app", "-name", "production"); err == nil {
		t.Error("a foreign name is planned")
	}
	for _, name := range []string{"-db", "-old"} {
		if err := do("plan", "-kind", "app", "-name", r.Run+name); err != nil {
			t.Fatal(err)
		}
	}
	if err := do("own", "-kind", "app", "-id", "1", "-name", "production"); err == nil {
		t.Error("a foreign resource is accepted")
	}
	if err := do("own", "-kind", "app", "-id", "42", "-name", r.Run+"-db"); err != nil {
		t.Fatal(err)
	}
	if err := do("found", "-kind", "volume", "-id", "5", "-name", r.Run+"-db", "-reason", "attached to the app"); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	want := "volume\t5\t" + r.Run + "-db\tfound without a plan: \"attached to the app\"\n" +
		"app\t42\t" + r.Run + "-db\n" +
		"app\t?\t" + r.Run + "-old\tplanned, and has no ID. Search for this exact name\n"
	if err := do("cleanup"); err != nil || out.String() != want {
		t.Errorf("got %q, %v", &out, err)
	}
}

// TestFullVolume shows that the commands without a floor refuse the opt-in for 80 GB.
func TestFullVolume(t *testing.T) {
	text, err := os.ReadFile("../../../manualrestore/host/scale-80gb.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, dir := filepath.Join(t.TempDir(), "spec.json"), filepath.Join(t.TempDir(), "run")
	if err := os.WriteFile(spec, bytes.Replace(text, []byte(`"signed_off": ""`), []byte(`"signed_off": "test"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"preflight", "-dir", dir, "-spec", spec}, "", nil, new(bytes.Buffer)); err == nil || !strings.Contains(err.Error(), "Use the host driver") {
		t.Errorf("%v", err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("a refused run creates its folder")
	}
}
