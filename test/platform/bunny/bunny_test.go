package bunny

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/fake"
	"github.com/BunnyWay/magic-postgres/test/platform/plan"
)

// The stand-in for the CLI is this test program, behind a link. Its folder has
// the answers, because the reader gives no variables of the test to it.
const (
	answersFile = "answers.json"
	callsFile   = "calls.json"
	hunter      = "hunter2"
)

type answers struct {
	Version string // all of stdout for --version
	Out     string
	Err     string
	Code    int
	// Flood writes without an end to stdout or stderr.
	Flood string
	// Hang starts a child with the same output, and then waits.
	Hang bool
	// Orphan starts the child, and ends.
	Orphan bool
	// Each has different answers for commands with these first two words.
	Each map[string]reply
}

type reply struct {
	Out  string
	Code int
}

type call struct {
	Args  []string
	Env   []string
	Dir   string
	Files int
	PID   int
	Input int
}

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "bunny" {
		os.Exit(standIn(filepath.Dir(os.Args[0])))
	}
	os.Exit(m.Run())
}

func standIn(dir string) int {
	if len(os.Args) == 2 && os.Args[1] == "sleep" {
		time.Sleep(time.Minute)
		return 0
	}
	var a answers
	text, err := os.ReadFile(filepath.Join(dir, answersFile))
	if err != nil || json.Unmarshal(text, &a) != nil {
		return 99
	}
	wd, _ := os.Getwd()
	files, _ := os.ReadDir(wd)
	input, _ := os.Stdin.Read(make([]byte, 1))
	line, _ := json.Marshal(call{os.Args[1:], os.Environ(), wd, len(files), os.Getpid(), input})
	f, err := os.OpenFile(filepath.Join(dir, callsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 98
	}
	f.Write(append(line, '\n'))
	f.Close()
	if slices.Equal(os.Args[1:], []string{"--version"}) {
		fmt.Print(a.Version)
		return 0
	}
	if len(os.Args) > 2 {
		if one, ok := a.Each[os.Args[1]+" "+os.Args[2]]; ok {
			a.Out, a.Code = one.Out, one.Code
		}
	}
	if a.Hang || a.Orphan {
		child := exec.Command(os.Args[0], "sleep")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if child.Start() != nil {
			return 97
		}
		os.WriteFile(filepath.Join(dir, "child"), fmt.Append(nil, child.Process.Pid), 0o600)
		if a.Hang {
			time.Sleep(time.Minute)
		}
	}
	for a.Flood != "" {
		to := os.Stdout
		if a.Flood == "stderr" {
			to = os.Stderr
		}
		if _, err := to.WriteString(strings.Repeat(hunter, 1000)); err != nil {
			return 96
		}
	}
	fmt.Print(a.Out)
	fmt.Fprint(os.Stderr, a.Err)
	return a.Code
}

const (
	profile = "magic-test"
	version = platform.HelpVersion + " linux-x64\n"
	// The values are invented. The fields are from plans/bunny-cli-shapes.md.
	apps  = `[{"id": "a1", "name": "one", "status": "active"}, {"id": "a2", "name": "two", "status": "active"}]`
	zones = `[{"Id": 77, "Name": "one", "Region": "DE", "Password": "` + hunter + `"}]`
	// The text is invented too. We know only that a notice exists.
	notice = "A new version is available " + hunter + "\n"
)

// install returns a reader for a stand-in with these answers.
func install(t *testing.T, a answers) (Reader, string) {
	t.Helper()
	if a.Version == "" {
		a.Version = version
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	text, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "bunny")
	if err := errors.Join(os.WriteFile(filepath.Join(dir, answersFile), text, 0o600), os.Symlink(self, program)); err != nil {
		t.Fatal(err)
	}
	return Reader{Program: program, Profile: profile, Home: t.TempDir()}, dir
}

func calls(t *testing.T, dir string) (list []call) {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(dir, callsFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(text)) {
		var c call
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatal(err)
		}
		list = append(list, c)
	}
	return list
}

