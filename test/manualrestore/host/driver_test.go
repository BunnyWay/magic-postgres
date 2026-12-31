package host_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake/command"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

var foreign = []string{"production-app", "production-zone"}

func TestMain(m *testing.M) {
	syscall.Umask(0o077) // Like the command drill.
	if filepath.Base(os.Args[0]) == "large" {
		large(os.Args[1])
	}
	if filepath.Base(os.Args[0]) == "driver" {
		// A driver in its own process, for the tests with signals.
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer stop()
		d := driver(host.Process{Program: os.Args[1], Home: filepath.Dir(os.Args[1])}, os.Args[2])
		if len(os.Args) > 3 {
			d = quick(d)
		}
		if s, err := d.Run(ctx); err != nil {
			fmt.Printf("cleanup=%s\n%v\n", s.Cleanup, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	dir, err := os.MkdirTemp("", "drill-commands-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	commands = filepath.Join(dir, "commands")
	m.Run()
}

var commands string

// Build once so that each command skips the initialization of the driver and the platform.
// Use the same race checks as the test program.
var buildCommands = sync.OnceValue(func() error {
	args := []string{"build", "-o", commands}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return fmt.Errorf("cannot read the build settings")
	}
	for _, s := range info.Settings {
		if s.Key == "-race" && s.Value == "true" {
			args = append(args, "-race")
		}
	}
	cmd := exec.Command("go", append(args, "testdata/commands.go")...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build the commands: %w\n%s", err, out)
	}
	return nil
})

// watchCLI sees each command and its deadline in the driver before the stand-in starts.
type watchCLI struct {
	host.CLI
	before func(context.Context, string)
}

func (c watchCLI) Run(ctx context.Context, dir string, args []string) (host.Reply, error) {
	c.before(ctx, strings.Join(args, " "))
	return c.CLI.Run(ctx, dir, args)
}

func driver(cli host.CLI, dir string) *host.Driver {
	t := host.Normal
	// A job checks its child every 200 ms. Leave time between status commands.
	t.Poll, t.Late, t.Ready, t.Gone = 15*time.Millisecond, 20*time.Second, 30*time.Second, 30*time.Second
	return &host.Driver{CLI: cli, Config: fake.Config, Dir: dir, Repo: "../../..", Shape: fake.Shape, Time: t,
		Class: fake.Class, Simulated: true, Log: func(string) {}}
}

// socketCLI sends repeated requests without starting a Go program for each one.
// Use the CLI process for changes to resources and for scripts that can need several commands.
type socketCLI struct{ host.Process }

func (c socketCLI) Run(ctx context.Context, dir string, args []string) (host.Reply, error) {
	if len(args) == 0 || args[0] == "--version" || changes(strings.Join(args, " ")) || slices.Contains(args, "env") {
		return c.Process.Run(ctx, dir, args)
	}
	if i := slices.Index(args, "--"); i >= 0 {
		if base.Typed(args[i+1:]) > 1024 || strings.ContainsFunc(args[len(args)-1], unicode.IsControl) {
			return c.Process.Run(ctx, dir, args)
		}
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() || !filepath.IsAbs(dir) {
		return host.Reply{}, fmt.Errorf("the command needs a working folder")
	}
	var out bytes.Buffer
	q := command.Request{Args: args, Dir: dir, Env: []string{"HOME=" + c.Home, "NO_COLOR=1", "PATH=/usr/bin:/bin"}}
	code := command.Call(ctx, c.Home, q, &out, io.Discard)
	if ctx.Err() != nil {
		return host.Reply{}, ctx.Err()
	}
	return host.Reply{Out: out.Bytes(), Code: code}, nil
}

func start(t *testing.T) (*fake.Platform, *host.Driver) {
	t.Helper()
	p, d := startProcess(t)
	d.CLI = socketCLI{d.CLI.(host.Process)}
	return p, d
}

// startProcess uses the CLI executable throughout a run, including commands with live output.
func startProcess(t *testing.T) (*fake.Platform, *host.Driver) {
	t.Helper()
	if err := buildCommands(); err != nil {
		t.Fatal(err)
	}
	p, err := fake.StartWith(commands)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	t.Cleanup(func() {
		if t.Failed() {
			showJobs(t, p)
		}
	})
	return p, driver(p.CLI(), filepath.Join(t.TempDir(), "run"))
}

// showJobs shows the raw output of each failed job. All of its data is invented.
func showJobs(t *testing.T, p *fake.Platform) {
	results, _ := filepath.Glob(filepath.Join(p.Dir, "volume-*/jobs/*/result"))
	for _, file := range results {
		result, _ := os.ReadFile(file)
		if !strings.Contains(string(result), "\ncode=0\n") {
			out, _ := os.ReadFile(filepath.Join(filepath.Dir(file), "out"))
			t.Logf("%s\n%s%.4000s", file, result, out)
		}
	}
}

// clean proves that only the resources of other people are left, and that no
// secret is in a command or in the folder of the run.
func clean(t *testing.T, p *fake.Platform, dir string) {
	t.Helper()
	if left := p.Left(); !slices.Equal(left, foreign) {
		t.Errorf("left: %q", left)
	}
	noSecret(t, p, dir)
	text, err := os.ReadFile(filepath.Join(dir, "ledger.json"))
	if err != nil || regexp.MustCompile(`"state": "(creating|owned)"`).Match(text) {
		t.Errorf("the ledger is open: %v\n%s", err, text)
	}
}

func noSecret(t *testing.T, p *fake.Platform, dir string) {
	t.Helper()
	secrets := []string{fake.WriteKey, fake.ReadKey, fake.Hunter}
	for _, call := range p.Calls() {
		for _, s := range secrets {
			if strings.Contains(call, s) {
				t.Errorf("a secret is in %q", call)
			}
		}
		if changes(call) && (strings.Contains(call, " foreign1") || strings.Contains(call, " 11 ")) {
			t.Errorf("a foreign resource is in %q", call)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "private")); !os.IsNotExist(err) {
		t.Error("the private folder still exists")
	}
	filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			t.Error(err)
			return nil
		}
		info, _ := e.Info()
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has the mode %v", path, info.Mode())
		}
		text, _ := os.ReadFile(path)
		for _, s := range secrets {
			if strings.Contains(string(text), s) {
				t.Errorf("a secret is in %s", path)
			}
		}
		return nil
	})
}

