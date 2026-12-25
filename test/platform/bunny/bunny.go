// Package bunny reads from the real Bunny CLI. It is the only part of the runner
// that starts a program, and no command uses it yet.
//
// All its commands are read-only. It never opens the login of the CLI, and no
// error has the text of the CLI: the list of zones has passwords, and an app has
// its environment.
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

// lists has the commands of Run, and exact those of Live and Absent. This package
// can start no other command, except --version.
var (
	lists = []platform.Op{platform.ListApps, platform.ListZones}
	exact = []platform.Op{platform.ShowApp, platform.GetApp, platform.ListVolumes, platform.ListEndpoints}
)

const (
	callLimit = time.Minute
	// endGrace is how long the output can stay open after the end of the CLI.
	endGrace = 5 * time.Second
	// maxOutput and maxMessage are the limits for stdout and stderr, in bytes.
	maxOutput  = 8 << 20
	maxMessage = 64 << 10
)

// Reader reads from one account. It implements platform.CLI only for the two
// lists of the account. All fields are necessary.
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
	if !slices.Contains(lists, c.Op()) {
		return none, notPermitted
	}
	out, err := r.read(ctx, c, "")
	if err != nil {
		return none, err
	}
	found, err := platform.ParseList(c.Op(), out.text)
	if err != nil {
		return none, err
	}
	unknown := "the CLI does not say if a page is missing"
	if out.message > 0 {
		// It is probably the update notice, but nobody recorded its text.
		unknown += fmt.Sprintf(", and it wrote a separate message of %d bytes", out.message)
	}
	return platform.Answer{Resources: found, Unknown: unknown}, nil
}

const notPermitted = platform.Plain("this command is not in the list of permitted commands")

// read starts the CLI only for the exact arguments of a permitted command. app is
// the ID of the only app that the command can name. After a normal end with an
// error, the output has the text and the code too.
func (r Reader) read(ctx context.Context, c platform.Command, app string) (output, error) {
	var none output
	op := c.Op()
	want := strings.Fields(string(op))
	switch {
	case slices.Contains(lists, op):
	case !slices.Contains(exact, op) || app == "":
		return none, notPermitted
	case op == platform.GetApp:
		want = append(want, "/mc/apps/"+app)
	default:
		want = append(want, "--id", app)
	}
	want = append(want, "--profile", r.Profile, "--output", "json")
	switch {
	case r.Profile == "" || !slices.Equal(c.Args(), want):
		return none, platform.Plain("the command does not have exactly the permitted profile and arguments")
	case !filepath.IsAbs(r.Program) || !filepath.IsAbs(r.Home):
		return none, platform.Plain("the program and the home folder need an absolute path")
	}
	ctx, cancel := context.WithTimeout(ctx, either(r.limit, callLimit))
	defer cancel()

	// The forms of the answers are only known for one version. This call gets no
	// login.
	version, err := r.start(ctx, "", "--version")
	if err != nil {
		return none, err
	}
	line, _, _ := strings.Cut(string(version.text), "\n") // An update notice can follow.
	if words := strings.Fields(line); len(words) != 2 || words[0] != platform.HelpVersion {
		return none, platform.Plain("the CLI does not have the version " + platform.HelpVersion)
	}

	return r.start(ctx, r.Home, want...)
}

// Live reads everything about the target, and proves that exactly it runs.
func (r Reader) Live(ctx context.Context, t platform.Target) (platform.Live, error) {
	if err := t.Check(); err != nil {
		return platform.Live{}, err
	}
	at := time.Now()
	var a platform.Answers
	for _, x := range []struct {
		op   platform.Op
		into *[]byte
	}{
		{platform.ShowApp, &a.Show}, {platform.ListVolumes, &a.Volumes},
		{platform.ListEndpoints, &a.Endpoints}, {platform.GetApp, &a.Get},
	} {
		out, err := r.about(ctx, x.op, t)
		if err != nil {
			return platform.Live{}, err
		}
		*x.into = out.text
	}
	found, err := t.Compare(a)
	if err != nil {
		return platform.Live{}, err
	}
	return platform.Live{Target: found, At: at}, nil
}

// Absent proves that the app of an earlier observation does not exist, and that no
// volume of it is left. A failed command is never a proof, with one exception: the
// exact read of the app must fail with "not found".
func (r Reader) Absent(ctx context.Context, l platform.Live) (platform.Absence, error) {
	at := time.Now()
	if err := l.Check(at); err != nil {
		return platform.Absence{}, err
	}
	apps, err := r.about(ctx, platform.ListApps, l.Target)
	if err != nil {
		return platform.Absence{}, err
	}
	get, err := r.about(ctx, platform.GetApp, l.Target)
	if err != nil && get.code != platform.NotFoundCode {
		return platform.Absence{}, err
	}
	volumes, err := r.about(ctx, platform.ListVolumes, l.Target)
	if err != nil {
		return platform.Absence{}, err
	}
	remains := platform.Remains{Apps: apps.text, Volumes: volumes.text, Get: get.text, Code: get.code}
	if err := l.Absent(remains, at); err != nil {
		return platform.Absence{}, err
	}
	return platform.Absence{Live: l, At: at}, nil
}

// about runs one command for the app of the target. Its error names the command.
func (r Reader) about(ctx context.Context, op platform.Op, t platform.Target) (output, error) {
	c, err := platform.Spec{Profile: t.Profile}.Command(op, platform.Resource{ID: t.App, App: t.App})
	if err != nil {
		return output{}, err
	}
	out, err := r.read(ctx, c, t.App)
	if err != nil {
		err = fmt.Errorf("%s: %w", op, err)
	}
	return out, err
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
// folder is the home.
func (r Reader) start(ctx context.Context, home string, args ...string) (output, error) {
	var none output
	dir, err := os.MkdirTemp("", "bunny-read-")
	if err != nil {
		return none, platform.Plain("no temporary folder")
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
			return none, own
		}
		return none, ctx.Err()
	}
	if e, ok := errors.AsType[*exec.ExitError](err); ok {
		return output{out.text.Bytes(), problem.text.Len(), e.ExitCode()},
			platform.Plain(fmt.Sprintf("the CLI ended with the code %d. Its text is not shown", e.ExitCode()))
	}
	switch {
	case errors.Is(err, exec.ErrWaitDelay):
		return none, platform.Plain("the CLI did not end completely")
	case err != nil:
		return none, platform.Plain("the CLI did not start")
	}
	return output{text: out.text.Bytes(), message: problem.text.Len()}, nil
}

// output is what a program wrote to stdout, and the length of stderr.
type output struct {
	text    []byte
	message int
	code    int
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