func command(t *testing.T, op platform.Op, profile string) platform.Command {
	t.Helper()
	c, err := platform.Spec{
		Profile: profile, Region: "DE", StorageRegion: "DE", StorageTier: "ssd",
		Image: platform.PublicRepository + ":v1@sha256:" + strings.Repeat("0123456789abcdef", 4),
	}.Command(op, platform.Resource{ID: "id1", Name: "name1", App: "app1"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLists(t *testing.T) {
	t.Setenv("BUNNYNET_API_KEY", hunter)
	t.Setenv("AWS_SECRET_ACCESS_KEY", hunter)
	for op, c := range map[platform.Op]struct {
		out  string
		want []platform.Resource
	}{
		platform.ListApps:  {apps, []platform.Resource{{ID: "a1", Name: "one"}, {ID: "a2", Name: "two"}}},
		platform.ListZones: {zones, []platform.Resource{{ID: "77", Name: "one"}}},
	} {
		r, dir := install(t, answers{Out: c.out})
		a, err := r.Run(t.Context(), command(t, op, profile))
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		if !slices.Equal(a.Resources, c.want) {
			t.Errorf("%s: %+v", op, a.Resources)
		}
		if a.Complete || a.Unknown == "" {
			t.Errorf("%s: the list counts as complete: %+v", op, a)
		}

		got := calls(t, dir)
		want := append(strings.Fields(string(op)), "--profile", profile, "--output", "json")
		if len(got) != 2 || !slices.Equal(got[0].Args, []string{"--version"}) || !slices.Equal(got[1].Args, want) {
			t.Fatalf("%s: wrong calls %+v", op, got)
		}
		for i, x := range got {
			if x.Files != 0 || x.Input != 0 {
				t.Errorf("the CLI sees %d files and %d bytes of input", x.Files, x.Input)
			}
			if _, err := os.Stat(x.Dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the folder of the call still exists: %v", err)
			}
			// The version needs no login.
			home := "HOME=" + r.Home
			if i == 0 {
				home = "HOME=" + x.Dir
			}
			slices.Sort(x.Env)
			x.Env = slices.DeleteFunc(x.Env, func(v string) bool { return strings.HasPrefix(v, "PWD=") })
			if !slices.Equal(x.Env, []string{home, "NO_COLOR=1", "PATH=/usr/bin:/bin"}) {
				t.Errorf("wrong environment %q", x.Env)
			}
		}
	}
}

// TestOnlyTwoCommands shows that all other commands never start the program, also
// not to ask for the version.
func TestOnlyTwoCommands(t *testing.T) {
	r, dir := install(t, answers{Out: apps})
	refused := func(name string, r Reader, c platform.Command) {
		t.Helper()
		if a, err := r.Run(t.Context(), c); err == nil || a.Resources != nil {
			t.Errorf("%s: %+v, %v", name, a, err)
		}
	}
	for _, op := range platform.Ops {
		if op != platform.ListApps && op != platform.ListZones {
			refused(string(op), r, command(t, op, profile))
		}
	}
	refused("no command", r, platform.Command{})
	refused("other profile", r, command(t, platform.ListApps, "default"))
	for name, change := range map[string]func(*Reader){
		"no profile":       func(r *Reader) { r.Profile = "" },
		"no home":          func(r *Reader) { r.Home = "" },
		"home is relative": func(r *Reader) { r.Home = "home" },
		"no program":       func(r *Reader) { r.Program = "" },
		"program by name":  func(r *Reader) { r.Program = "bunny" },
	} {
		bad := r
		change(&bad)
		refused(name, bad, command(t, platform.ListApps, profile))
	}
	if got := calls(t, dir); len(got) != 0 {
		t.Errorf("the program started: %+v", got)
	}
	r.Program = filepath.Join(t.TempDir(), "bunny")
	refused("missing program", r, command(t, platform.ListApps, profile))
}

// TestRefuses shows that a strange answer is an error, and never an empty list.
// No error shows the text of the CLI, and the runner can show each error.
func TestRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		answers
		want string
	}{
		"other version":     {answers{Version: "0.23.0 linux-x64\n", Out: apps}, "version"},
		"longer version":    {answers{Version: "0.25.11 linux-x64\n", Out: apps}, "version"},
		"notice, version":   {answers{Version: notice + version, Out: apps}, "version"},
		"exit code":         {answers{Out: apps, Err: hunter, Code: 7}, "code 7"},
		"notice in stdout":  {answers{Out: notice + apps}, "JSON"},
		"notice after":      {answers{Out: apps + "\n" + notice}, "JSON"},
		"nothing":           {answers{Err: notice}, "JSON"},
		"help":              {answers{Out: "bunny <command> [options]\n"}, "JSON"},
		"error object":      {answers{Out: `{"error": "` + hunter + `"}`}, "JSON"},
		"page":              {answers{Out: `{"items": ` + apps + `, "hasMore": true}`}, "JSON"},
		"zones":             {answers{Out: zones}, "fields"},
		"endless output":    {answers{Flood: "stdout"}, "too long"},
		"endless message":   {answers{Flood: "stderr"}, "too long"},
		"program continues": {answers{Out: apps, Orphan: true}, "did not end"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, dir := install(t, c.answers)
			r.grace = 200 * time.Millisecond
			a, err := r.Run(t.Context(), command(t, platform.ListApps, profile))
			if err == nil || !strings.Contains(err.Error(), c.want) || a.Resources != nil {
				t.Fatalf("%+v, %v", a, err)
			}
			if strings.Contains(err.Error(), hunter) || strings.Contains(err.Error(), dir) {
				t.Errorf("the error shows too much: %v", err)
			}
			if _, ok := errors.AsType[platform.Plain](err); !ok {
				t.Errorf("the runner hides the reason: %v", err)
			}
			if name == "other version" && len(calls(t, dir)) != 1 {
				t.Error("a different version gets the login")
			}
		})
	}
}