func changes(call string) bool {
	return slices.ContainsFunc([]string{"storage zones create", "storage zones delete", "storage zones credentials", "apps deploy", "apps undeploy", "apps delete"},
		func(p string) bool { return strings.HasPrefix(call, p) })
}

var number = regexp.MustCompile(`mpg-drill-[0-9a-f]{8}`)

// TestOrder compares all changes with the guide, and the proofs between them.
func TestOrder(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := startProcess(t)
	var ledgers []string
	hook := func(call string) {
		if strings.HasPrefix(call, "storage zones create") || strings.HasPrefix(call, "apps deploy") {
			text, _ := os.ReadFile(filepath.Join(d.Dir, "ledger.json"))
			ledgers = append(ledgers, string(text))
		}
	}
	p.Set(func(p *fake.Platform) { p.Faults.Late, p.Hook = 2, hook })
	s, err := d.Run(t.Context())
	if err != nil || s.Result != "pass" || s.Cleanup != "complete" || !slices.Equal(s.Passed, []string{"pitr", "latest"}) {
		t.Fatal(s, err)
	}
	clean(t, p, d.Dir)

	tail := " --profile SIMULATED --output json"
	want := []string{
		"storage zones create RUN-s3 --region " + string(platform.Regions[0].Zone) + " --tier ssd --s3 --no-link --force" + tail,
		"storage zones credentials 5001 --connection s3 --save-env" + tail,
		"storage zones credentials 5001 --connection s3 --read-only --save-env" + tail,
		"apps deploy --container db" + tail,
		"EXEC SIM2 seed.sql", "EXEC SIM2 backup now", "EXEC SIM2 start after-backup",
		"apps undeploy --id SIM2 --force" + tail,
		"apps deploy --container db" + tail,
		"EXEC SIM3 start pitr", "EXEC SIM3 start latest",
		"apps undeploy --id SIM3 --force" + tail, "apps delete --id SIM3 --force" + tail,
		"apps undeploy --id SIM2 --force" + tail, "apps delete --id SIM2 --force" + tail,
		"storage zones delete 5001 --force" + tail,
	}
	step := regexp.MustCompile(`^apps console --id (\w+) .*(-f /tmp/drill/|magic-postgres |bash /tmp/drill/job\.sh )(seed\.sql|backup now|start [\w-]+)`)
	var got []string
	looks, between := 0, map[string]int{}
	for _, call := range p.Calls() {
		if strings.HasPrefix(call, "apps show --id SIM2") {
			looks++
		}
		if m := step.FindStringSubmatch(call); m != nil {
			got = append(got, "EXEC "+m[1]+" "+m[3])
		} else if changes(call) {
			got = append(got, number.ReplaceAllString(call, "RUN"))
		} else {
			continue
		}
		between[got[len(got)-1]], looks = looks, 0
	}
	if !slices.Equal(got, want) {
		t.Errorf("the order is:\n%s", strings.Join(got, "\n"))
	}
	// The proof that the source stopped, before the second deploy and each restore.
	for _, before := range []string{want[8], want[9], want[10]} {
		if between[before] < 3 {
			t.Errorf("%d looks at the source before %q", between[before], before)
		}
	}
	// Directly before each change: a list for a creation, and the exact resource for
	// each other change.
	calls := p.Calls()
	for i, call := range calls {
		var before []string
		switch {
		case strings.HasPrefix(call, "storage zones create"), strings.HasPrefix(call, "storage zones delete"):
			before = []string{"storage zones list"}
		case strings.HasPrefix(call, "apps deploy"):
			before = []string{"apps list"}
		case strings.HasPrefix(call, "apps undeploy"), strings.HasPrefix(call, "apps delete"):
			id := strings.Fields(call)[3]
			before = []string{"apps list", "api GET /mc/apps/" + id, "apps volumes list --id " + id}
		}
		for n, want := range before {
			if got := calls[i-len(before)+n]; !strings.HasPrefix(got, want) {
				t.Errorf("%q is before %q, and not %q", got, call, want)
			}
		}
	}
	// Each creation was on the disk before.
	for i, part := range []string{"s3", "src", "dst"} {
		if ok := regexp.MustCompile(`-` + part + `",[^}]*"state": "creating"`).MatchString(ledgers[i]); !ok {
			t.Errorf("no plan before the creation of %s", part)
		}
	}
}

