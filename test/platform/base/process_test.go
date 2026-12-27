package base

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestProcess uses the shell of this computer in place of the CLI.
func TestProcess(t *testing.T) {
	t.Setenv("BUNNYNET_API_KEY", "hunter2")
	t.Setenv("BUNNYNET_API_URL", "https://evil.example")
	dir := t.TempDir()
	sh := func(ctx context.Context, script string) (Reply, error) {
		return Process{Program: "/bin/sh", Home: "/nowhere"}.Run(ctx, dir, []string{"-c", script, "$(id)", "a b;c"})
	}

	r, err := sh(t.Context(), `echo "$0|$1|$HOME|$BUNNYNET_API_KEY|$BUNNYNET_API_URL"; pwd; cat; echo hunter2 >&2; exit 3`)
	if want := "$(id)|a b;c|/nowhere||\n" + dir + "\n"; err != nil || r.Code != 3 || string(r.Out) != want {
		t.Errorf("%q, %d, %v", r.Out, r.Code, err)
	}
	for name, script := range map[string]string{
		"signal":   "echo hunter2; kill -9 $$",
		"too long": "echo hunter2; exec head -c 9000000 /dev/zero",
	} {
		if r, err := sh(t.Context(), script); err == nil || len(r.Out) > 0 || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %d bytes, %v", name, len(r.Out), err)
		}
	}
	for _, p := range []Process{{Program: "sh", Home: "/"}, {Program: "/bin/sh", Home: "x"}, {Program: "/nowhere/bunny", Home: "/"}} {
		if _, err := p.Run(t.Context(), dir, nil); err == nil {
			t.Errorf("%+v started", p)
		}
	}
	if _, err := (Process{Program: "/bin/sh", Home: "/"}).Run(t.Context(), ".", nil); err == nil {
		t.Error("a relative folder")
	}

	// The end of the context also ends a child of the program. It ends only when the
	// child runs.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pid := 0
	go func() {
		defer cancel()
		for end := time.Now().Add(20 * time.Second); pid == 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			text, _ := os.ReadFile(filepath.Join(dir, "pid"))
			pid, _ = strconv.Atoi(strings.TrimSpace(string(text)))
		}
	}()
	begin := time.Now()
	_, err = sh(ctx, "sleep 60 & echo $! >pid.new; mv pid.new pid; wait")
	if !errors.Is(err, context.Canceled) || time.Since(begin) > 40*time.Second {
		t.Errorf("%v after %v", err, time.Since(begin))
	}
	for end := time.Now().Add(20 * time.Second); pid > 0 && !dead(pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the child still runs")
		}
	}
	if pid <= 0 {
		t.Error("no child started")
	}
}

// dead is also true for a process that only waits for its parent.
func dead(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return true
	}
	text, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err == nil && strings.Contains(string(text), ") Z ")
}

// TestLongScript uses a stand-in with the rules of the CLI 0.25.1: 1024 bytes for a
// command with its marks, and no control character. A real bash runs the commands.
func TestLongScript(t *testing.T) {
	dir := t.TempDir()
	bunny := filepath.Join(dir, "bunny")
	if err := os.WriteFile(bunny, []byte(`#!/bin/bash
while [ "$1" != -- ]; do shift; done; shift
[ $(($(printf ' %q' "$@" | wc -c) + 76)) -le 1024 ] && [[ "$3" != *[[:cntrl:]]* ]] || { echo refused; exit 1; }
echo . >>"$HOME/calls"; n=$(wc -l <"$HOME/calls")
[ ! -e "$HOME/fail-$n" ] || { echo noise; exit 1; }
[ ! -e "$HOME/lose-$n" ] || exit 0
[ ! -e "$HOME/hang-$n" ] || { mv "$HOME/hang-$n" "$HOME/hangs"; exec sleep 60; }
exec "${@//\/tmp\//$HOME/}"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	cli := Process{Program: bunny, Home: dir}
	console := func(script string) []string {
		return []string{"apps", "console", "--id", "a", "--", "bash", "-c", script}
	}
	run := func(script string, marks ...string) (Reply, error, int) {
		files, _ := filepath.Glob(filepath.Join(dir, "*-*"))
		for _, f := range append(files, filepath.Join(dir, "calls")) {
			os.Remove(f)
		}
		for _, mark := range marks {
			os.WriteFile(filepath.Join(dir, mark), nil, 0o600)
		}
		r, err := cli.Run(t.Context(), dir, console(script))
		calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return r, err, len(calls) / 2
	}
	noise := strings.Builder{} // It must not become short with gzip.
	for i := range 60 {
		noise.WriteString(RandomHex(16) + strconv.Itoa(i))
	}
	long := "x='" + noise.String() + "'\nprintf '%s|%s' \"${#x}\" 'a\"b$HOME'; exit 7"
	want := strconv.Itoa(noise.Len()) + `|a"b$HOME`

	r, err, calls := run(long)
	if err != nil || r.Code != 7 || string(r.Out) != want || calls < 3 {
		t.Errorf("%q, %d, %v, %d calls", r.Out, r.Code, err, calls)
	}
	if r, err, calls := run("echo short"); err != nil || string(r.Out) != "short\n" || calls != 1 {
		t.Errorf("a short script: %q, %v, %d calls", r.Out, err, calls)
	}
	if r, err, _ := run(strings.ReplaceAll(long, "\n", "; ")); err != nil || string(r.Out) != want {
		t.Errorf("a long script in one line: %q, %v", r.Out, err)
	}
	if r, err, _ := run("echo a\necho b\n"); err != nil || string(r.Out) != "a\nb\n" {
		t.Errorf("two lines: %q, %v", r.Out, err)
	}
	if r, err, _ := run(long, "fail-1", "fail-2"); err != nil || string(r.Out) != want {
		t.Errorf("a part needs three tries: %q, %v", r.Out, err)
	}
	if r, err, calls := run(long, "fail-2", "fail-3", "fail-4"); err == nil || len(r.Out) > 0 || calls != 4 {
		t.Errorf("a part never arrives: %q, %v, %d calls", r.Out, err, calls)
	}
	if r, err, _ := run(long, "lose-1"); err != nil || r.Code == 0 || r.Code == 7 || len(r.Out) > 0 {
		t.Errorf("a part is lost: %q, %d, %v", r.Out, r.Code, err)
	}
	var live strings.Builder
	cli.Out = &live
	if _, err, _ := run(long, "fail-1"); err != nil || live.String() != want {
		t.Errorf("the live output also has the parts: %q, %v", live.String(), err)
	}
	// The run ends during the second part.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	os.Remove(filepath.Join(dir, "calls"))
	os.WriteFile(filepath.Join(dir, "hang-2"), nil, 0o600)
	go func() {
		defer cancel()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, "hangs")); err == nil {
				return
			}
		}
	}()
	_, err = cli.Run(ctx, dir, console(long))
	if calls, _ := os.ReadFile(filepath.Join(dir, "calls")); !errors.Is(err, context.Canceled) || len(calls) != 4 {
		t.Errorf("the end of the run during a part: %v, %q", err, calls)
	}
}
