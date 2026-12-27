package bunny

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

func answer(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "testdata", "answers", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func target() platform.Target {
	return platform.Target{
		Profile: profile, App: "app1", Name: "run-db", Region: "DE",
		Containers: []platform.TargetContainer{{
			Name: "db", Image: platform.PublicRepository + ":v1@sha256:" + strings.Repeat("0123456789abcdef", 4), Registry: "1249",
		}},
		Volume: platform.TargetVolume{Name: "postgres-data", GB: 1},
	}
}

func seen() platform.Live {
	l := platform.Live{Target: target(), At: time.Now().Add(-time.Hour)}
	l.Volume.ID, l.Pod = "volume1", "pod-1"
	return l
}

func running(t *testing.T) map[string]reply {
	return map[string]reply{
		"apps show": {Out: answer(t, "show")}, "apps volumes": {Out: answer(t, "volumes")},
		"apps endpoints": {Out: answer(t, "endpoints")}, "api GET": {Out: answer(t, "get")},
	}
}

func removed(t *testing.T) map[string]reply {
	return map[string]reply{
		"apps list": {Out: answer(t, "apps")}, "apps volumes": {Out: "[]\n"},
		"api GET": {Out: answer(t, "missing"), Code: 1},
	}
}

// commands returns all calls without the version, and checks that each one asks
// for the version first.
func commands(t *testing.T, dir string) (list []string) {
	t.Helper()
	for i, c := range calls(t, dir) {
		line := strings.Join(c.Args, " ")
		if (line == "--version") != (i%2 == 0) {
			t.Fatalf("wrong order: call %d is %q", i, line)
		}
		if i%2 == 1 {
			list = append(list, line)
		}
	}
	return list
}

const options = " --profile " + profile + " --output json"

// quiet checks that a text has nothing from an answer except the target.
func quiet(t *testing.T, name, text string) {
	t.Helper()
	for _, private := range []string{hunter, "PASSWORD", "production", "foreign", "192.0.2"} {
		if strings.Contains(text, private) {
			t.Errorf("%s: %q is visible: %s", name, private, text)
		}
	}
}

func TestLive(t *testing.T) {
	r, dir := install(t, answers{Each: running(t), Err: notice})
	l, err := r.Live(t.Context(), target())
	if err != nil || l.Volume.ID != "volume1" || l.Pod != "pod-1" || l.Check(time.Now()) != nil {
		t.Fatalf("%+v, %v", l, err)
	}
	text, _ := json.Marshal(l)
	quiet(t, "record", string(text))
	want := []string{"apps show --id app1", "apps volumes list --id app1", "apps endpoints list --id app1", "api GET /mc/apps/app1"}
	for i := range want {
		want[i] += options
	}
	if got := commands(t, dir); !slices.Equal(got, want) {
		t.Errorf("wrong commands %q", got)
	}
}

func TestAbsent(t *testing.T) {
	r, dir := install(t, answers{Each: removed(t), Err: notice})
	a, err := r.Absent(t.Context(), seen())
	if err != nil || a.Live.App != "app1" || a.At.IsZero() {
		t.Fatalf("%+v, %v", a, err)
	}
	text, _ := json.Marshal(a)
	quiet(t, "record", string(text))
	want := []string{"apps list" + options, "api GET /mc/apps/app1" + options, "apps volumes list --id app1" + options}
	if got := commands(t, dir); !slices.Equal(got, want) {
		t.Errorf("wrong commands %q", got)
	}
}

// TestFailedReads shows that each failed or wrong command stops the proof. Only
// the exact read can end with a code, and only with 1 and the known text.
func TestFailedReads(t *testing.T) {
	missing := answer(t, "missing")
	for name, c := range map[string]struct {
		absent  bool
		command string
		reply
		want string
	}{
		"live, show fails":        {false, "apps show", reply{missing, 1}, "apps show: the CLI ended with the code 1"},
		"live, volumes fail":      {false, "apps volumes", reply{"[]", 1}, "apps volumes list: the CLI ended with the code 1"},
		"live, endpoints fail":    {false, "apps endpoints", reply{"[]", 2}, "apps endpoints list: the CLI ended with the code 2"},
		"live, no control":        {false, "api GET", reply{missing, 1}, "api GET: the CLI ended with the code 1"},
		"live, other app":         {false, "apps show", reply{answer(t, "apps"), 0}, "known form"},
		"absent, list fails":      {true, "apps list", reply{"[]", 1}, "apps list: the CLI ended with the code 1"},
		"absent, volumes fail":    {true, "apps volumes", reply{"[]", 1}, "apps volumes list: the CLI ended with the code 1"},
		"absent, volumes missing": {true, "apps volumes", reply{missing, 1}, "apps volumes list: the CLI ended with the code 1"},
		"absent, volume exists":   {true, "apps volumes", reply{answer(t, "volumes"), 0}, "volume of the run still exists"},
		"absent, app exists":      {true, "api GET", reply{answer(t, "get"), 0}, "the exact app still exists"},
		"absent, other code":      {true, "api GET", reply{missing, 2}, "api GET: the CLI ended with the code 2"},
		"absent, no login":        {true, "api GET", reply{`{"error": "` + hunter + `", "status": 401}`, 1}, "no proof that it is gone"},
		"absent, help":            {true, "api GET", reply{"bunny <command>\n", 0}, "the exact app still exists"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			each := running(t)
			if c.absent {
				each = removed(t)
			}
			each = maps.Clone(each)
			each[c.command] = c.reply
			r, dir := install(t, answers{Each: each, Err: hunter})
			var err error
			var app string
			if c.absent {
				var a platform.Absence
				a, err = r.Absent(t.Context(), seen())
				app = a.Live.App
			} else {
				var l platform.Live
				l, err = r.Live(t.Context(), target())
				app = l.App
			}
			if err == nil || !strings.Contains(err.Error(), c.want) || app != "" {
				t.Fatalf("app %q, %v", app, err)
			}
			quiet(t, name, err.Error())
			if strings.Contains(err.Error(), dir) {
				t.Errorf("the error shows the folder: %v", err)
			}
		})
	}
}