// TestFailures breaks one thing in each run. The cleanup must still be complete.
func TestFailures(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	second := func(f fake.Faults) func(*fake.Platform) {
		return func(p *fake.Platform) {
			p.Hook = func(call string) {
				if strings.HasPrefix(call, "apps undeploy") {
					p.Set(func(p *fake.Platform) { p.Faults = f })
				}
			}
		}
	}
	always := func(f fake.Faults) func(*fake.Platform) { return func(p *fake.Platform) { p.Faults = f } }
	once := func(call string) map[string]int { return map[string]int{call: 1} }
	pass := "result=pass\nclass=manual-remote-storage\n"
	after := func(text string) fake.Faults {
		return fake.Faults{Recover: map[string]string{"after": "psql:/drill/after-backup.sql:" + text + "\n"}}
	}
	for name, c := range map[string]struct {
		set    func(*fake.Platform)
		reason string
		// never is a command that must not start.
		never string
		// short is for a limit that must end. All waits before it need only one look.
		short bool
	}{
		"zone without answer":        {set: always(fake.Faults{Lose: once("storage zones create"), Late: 4}), reason: "the code 1", never: "storage zones credentials"},
		"no zone":                    {set: always(fake.Faults{Drop: once("storage zones create")}), reason: "the code 1", never: "apps deploy", short: true},
		"pull zone":                  {set: always(fake.Faults{PullZone: true}), reason: "no pull zone", never: "storage zones credentials"},
		"no password":                {set: always(fake.Faults{Drop: once("storage zones credentials")}), reason: "the code 1", never: "apps deploy"},
		"password without an answer": {set: always(fake.Faults{Lose: once("storage zones credentials")}), reason: "the code 1", never: "apps deploy"},
		"address of a pull zone":     {set: always(fake.Faults{MoreEnv: "FAKE_CDN_URL=https://x.b-cdn.net"}), reason: "known form", never: "apps deploy"},
		"same password":              {set: always(fake.Faults{SameKey: true}), reason: "not different", never: "apps deploy"},
		"source without answer":      {set: always(fake.Faults{Lose: once("apps deploy"), Late: 4}), reason: "the code 1", never: "apps console"},
		"no source":                  {set: always(fake.Faults{Drop: once("apps deploy")}), reason: "the code 1", never: "apps console", short: true},
		"destination without answer": {set: second(fake.Faults{Lose: once("apps deploy"), Late: 4}), reason: "the code 1", never: "job.sh start pitr"},
		"public endpoint":            {set: always(fake.Faults{Public: true}), reason: "no endpoint", never: "apps console"},
		"other image":                {set: always(fake.Faults{OtherImage: true}), reason: "this digest", never: "apps console", short: true},
		"source stays attached":      {set: always(fake.Faults{Attached: true}), reason: "still attached", never: "SIM3", short: true},
		"instance still runs":        {set: always(fake.Faults{Running: true}), reason: "can still run", never: "SIM3", short: true},
		"failed restore":             {set: always(fake.Faults{Recover: map[string]string{"pitr": "result=fail\nreason=the volume is too small\n"}}), reason: "pitr: the job pitr failed with the code 1: the volume is too small", never: "job.sh start latest"},
		"second after-backup": {set: always(after("11: ERROR:  P0001: this step works only one time, after seed.sql\nCONTEXT:  PL/pgSQL function inline_code_block line 3 at RAISE")),
			reason: "the job after-backup failed with the code 3: the error of Postgres has the code P0001: this step works only one time, after seed.sql. Its command: psql ", never: "SIM3"},
		"no change file": {set: always(after("46: ERROR:  P0001: the last change file did not arrive in 2 minutes")),
			reason: "the error of Postgres has the code P0001: the last change file did not arrive in 2 minutes. Its command: psql ", never: "SIM3"},
		"other text of Postgres": {set: always(after("9: ERROR:  P0001: " + fake.Hunter)), reason: "the error of Postgres has the code P0001. Its command: psql ", never: "SIM3"},
		"error of bash": {set: always(fake.Faults{Recover: map[string]string{"pitr": "result=fail\n/x/recover.sh: line 7: gosu: command not found\n"}}),
			reason: "the job pitr failed with the code 1: recover.sh: line 7: gosu: command not found. Its command: bash recover.sh pitr manifest"},
		"secret in an error": {set: always(fake.Faults{Recover: map[string]string{"pitr": "result=fail\n/x/recover.sh: line 7: " + fake.ReadKey + "\n"}}),
			reason: "the job pitr failed with the code 1: no known error is in the "},
		"other class":            {set: always(fake.Faults{Recover: map[string]string{"pitr": pass}}), reason: "wrong value for", never: "job.sh start latest"},
		"secret in the evidence": {set: always(fake.Faults{Recover: map[string]string{"latest": "result=pass\nx=" + fake.ReadKey + "\n"}}), reason: "wrong value for"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := start(t)
			p.Set(c.set)
			if c.short {
				d.Time.Ready, d.Time.Late = 300*time.Millisecond, 200*time.Millisecond
			}
			s, err := d.Run(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.reason) || s.Result != "fail" || s.Cleanup != "complete" {
				t.Errorf("%+v\n%v", s, err)
			}
			if err != nil && (strings.Contains(err.Error(), fake.Hunter) || strings.Contains(err.Error(), fake.ReadKey)) {
				t.Error("a secret is in the error")
			}
			if calls := p.Calls(); c.never != "" && slices.ContainsFunc(calls, func(call string) bool { return strings.Contains(call, c.never) }) {
				t.Errorf("%q started", c.never)
			}
			clean(t, p, d.Dir)
		})
	}
}

