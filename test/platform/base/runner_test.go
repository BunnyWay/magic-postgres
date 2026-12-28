package base

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// program is a CLI in memory.
type program func(ctx context.Context, dir string, args []string) (Reply, error)

func (p program) Run(ctx context.Context, dir string, args []string) (Reply, error) {
	return p(ctx, dir, args)
}

// TestChecks gives each command to all three ways to start one.
func TestChecks(t *testing.T) {
	over, cancel := context.WithCancel(t.Context())
	cancel()
	refusal := errors.New("not now")
	good := []string{"-c", "echo started >>../started"}
	for _, c := range []struct {
		name  string
		ctx   context.Context
		args  []string
		alter func(*Runner)
		want  string
		final bool
	}{
		{name: "good", ctx: t.Context(), args: good},
		{name: "no arguments", ctx: t.Context(), want: "a wrong value", final: true},
		{name: "secret", ctx: t.Context(), args: append(slices.Clone(good), "x=hunter2"), want: "a secret must not be in a command", final: true},
		{name: "end of the run", ctx: over, args: good, want: context.Canceled.Error()},
		{name: "nobody to ask", ctx: t.Context(), args: good, alter: func(r *Runner) { r.Permit = nil }, want: "nobody permits", final: true},
		{name: "not permitted", ctx: t.Context(), args: good, alter: func(r *Runner) { r.Permit = func(string, []string) error { return refusal } }, want: "not now"},
	} {
		for way, start := range map[string]func(*Runner) error{
			"Call": func(r *Runner) error {
				_, err := r.Call(c.ctx, "empty", time.Minute, c.args, "shown")
				return err
			},
			"Change": func(r *Runner) error { return r.Change(c.ctx, "empty", time.Minute, c.args) },
			"Start": func(r *Runner) error {
				ended, err := r.Start(c.ctx, "empty", c.args, "shown", &strings.Builder{})
				if err == nil {
					<-ended
				}
				return err
			},
		} {
			t.Run(c.name+"/"+way, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.Mkdir(filepath.Join(dir, "empty"), 0o700); err != nil {
					t.Fatal(err)
				}
				var asked, log []string
				r := &Runner{CLI: Process{Program: "/bin/sh", Home: dir}, Dir: dir, Log: func(s string) { log = append(log, s) },
					Permit: func(in string, args []string) error {
						asked = append([]string{in}, args...)
						return nil
					}}
				r.Hide("other", "hunter2")
				if c.alter != nil {
					c.alter(r)
				}
				err := start(r)
				text, _ := os.ReadFile(filepath.Join(dir, "started"))
				if c.want == "" {
					if err != nil || string(text) != "started\n" || len(log) != 1 || !slices.Equal(asked, append([]string{"empty"}, c.args...)) {
						t.Errorf("%v, %q, log %q, asked %q", err, text, log, asked)
					}
					return
				}
				_, final := errors.AsType[Fatal](err)
				if err == nil || !strings.Contains(err.Error(), c.want) || final != c.final || len(text) > 0 || len(log) > 0 {
					t.Errorf("%v, final %v, %q, log %q", err, final, text, log)
				}
			})
		}
	}
}

func TestLimits(t *testing.T) {
	type key struct{}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, 1))
	defer cancel()
	var left time.Duration
	var during error
	r := &Runner{Dir: "/run", Permit: func(string, []string) error { return nil }, Log: func(string) {},
		CLI: program(func(ctx context.Context, dir string, args []string) (Reply, error) {
			cancel() // The run ends while the command works.
			end, _ := ctx.Deadline()
			left, during = time.Until(end), ctx.Err()
			if dir != "/run/empty" {
				t.Errorf("the folder is %s", dir)
			}
			return Reply{Out: []byte("password=hunter2"), Code: 7}, nil
		})}
	err := r.Change(ctx, "empty", time.Hour, []string{"apps", "delete", "--id", "a"})
	if during != nil || left < 59*time.Minute || left > time.Hour {
		t.Errorf("a change: %v, limit %v", during, left)
	}
	if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "apps delete: the CLI ended with the code 7") {
		t.Errorf("a change that failed: %v", err)
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	reply, err := r.Call(ctx, "empty", time.Minute, []string{"--version"}, "")
	if !errors.Is(during, context.Canceled) || left < 59*time.Second || left > time.Minute {
		t.Errorf("a look: %v, limit %v", during, left)
	}
	if err != nil || reply.Code != 7 {
		t.Errorf("the caller does not get the code: %+v, %v", reply, err)
	}
}