// TestObserveStartsNothing shows that a wrong target or profile never starts the
// CLI, that Run still has only two commands, and that no change is possible.
func TestObserveStartsNothing(t *testing.T) {
	r, dir := install(t, answers{Each: running(t)})
	bad := target()
	bad.App = "app1/volumes"
	if _, err := r.Live(t.Context(), bad); err == nil {
		t.Error("a path is an app")
	}
	if _, err := r.Absent(t.Context(), platform.Live{Target: target(), At: time.Now()}); err == nil {
		t.Error("a cleanup has a proof without an observation")
	}
	foreign := r
	foreign.Profile = "default"
	if _, err := foreign.Live(t.Context(), target()); err == nil {
		t.Error("a different profile is permitted")
	}
	if _, err := foreign.Absent(t.Context(), seen()); err == nil {
		t.Error("a different profile is permitted")
	}
	for _, op := range exact {
		if _, err := r.Run(t.Context(), command(t, op, profile)); !errors.Is(err, notPermitted) {
			t.Errorf("Run accepts %s: %v", op, err)
		}
		// The fixture of command has different IDs.
		if _, err := r.read(t.Context(), command(t, op, profile), "foreign"); err == nil {
			t.Errorf("%s reads a different app", op)
		}
		if _, err := r.read(t.Context(), command(t, op, profile), ""); err == nil {
			t.Errorf("%s reads without an app", op)
		}
	}
	for _, op := range platform.Ops {
		if slices.Contains(lists, op) || slices.Contains(exact, op) {
			continue
		}
		if _, err := r.read(t.Context(), command(t, op, profile), "id1"); !errors.Is(err, notPermitted) {
			t.Errorf("%s is permitted: %v", op, err)
		}
	}
	if got := calls(t, dir); len(got) != 0 {
		t.Errorf("the program started: %+v", got)
	}
}