// TestRestoreFailure reads the record of a failure at the first change of the
// cleanup. The record must have the reason, but no raw line and no secret.
func TestRestoreFailure(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	const raw = "2026-12-24 10:00:00.000 UTC [7] FATAL:  raw-text "
	const id = "run=00000000-0000-0000-0000-000000000001\n"
	for name, c := range map[string]struct {
		mode, out string
		faults    fake.Faults
		want      host.Failure
	}{
		"reason": {mode: "pitr", out: raw + fake.Hunter + "\nresult=fail\nreason=the backup tool failed\n",
			want: host.Failure{Code: "1", Reason: "the backup tool failed", Unknown: []int{1}}},
		"second mode": {mode: "latest", out: "result=fail\nreason=the files are damaged\n",
			want: host.Failure{Code: "1", Reason: "the files are damaged"}},
		"no reason":     {mode: "pitr", out: "result=fail\n" + raw + "\n", want: host.Failure{Code: "1", Unknown: []int{2}}},
		"raw reason":    {mode: "pitr", out: "reason=raw-text\nresult=fail\n", want: host.Failure{Code: "1"}},
		"secret reason": {mode: "pitr", out: "result=fail\nreason=" + fake.ReadKey + "\n", want: host.Failure{Code: "1"}},
		"pass with an error code": {mode: "pitr", out: "result=pass\n" + id + "result=fail\n",
			want: host.Failure{Code: "1", Unknown: []int{3}, Seen: map[string]string{"run": id[4:40]}}},
		"more lines": {mode: "pitr", out: "result=pass\n" + id + strings.Repeat(raw+"\n", 9),
			want: host.Failure{Code: "0", Unknown: []int{3, 4, 5, 6, 7}, Seen: map[string]string{"run": id[4:40]}}},
		"other rows": {mode: "pitr", out: "result=pass\nmode=pitr\nrows=7\nclass=raw-text\nx=" + fake.ReadKey + "\n",
			want: host.Failure{Code: "0", Seen: map[string]string{"mode": "pitr", "rows": "7"}}},
		"no complete output": {mode: "pitr", faults: fake.Faults{Drop: map[string]int{"job.sh output pitr": 99}},
			out: "result=fail\nreason=raw-text\n", want: host.Failure{Code: "1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := start(t)
			path := filepath.Join(d.Dir, "evidence", c.mode+"-failure.json")
			var before []byte
			p.Set(func(p *fake.Platform) {
				p.Faults = c.faults
				p.Faults.Recover = map[string]string{c.mode: c.out}
				p.Hook = func(call string) {
					if strings.HasPrefix(call, "apps undeploy --id SIM3") && before == nil {
						before, _ = os.ReadFile(path)
					}
				}
			})
			s, err := d.Run(t.Context())
			if err == nil || s.Result != "fail" || slices.Contains(s.Passed, c.mode) || s.Cleanup != "complete" {
				t.Errorf("%+v\n%v", s, err)
			}
			if _, err := os.Stat(filepath.Join(d.Dir, "evidence", c.mode)); !os.IsNotExist(err) {
				t.Error("a failed restore has good evidence")
			}
			var got host.Failure
			if err := json.Unmarshal(before, &got); err != nil {
				t.Fatalf("no record before the cleanup: %v", err)
			}
			if got.Result != "fail" || got.Mode != c.mode || got.End != "exit" || got.Code != c.want.Code || got.Reason != c.want.Reason ||
				!slices.Equal(got.Unknown, c.want.Unknown) || !maps.Equal(got.Seen, c.want.Seen) {
				t.Errorf("%s", before)
			}
			if name == "other rows" && (!slices.Contains(got.Wrong, "rows") || slices.Contains(got.Wrong, "mode")) {
				t.Errorf("wrong values: %q", got.Wrong)
			}
			if strings.Contains(string(before), "raw-text") || len(before) > 4<<10 {
				t.Errorf("raw text, or too long: %s", before)
			}
			clean(t, p, d.Dir)
		})
	}
}

// at sets the faults at the first command with this text.
func at(text string, f fake.Faults) func(*fake.Platform) {
	return func(p *fake.Platform) {
		var once sync.Once
		p.Hook = func(call string) {
			if strings.Contains(call, text) {
				once.Do(func() { p.Set(func(p *fake.Platform) { p.Faults = f }) })
			}
		}
	}
}

// count is how many commands have this text.
func count(p *fake.Platform, text string) (n int) {
	for _, call := range p.Calls() {
		if strings.Contains(call, text) {
			n++
		}
	}
	return n
}