// TestStart has the live output of a command, and its end with the run.
func TestStart(t *testing.T) {
	r := &Runner{Dir: "/", Permit: func(string, []string) error { return nil }, Log: func(string) {}}
	r.CLI = program(func(context.Context, string, []string) (Reply, error) { return Reply{}, nil })
	if _, err := r.Start(t.Context(), "", []string{"x"}, "", nil); err == nil {
		t.Error("a CLI in memory has no live output")
	}
	r.CLI = Process{Program: "/bin/sh", Home: "/"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := make(first, 1)
	ended, err := r.Start(ctx, "", []string{"-c", "echo now; exec sleep 60"}, "", out)
	if err != nil {
		t.Fatal(err)
	}
	limit := time.After(20 * time.Second)
	select {
	case text := <-out:
		if text != "now\n" {
			t.Errorf("%q", text)
		}
	case <-limit:
		t.Fatal("no live output")
	}
	cancel()
	select {
	case <-ended:
	case <-limit:
		t.Error("the command still runs")
	}
}

type first chan string

func (f first) Write(p []byte) (int, error) {
	f <- string(p)
	return len(p), nil
}

func TestMarks(t *testing.T) {
	const m = Marks("tool")
	for script, want := range map[string][2]string{
		"echo a; echo b":        {"a\nb\n", "0"},
		"echo a; false; echo b": {"a\n", "1"},
		"false | true; echo b":  {"", "1"},
		`echo "$NOT_SET"`:       {"", "1"},
		"echo a; exit 42":       {"a\n", "42"},
	} {
		out, _ := exec.CommandContext(t.Context(), "/bin/bash", "-c", m.Frame(script)).Output()
		// A terminal adds \r, and the CLI can have lines before the marks.
		text := "hello\r\n" + strings.ReplaceAll(string(out), "\n", "\r\n") + "\r\n"
		if out, code, ok := m.Read(Reply{Out: []byte(text)}); !ok || out != want[0] || code != want[1] {
			t.Errorf("%s: %q, %q, %v", script, out, code, ok)
		}
	}
	const begin = "@tool begin\n"
	if out, code, ok := m.Read(Reply{Out: []byte(begin + "a\n@tool exit=5\n"), Code: 1}); !ok || out != "a\n" || code != "5" {
		t.Errorf("both codes are errors: %q, %q, %v", out, code, ok)
	}
	for name, r := range map[string]Reply{
		"no begin":              {Out: []byte("a\n@tool exit=0\n")},
		"no end":                {Out: []byte(begin + "a\n")},
		"end is not the last":   {Out: []byte(begin + "@tool exit=0\na\n")},
		"end inside a line":     {Out: []byte(begin + "a @tool exit=0\n")},
		"marks of another tool": {Out: []byte("@other begin\na\n@other exit=0\n")},
		"end of another tool":   {Out: []byte(begin + "a\n@other exit=0\n")},
		"no number":             {Out: []byte(begin + "a\n@tool exit=x\n")},
		"only a number":         {Out: []byte(begin + "a\n7\n")},
		"cut number":            {Out: []byte(begin + "a\n@tool exit=\n")},
		"code of the CLI":       {Out: []byte(begin + "a\n@tool exit=0\n"), Code: 1},
		"empty":                 {},
	} {
		if out, code, ok := m.Read(r); ok || out != "" || code != "" {
			t.Errorf("%s: %q, %q, %v", name, out, code, ok)
		}
	}
	// Without an end, the lines before the cut still count, but never the ones before the begin.
	for text, want := range map[string]string{"x=1\r\n" + begin + "a=1\r\nb=": "a=1\nb=", "a=1\n": "", "": ""} {
		if out := m.Partial(Reply{Out: []byte(text)}); out != want {
			t.Errorf("%q: %q", text, out)
		}
	}
}
