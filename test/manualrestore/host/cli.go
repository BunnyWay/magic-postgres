package host

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Reply is the normal end of a command. Out can have secrets.
type Reply struct {
	Out  []byte
	Code int
}

// CLI starts the Bunny CLI in a folder. An error means that nobody knows what the
// command did. It never has text of the CLI.
type CLI interface {
	Run(ctx context.Context, dir string, args []string) (Reply, error)
}

// Process starts a real program, without a shell and without input.
type Process struct {
	// Program and Home are absolute paths. Home has the login of the CLI.
	Program, Home string
	// Out gets the output when it arrives. The reply is then empty.
	Out io.Writer
}

const maxOutput = 8 << 20

// Run gives only three variables to the program, so it sees no API key of the
// caller. It drops stderr.
func (p Process) Run(ctx context.Context, dir string, args []string) (Reply, error) {
	if !filepath.IsAbs(p.Program) || !filepath.IsAbs(p.Home) || !filepath.IsAbs(dir) {
		return Reply{}, platform.Plain("the program and its folders need absolute paths")
	}
	var out capped
	cmd := exec.CommandContext(ctx, p.Program, args...)
	cmd.Dir, cmd.Env = dir, []string{"HOME=" + p.Home, "NO_COLOR=1", "PATH=/usr/bin:/bin"}
	cmd.Stdout, cmd.WaitDelay = &out, 5*time.Second
	if p.Out != nil {
		cmd.Stdout = p.Out
	}
	// Ctrl-C reaches only the driver, so it cannot cut a creation. A time limit
	// stops the whole group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	err := cmd.Run()
	if ctx.Err() != nil {
		return Reply{}, ctx.Err()
	}
	if e, ok := errors.AsType[*exec.ExitError](err); ok && e.Exited() && !out.full {
		return Reply{out.text.Bytes(), e.ExitCode()}, nil
	}
	if err != nil || out.full {
		return Reply{}, platform.Plain("the CLI did not start, or did not end normally")
	}
	return Reply{Out: out.text.Bytes()}, nil
}

// capped has no embedded buffer: io.Copy would use its ReadFrom, without the limit.
type capped struct {
	text bytes.Buffer
	full bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.text.Len()+len(p) > maxOutput {
		c.full = true
		return 0, errors.New("too long")
	}
	return c.text.Write(p)
}