// TestJobAnswers breaks the connection to a job. No job may start two times.
func TestJobAnswers(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	n := func(call string, n int) map[string]int { return map[string]int{call: n} }
	for name, c := range map[string]struct {
		faults fake.Faults
		reason string
		stops  int
	}{
		"copy without answer":     {fake.Faults{Lose: n("recover.sh.b64", 2)}, "", 0},
		"copy with a cut answer":  {fake.Faults{Cut: n("job.sh.b64", 2)}, "", 0},
		"start without answer":    {fake.Faults{Lose: n("job.sh start", 3)}, "", 0},
		"start with a cut answer": {fake.Faults{Cut: n("job.sh start", 3)}, "", 0},
		"start without effect":    {fake.Faults{Drop: n("job.sh start pitr", 1)}, "the job pitr did not start, and it must not start again", 1},
		"some looks fail":         {fake.Faults{Lose: n("job.sh status", 4)}, "", 0},
		"all looks fail":          {fake.Faults{Cut: n("job.sh status pitr", 99)}, "status pitr: the command did not end normally", 1},
		"everything fails":        {fake.Faults{Drop: n("job.sh st", 99)}, "can still run until its app is deleted", 5},
		"output fails":            {fake.Faults{Cut: n("job.sh output", 4)}, "", 0},
		"output has less lines":   {fake.Faults{Thin: n("job.sh output pitr", 4)}, "", 0},
		"never a good output":     {fake.Faults{Thin: n("job.sh output pitr", 99)}, "the output of pitr is not complete", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := start(t)
			p.Set(func(p *fake.Platform) { p.Faults = c.faults })
			s, err := d.Run(t.Context())
			if c.reason == "" && (err != nil || s.Result != "pass") || c.reason != "" && (err == nil || !strings.Contains(err.Error(), c.reason) || s.Result != "fail") || s.Cleanup != "complete" {
				t.Errorf("%+v\n%v", s, err)
			}
			for _, job := range []string{"after-backup", "pitr", "latest"} {
				if got := count(p, "job.sh start "+job); got > 1 {
					t.Errorf("%s: %d starts", job, got)
				}
			}
			if c.reason != "" && count(p, "start latest") > 0 {
				t.Error("latest started after a failure")
			}
			if got := count(p, "job.sh stop"); got != c.stops {
				t.Errorf("%d stops", got)
			}
			clean(t, p, d.Dir)
		})
	}
}

// TestJobInterrupted ends the driver's work during a restore that hangs. The restore
// must end before the app does.
func TestJobInterrupted(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := start(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	looks, result := 0, ""
	p.Set(func(p *fake.Platform) {
		p.Faults.Recover = map[string]string{"pitr": "hang"}
		p.Hook = func(call string) {
			switch {
			case strings.Contains(call, "job.sh status pitr"):
				if looks++; looks == 3 {
					cancel()
				}
			case strings.HasPrefix(call, "apps undeploy --id SIM3"):
				text, _ := os.ReadFile(filepath.Join(p.Dir, "volume-SIM3/jobs/pitr/result"))
				result = string(text)
			}
		}
	})
	s, err := d.Run(ctx)
	if err == nil || s.Cleanup != "complete" || count(p, "start pitr") != 1 || count(p, "start latest") != 0 {
		t.Errorf("%+v %v", s, err)
	}
	if !strings.HasPrefix(result, "end=stopped\n") {
		t.Errorf("the job before the end of its app: %q", result)
	}
	clean(t, p, d.Dir)
}

// TestProofOfDeletion has the list of the volumes that is late, and a 404 that is not
// for the exact app.
func TestProofOfDeletion(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := start(t)
	p.Set(at("apps delete", fake.Faults{Linger: 4}))
	if s, err := d.Run(t.Context()); err != nil || s.Cleanup != "complete" {
		t.Errorf("%+v %v", s, err)
	}
	clean(t, p, d.Dir)
	calls := p.Calls()
	last := 0
	for i, call := range calls {
		if strings.HasPrefix(call, "apps delete --id SIM3") {
			last = i
		}
	}
	after := 0
	for _, call := range calls[last:] {
		if strings.HasPrefix(call, "apps volumes list --id SIM3") {
			after++
		}
	}
	if after != 7 { // 4 with the volume, and then 3 without it.
		t.Errorf("%d looks at the volumes", after)
	}

	p, d = start(t)
	d.Time.Gone = 300 * time.Millisecond
	p.Set(at("apps delete", fake.Faults{OtherMissing: true}))
	s, err := d.Run(t.Context())
	if err == nil || s.Cleanup != "incomplete" || !strings.Contains(err.Error(), "no proof that it is gone") {
		t.Errorf("%+v %v", s, err)
	}
	noSecret(t, p, d.Dir)
}

// TestDeletionWithProblems loses and drops answers of the cleanup.
func TestDeletionWithProblems(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	for _, call := range []string{"apps undeploy", "apps delete", "storage zones delete"} {
		for _, lose := range []bool{false, true} {
			t.Run(fmt.Sprint(call, lose), func(t *testing.T) {
				t.Parallel()
				p, d := start(t)
				p.Set(func(p *fake.Platform) {
					p.Hook = func(now string) {
						if strings.Contains(now, "job.sh start latest") {
							f := fake.Faults{Drop: map[string]int{call: 2}}
							if lose {
								f.Lose, f.Drop = f.Drop, nil
							}
							p.Set(func(p *fake.Platform) { p.Faults = f })
						}
					}
				})
				if s, err := d.Run(t.Context()); err != nil || s.Cleanup != "complete" {
					t.Errorf("%+v %v", s, err)
				}
				clean(t, p, d.Dir)
			})
		}
	}
}

// TestOtherIdentity shows that the cleanup never deletes a resource with a
// different name, that it says so, and that it still removes the others.
func TestOtherIdentity(t *testing.T) {
	t.Parallel()
	const other = "renamed-by-somebody"
	for kind, want := range map[string][]string{
		"app":  {foreign[0], other, foreign[1]},
		"zone": {foreign[0], foreign[1], other},
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			p, d := start(t)
			p.Set(func(p *fake.Platform) { p.Faults.Renamed = kind })
			s, err := d.Run(t.Context())
			if err == nil || !strings.Contains(err.Error(), "NOT REMOVED: "+kind+" mpg-drill-") || s.Cleanup != "incomplete" {
				t.Errorf("%+v %v", s, err)
			}
			if left := p.Left(); !slices.Equal(left, want) {
				t.Errorf("left: %q", left)
			}
			noSecret(t, p, d.Dir)
		})
	}
}