// TestNotice shows that a separate message does not damage the list, and that
// the answer mentions it without its text.
func TestNotice(t *testing.T) {
	r, _ := install(t, answers{Version: version + notice, Out: apps, Err: notice})
	a, err := r.Run(t.Context(), command(t, platform.ListApps, profile))
	if err != nil || len(a.Resources) != 2 {
		t.Fatalf("%+v, %v", a, err)
	}
	if a.Complete || !strings.Contains(a.Unknown, "message") || strings.Contains(a.Unknown, hunter) {
		t.Errorf("wrong doubt %q", a.Unknown)
	}
}

// TestTimeLimit shows that a stopped call also stops the children of the CLI.
func TestTimeLimit(t *testing.T) {
	r, dir := install(t, answers{Hang: true})
	r.limit = 2 * time.Second
	begin := time.Now()
	_, err := r.Run(t.Context(), command(t, platform.ListApps, profile))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(begin) > 20*time.Second {
		t.Fatalf("%v after %v", err, time.Since(begin))
	}
	text, err := os.ReadFile(filepath.Join(dir, "child"))
	if err != nil {
		t.Fatal(err)
	}
	var child int
	fmt.Sscan(string(text), &child)
	for range 100 {
		// A dead child without a parent can stay as a zombie for a moment.
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", child))
		if syscall.Kill(child, 0) != nil || err == nil && strings.Contains(string(stat), ") Z ") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("the child %d still runs", child)
}

// TestCause shows that a stop with a different reason is still a known stop.
func TestCause(t *testing.T) {
	r, _ := install(t, answers{Hang: true})
	ctx, cancel := context.WithTimeoutCause(t.Context(), time.Second, errors.New(hunter))
	defer cancel()
	if _, err := r.Run(ctx, command(t, platform.ListApps, profile)); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
}

func TestCancel(t *testing.T) {
	r, dir := install(t, answers{Out: apps})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.Run(ctx, command(t, platform.ListApps, profile)); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if got := calls(t, dir); len(got) != 0 {
		t.Errorf("the program started: %+v", got)
	}
}

// TestSession gives the lists to a run that is not a simulation. They count as
// seen, but they never permit a creation, because nobody knows if they are
// complete.
func TestSession(t *testing.T) {
	r, dir := install(t, answers{Out: `[{"id": "foreign-id-1", "name": "production", "status": "active"}]`, Err: notice})
	p := fake.New(time.Now())
	spec, err := p.Practical(plan.Sidecar)
	if err != nil {
		t.Fatal(err)
	}
	spec.Profile = profile
	folder := plan.Folder{Dir: t.TempDir(), Now: p.Now}
	s, err := folder.Start(spec, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	d := plan.Deps{CLI: r, Registry: p, Source: "Bunny CLI", Log: &log}
	// The same answer is wrong for the zones, and the reason must be visible.
	if err := s.Refresh(t.Context(), d); err == nil || !strings.Contains(err.Error(), "storage zones list: ") || !strings.Contains(err.Error(), "fields") {
		t.Errorf("wrong error %v", err)
	}
	run, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Inventories) != 1 {
		t.Fatalf("wrong lists %+v", run.Inventories)
	}
	if i := run.Inventories[0]; i.Kind != platform.App || i.Complete || i.Unknown == "" || len(i.Others) != 1 {
		t.Errorf("wrong list %+v", i)
	}
	zone, err := s.Plan(platform.Zone, "backup")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Begin(platform.Zone, zone, nil); err == nil || !strings.Contains(err.Error(), "nobody knows") {
		t.Errorf("wrong refusal %v", err)
	}
	text, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"production", "foreign-id-1", hunter, dir} {
		if strings.Contains(string(text)+log.String(), private) {
			t.Errorf("the run or the log has %q", private)
		}
	}
}
