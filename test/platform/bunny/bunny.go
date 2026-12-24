// Package bunny reads lists from the real Bunny CLI. It is the only part of the
// runner that starts a program, and no command uses it yet.
//
// It knows two commands, both read-only. It never opens the login of the CLI,
// and no error has the text of the CLI: the list of zones has passwords.
package bunny

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// allowed has all commands that this package can start, except --version.
var allowed = []platform.Op{platform.ListApps, platform.ListZones}

const (
	callLimit = time.Minute
	// endGrace is how long the output can stay open after the end of the CLI.
	endGrace = 5 * time.Second
	// maxOutput and maxMessage are the limits for stdout and stderr, in bytes.
	maxOutput  = 8 << 20
	maxMessage = 64 << 10
)

// Reader implements platform.CLI for the two lists. All fields are necessary.
type Reader struct {
	// Program is the absolute path of the CLI. A computer can have more than one.
	Program string
	// Profile is the only profile that a person permits. The specification of the
	// run must have the same one.
	Profile string
	// Home is the absolute path of the home folder with the login of the CLI.
	Home string

	limit, grace time.Duration // for tests
}

// Run starts the CLI only for the exact arguments of an allowed list. The answer
// never counts as complete.
func (r Reader) Run(ctx context.Context, c platform.Command) (platform.Answer, error) {
	var none platform.Answer
	op := c.Op()
	want := append(strings.Fields(string(op)), "--profile", r.Profile, "--output", "json")
	switch {
	case !slices.Contains(allowed, op):
		return none, platform.Plain("this command is not in the list of permitted commands")
	case r.Profile == "" || !slices.Equal(c.Args(), want):
		return none, platform.Plain("the command does not have exactly the permitted profile and arguments")
	case !filepath.IsAbs(r.Program) || !filepath.IsAbs(r.Home):
		return none, platform.Plain("the program and the home folder need an absolute path")
	}
	ctx, cancel := context.WithTimeout(ctx, either(r.limit, callLimit))
	defer cancel()

	// The forms of the answers are only known for one version. This call gets no
	// login.
	version, _, err := r.start(ctx, "", "--version")
	if err != nil {
		return none, err
	}
	line, _, _ := strings.Cut(string(version), "\n") // An update notice can follow.
	if words := strings.Fields(line); len(words) != 2 || words[0] != platform.HelpVersion {
		return none, platform.Plain("the CLI does not have the version " + platform.HelpVersion)
	}

	stdout, message, err := r.start(ctx, r.Home, want...)
	if err != nil {
		return none, err
	}
	found, err := platform.ParseList(op, stdout)
	if err != nil {
		return none, err
	}
	unknown := "the CLI does not say if a page is missing"
	if message > 0 {
		// It is probably the update notice, but nobody recorded its text.
		unknown += fmt.Sprintf(", and it wrote a separate message of %d bytes", message)
	}
	return platform.Answer{Resources: found, Unknown: unknown}, nil
}

func either(v, normal time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return normal
}

// start runs the program without a shell and without input, in a new empty
// folder, so it finds no bunny.jsonc and no linked app. It gets only three
// variables, so it never sees an API key of the caller. Without a home, the empty
// folder is the home. message is the length of stderr.
func (r Reader) start(ctx context.Context, home string, args ...string) (stdout []byte, message int, _ error) {
	dir, err := os.MkdirTemp("", "bunny-read-")
	if err != nil {
		return nil, 0, platform.Plain("no temporary folder")
	}
	defer os.RemoveAll(dir)
	if home == "" {
		home = dir
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	out := &limited{max: maxOutput, stop: cancel}
	problem := &limited{max: maxMessage, stop: cancel}

	cmd := exec.CommandContext(ctx, r.Program, args...)
	cmd.Dir, cmd.Env = dir, []string{"HOME=" + home, "NO_COLOR=1", "PATH=/usr/bin:/bin"}
	cmd.Stdout, cmd.Stderr = out, problem
	cmd.WaitDelay = either(r.grace, endGrace)
	// The CLI has its own group, so a stop also reaches its children.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stop := func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Cancel = stop

	err = cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		stop() // A child still has the output open, so the group still exists.
	}
	if ctx.Err() != nil {
		if own, ok := errors.AsType[platform.Plain](context.Cause(ctx)); ok {
			return nil, 0, own
		}
		return nil, 0, ctx.Err()
	}
	if e, ok := errors.AsType[*exec.ExitError](err); ok {
		return nil, 0, platform.Plain(fmt.Sprintf("the CLI ended with the code %d. Its text is not shown", e.ExitCode()))
	}
	switch {
	case errors.Is(err, exec.ErrWaitDelay):
		return nil, 0, platform.Plain("the CLI did not end completely")
	case err != nil:
		return nil, 0, platform.Plain("the CLI did not start")
	}
	return out.text.Bytes(), problem.text.Len(), nil
}

// limited keeps an output, and stops the program if it is too long.
type limited struct {
	text bytes.Buffer
	max  int
	stop context.CancelCauseFunc
}

func (l *limited) Write(p []byte) (int, error) {
	if len(p) > l.max-l.text.Len() {
		err := platform.Plain("the output of the CLI is too long")
		l.stop(err)
		return 0, err
	}
	return l.text.Write(p)
}