// variants are the small drill, the large run, and the crash test.
var variants = map[string]func(*testing.T) (*fake.Platform, *host.Driver){
	"drill": start,
	"large": func(t *testing.T) (*fake.Platform, *host.Driver) { return startLarge(t, fake.Large()) },
	"crash": startLoss,
}

// TestSecondApp has two apps with the name of the source. Nobody knows which one is from this
// run, so both stay.
func TestSecondApp(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	try := func(name string, start func(*testing.T) (*fake.Platform, *host.Driver), set func(*fake.Platform), reason string) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := start(t)
			p.Set(set)
			s, err := d.Run(t.Context())
			if s.Ledger == nil {
				t.Fatal(err)
			}
			source := s.Ledger.Source.Name
			// The run and its cleanup both say it.
			if err == nil || strings.Count(err.Error(), source+": "+reason) != 2 || !strings.Contains(err.Error(), "NOT REMOVED: app "+source) ||
				s.Result != "fail" || s.Cleanup != "incomplete" {
				t.Errorf("%+v\n%v", s, err)
			}
			if left := p.Left(); !slices.Equal(left, []string{foreign[0], source, source, foreign[1]}) {
				t.Errorf("left: %q", left)
			}
			if n := count(p, "apps undeploy") + count(p, "apps delete"); n > 0 {
				t.Errorf("%d commands stop or delete an app", n)
			}
			noSecret(t, p, d.Dir)
		})
	}
	for name, start := range variants {
		try(name, start, func(p *fake.Platform) { p.Faults.Second = true }, "more than one resource has this name. A person must look at them")
	}
	// Now the run already knows the ID of its app.
	try("later", start, at("apps console", fake.Faults{Second: true}), "the ID and the name do not belong together, so nothing is changed")
}

// TestOtherCLI has a CLI with a different version. Neither a run nor a cleanup gives it a second
// command.
func TestOtherCLI(t *testing.T) {
	t.Parallel()
	for name, start := range variants {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, d := start(t)
			p.Set(func(p *fake.Platform) { p.Faults.Version = platform.HelpVersion + "0" })
			const reason = "the CLI does not have the version " + platform.HelpVersion
			if s, err := d.Run(t.Context()); err == nil || err.Error() != reason || s.Result != "fail" {
				t.Errorf("%+v\n%v", s, err)
			}
			if err := d.Cleanup(t.Context()); err == nil || err.Error() != reason {
				t.Errorf("the cleanup: %v", err)
			}
			if calls := p.Calls(); !slices.Equal(calls, []string{"--version", "--version"}) {
				t.Errorf("commands %q", calls)
			}
		})
	}
}

// TestInterrupted stops the run at each different command.
func TestInterrupted(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	p, d := start(t)
	if _, err := d.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	kind := regexp.MustCompile(`SIM\d|--profile.*(--output json|-- bash -c)|[A-Za-z0-9+/=]{100,}|[0-9a-f]{64}|mpg-drill-[0-9a-f]{8}`)
	// The number of looks is different in each run, so a moment is the Nth command of
	// its kind.
	type moment struct {
		kind string
		n    int
	}
	seen, at := map[string]int{}, []moment{}
	for _, call := range p.Calls() {
		if strings.Contains(call, "apps delete") {
			break // The rest is the cleanup, and TestKilled stops it.
		}
		if k := kind.ReplaceAllString(call, ""); seen[k] == 0 || changes(call) {
			seen[k]++
			at = append(at, moment{k, seen[k]})
		}
	}
	if len(at) < 20 {
		t.Fatalf("only %d commands", len(at))
	}
	for i, m := range at[1:] {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			p, d := start(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var mu sync.Mutex
			n, during := 0, ""
			hook := func(call string) {
				mu.Lock()
				defer mu.Unlock()
				if kind.ReplaceAllString(call, "") != m.kind {
					return
				}
				if n++; n == m.n {
					during = call
					cancel()
				}
			}
			p.Set(func(p *fake.Platform) { p.Hook = hook })
			s, err := d.Run(ctx)
			if s.Cleanup != "complete" || err == nil && !strings.HasPrefix(during, "apps undeploy") {
				t.Errorf("during %.80q: %+v %v", during, s, err)
			}
			clean(t, p, d.Dir)
		})
	}
}

