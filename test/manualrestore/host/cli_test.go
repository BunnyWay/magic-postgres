package host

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
	if _, err := (Process{Program: "/bin/sh", Home: "/"}).Run(t.Context(), "relative", nil); err == nil {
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