// TestKilled ends the process of the driver at the worst moments. After SIGTERM it
// cleans up itself. After SIGKILL, a new process does it with the ledger.
func TestKilled(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, sig := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM} {
		for _, at := range []string{"storage zones create", "storage zones credentials", "apps deploy", "job.sh start pitr", "job.sh status pitr", "apps undeploy", "apps delete", "storage zones delete"} {
			t.Run(sig.String()+" at "+at, func(t *testing.T) {
				t.Parallel()
				p, d := startProcess(t)
				d.Dir += "-other"
				link := filepath.Join(p.Dir, "driver")
				if err := os.Symlink(self, link); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command(link, filepath.Join(p.Dir, "bunny"), d.Dir)
				var out strings.Builder
				cmd.Stdout = &out
				started, ended, once := make(chan struct{}), make(chan struct{}), sync.Once{}
				hook := func(call string) {
					if !strings.Contains(call, at) {
						return
					}
					once.Do(func() {
						<-started
						if err := d.Cleanup(t.Context()); err == nil || !strings.Contains(err.Error(), "different process") {
							t.Errorf("a second process: %v", err)
						}
						cmd.Process.Signal(sig)
						if sig == syscall.SIGKILL {
							<-ended // The command has its effect after the end of the driver.
						}
					})
				}
				p.Set(func(p *fake.Platform) { p.Hook = hook })
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				close(started)
				err := cmd.Wait()
				close(ended)
				inCleanup := at == "apps delete" || at == "storage zones delete"
				switch {
				case sig == syscall.SIGTERM:
					if !inCleanup && (err == nil || !strings.Contains(out.String(), "cleanup=complete")) {
						t.Errorf("%v\n%s", err, out.String())
					}
				default:
					if err == nil {
						t.Error("the driver was not killed")
					}
					d.Simulated = false
					if err := d.Cleanup(t.Context()); err == nil || !strings.Contains(err.Error(), "stay apart") {
						t.Errorf("the real cleanup of a rehearsal: %v", err)
					}
					d.Simulated = true
					if err := d.Cleanup(t.Context()); err != nil {
						t.Error(err)
					}
				}
				clean(t, p, d.Dir)
			})
		}
	}
}

// TestNoRealRun shows what ends a real run before its first command. It is not
// parallel, because it changes Blockers.
func TestNoRealRun(t *testing.T) {
	if len(host.Blockers) > 0 {
		t.Errorf("the live checks passed, but this blocks a run: %q", host.Blockers)
	}
	for name, change := range map[string]func(*host.Driver){
		"a blocker":             func(*host.Driver) { host.Blockers = []string{"a test"} },
		"names of the stand-in": func(d *host.Driver) { d.Shape = fake.Shape },
		"class of the stand-in": func(d *host.Driver) { d.Class = fake.Class },
	} {
		p, d := start(t)
		d.Simulated, d.Class, d.Shape = false, host.RealClass, host.Recorded
		change(d)
		_, err := d.Run(t.Context())
		host.Blockers = nil
		if err == nil || !strings.Contains(err.Error(), "not possible") || len(p.Calls()) > 0 {
			t.Error(name, err, p.Calls())
		}
		if _, err := os.Stat(d.Dir); !os.IsNotExist(err) {
			t.Error(name, "made the folder of the run")
		}
	}

	p, _ := start(t)
	inside, _ := filepath.Abs("run")
	d := driver(p.CLI(), inside)
	if _, err := d.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "outside of a Git repository") {
		t.Error(err)
	}
}

// TestRealImage uses the image of the project, the real recover.sh, and the local S3
// stand-in. Only the CLI is a stand-in. It is no evidence for bunny.net.
func TestRealImage(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	_, d := realImage(t)
	s, err := d.Run(t.Context())
	if err != nil || s.Result != "pass" || len(s.Passed) != 2 {
		t.Fatalf("%+v %v", s, err)
	}
	for _, mode := range s.Passed {
		text, _ := os.ReadFile(filepath.Join(d.Dir, "evidence", mode))
		t.Logf("%s", text)
	}
	text, _ := os.ReadFile(filepath.Join(d.Dir, "evidence/summary.json"))
	var back host.Summary
	if json.Unmarshal(text, &back) != nil || back.Class != "local-stand-in" {
		t.Error("the summary is not readable")
	}
}

// realImage returns a driver whose apps are real containers. At the end, it proves
// that nothing is left.
func realImage(t *testing.T) (*fake.Platform, *host.Driver) {
	t.Helper()
	return realApps(t, docker.Build(t, "../../.."))
}

func realApps(t *testing.T, image string) (*fake.Platform, *host.Driver) {
	t.Helper()
	name, ca := platform.Regions[0].Zone.S3Host(), "/etc/s3-ca.pem"
	p, d := startProcess(t)
	d.Class, d.Time.Poll, d.Time.Ready = "local-stand-in", 200*time.Millisecond, 3*time.Minute

	var mu sync.Mutex
	var store *s3.Server
	containers, volumes, logs := map[string]*docker.Container{}, map[string]string{}, map[string]string{}
	deployed := func(a *fake.App) {
		mu.Lock()
		defer mu.Unlock()
		a.Env["SSL_CERT_FILE"], a.Env["BUNNYNET_MC_APPID"] = ca, a.ID // Like the platform.
		volume := volumes[a.ID]
		if volume == "" {
			// Only this test writes to the volume, so df does not show other work on the host.
			volume = docker.SmallVolume(t, image, d.Config.GB*1e9>>20)
			volumes[a.ID] = volume
		}
		// The empty volume can refuse with MP420 before Docker sets the restart policy.
		// Hold the S3 answer until Docker finishes the update.
		updated := make(chan struct{})
		store.SetFaults(s3.Fault{Match: func(*http.Request) bool {
			<-updated
			return false
		}})
		defer store.SetFaults()
		defer close(updated)
		containers[a.ID] = docker.Start(t, docker.Options{Image: image, Ports: []string{}, Hosts: []string{name}, Env: a.Env,
			Volumes: map[string]string{volume: "/var/lib/postgresql"}, Files: map[string][]byte{ca: store.CA}})
		// The platform starts a container again that ended.
		if out, err := exec.Command("docker", "update", "--restart", "unless-stopped", containers[a.ID].ID).CombinedOutput(); err != nil {
			t.Errorf("%v %s", err, out)
		}
	}
	undeployed := func(a *fake.App) { containers[a.ID].Stop() }
	// New settings make a new container on the same volume.
	changed := func(a *fake.App) {
		logs[a.ID] += containers[a.ID].Logs()
		containers[a.ID].Stop()
		deployed(a)
	}
	lines := func(a *fake.App) []string { return strings.Split(logs[a.ID]+containers[a.ID].Logs(), "\n") }
	stream := func(a *fake.App, args []string, out io.Writer) int {
		mu.Lock()
		c := containers[a.ID]
		mu.Unlock()
		cmd := exec.Command("docker", append([]string{"exec", "-t", c.ID}, args...)...)
		cmd.Stdout, cmd.Stderr = out, out
		cmd.Run()
		return cmd.ProcessState.ExitCode()
	}
	inside := func(a *fake.App, args []string) (string, int) {
		var out strings.Builder
		code := stream(a, args, &out)
		return out.String(), code
	}
	// The name of the zone is random, so the store starts with the zone.
	hook := func(call string) {
		if words := strings.Fields(call); strings.HasPrefix(call, "storage zones create") {
			s, err := s3.Start(words[3], fake.WriteKey, fake.ReadKey)
			if err != nil {
				t.Error(err)
				return
			}
			t.Cleanup(s.Close)
			mu.Lock()
			store = s
			mu.Unlock()
			p.Set(func(p *fake.Platform) { p.Port = fmt.Sprintf(":%d", s.Port) })
		}
	}
	p.Set(func(p *fake.Platform) {
		p.Deployed, p.Undeployed, p.Exec, p.Stream, p.Hook = deployed, undeployed, inside, stream, hook
		p.Changed, p.Logs = changed, lines
	})
	t.Cleanup(func() { clean(t, p, d.Dir) })
	return p, d
}

// TestSetting has a setting with only one region, and its zone in a different one. The large run
// has no other limit for its volumes of 100 GB.
func TestSetting(t *testing.T) {
	host.SkipSlow(t)
	before := platform.Regions
	t.Cleanup(func() { platform.Regions = before })
	platform.Regions = []platform.Region{{Apps: "XA", Zone: "XB"}}
	small, full := fake.Config, fake.Full()
	for _, region := range []base.Place{"", "DE", before[0].Apps, "XA"} {
		small.Region, full.Region = region, string(region)
		for _, c := range []host.Config{small, host.ScaleConfig(small.Profile, small.Registry, full), host.LossConfig(rpo.Spec{Class: rpo.Simulated, Profile: small.Profile,
			Registry: small.Registry, Region: region, Image: small.Image, Minutes: 30, Cleanup: 10, Allowance: 1})} {
			plan, err := host.Plan(c)
			if region == "XA" {
				if err != nil || strings.Count(plan, " in XA\n") != 2 || strings.Count(plan, " in XB\n") != 1 {
					t.Errorf("%v\n%s", err, plan)
				}
				continue
			}
			p, d := start(t)
			d.Config = c
			_, run := d.Run(t.Context())
			for _, err := range []error{err, run} {
				if err == nil || !strings.Contains(err.Error(), "must be one of [XA]") && !strings.Contains(err.Error(), "region: not set") {
					t.Errorf("%q: %v", region, err)
				}
			}
			if _, err := os.Stat(d.Dir); !os.IsNotExist(err) || len(p.Calls()) > 0 {
				t.Errorf("%q: commands %q, and the folder: %v", region, p.Calls(), err)
			}
		}
	}
	p, d := start(t)
	d.Config = small
	s, err := d.Run(t.Context())
	if err != nil || s.Result != "pass" || s.Cleanup != "complete" {
		t.Fatalf("%+v\n%v", s, err)
	}
	clean(t, p, d.Dir)
	if count(p, "storage zones create") != 1 || count(p, "--region XB --tier ssd") != 1 {
		t.Errorf("the zone is in a different region: %q", p.Calls())
	}
}
