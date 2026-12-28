package base

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Runner starts each command of a run, and checks it first. All fields are necessary.
type Runner struct {
	CLI CLI
	// Dir is the folder of the run. Each command starts in a folder below it.
	Dir string
	// Permit is the question to the tool: can this command start now, in this folder below
	// Dir? The runner knows no command itself. Without Permit, nothing starts.
	Permit func(dir string, args []string) error
	// Log gets each command that starts, but never an output.
	Log func(string)

	secrets []string
}

// Fatal is an error that a new look cannot change.
type Fatal struct{ Err error }

func (f Fatal) Error() string { return f.Err.Error() }
func (f Fatal) Unwrap() error { return f.Err }

// Stop returns a Fatal. The text must have no secret.
func Stop(text string) error { return Fatal{errors.New(text)} }

// Hide adds secrets. From now on, no command can have them.
func (r *Runner) Hide(secrets ...string) { r.secrets = append(r.secrets, secrets...) }

// Leaks tells if a text has a secret.
func (r *Runner) Leaks(text string) bool {
	return slices.ContainsFunc(r.secrets, func(s string) bool { return strings.Contains(text, s) })
}

// admit has all checks before a command starts.
func (r *Runner) admit(ctx context.Context, dir string, args []string, shown string) error {
	if len(args) == 0 {
		return Stop("a command has a wrong value")
	}
	if r.Leaks(strings.Join(args, "\x00")) {
		return Stop("a secret must not be in a command")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.Permit == nil {
		return Stop("nobody permits the command")
	}
	if err := r.Permit(dir, args); err != nil {
		return err
	}
	r.Log("bunny " + shown)
	return nil
}

// Call starts a command in a folder below Dir, and waits for its end. shown is its form for
// the log. The caller looks at the code of the reply.
func (r *Runner) Call(ctx context.Context, dir string, limit time.Duration, args []string, shown string) (Reply, error) {
	if err := r.admit(ctx, dir, args, shown); err != nil {
		return Reply{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return r.CLI.Run(ctx, filepath.Join(r.Dir, dir), args)
}

// Change drops the output, because it can have secrets and proves nothing. The end of ctx
// does not cut a change that started: it could still have an effect later.
func (r *Runner) Change(ctx context.Context, dir string, limit time.Duration, args []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	reply, err := r.Call(context.WithoutCancel(ctx), dir, limit, args, strings.Join(args, " "))
	if err == nil && reply.Code != 0 {
		err = fmt.Errorf("%s: the CLI ended with the code %d. Its text is not shown", strings.Join(args[:min(2, len(args))], " "), reply.Code)
	}
	return err
}

// Start does not wait for the end of the command, and closes the channel then. out gets the
// output when it arrives, and only this output counts. The end of ctx stops the command.
func (r *Runner) Start(ctx context.Context, dir string, args []string, shown string, out io.Writer) (<-chan struct{}, error) {
	cli, ok := r.CLI.(Process)
	if !ok {
		return nil, Stop("a command with a live output needs a real program")
	}
	if err := r.admit(ctx, dir, args, shown); err != nil {
		return nil, err
	}
	cli.Out = out
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		cli.Run(ctx, filepath.Join(r.Dir, dir), args)
	}()
	return ended, nil
}

// Marks is the word of a tool in the lines around the output of a script. The CLI gives a
// terminal to the script, and its own code is only a second sign. So the script itself
// prints where its output starts, and its exit code.
type Marks string

// Begin is the line before the output.
func (m Marks) Begin() string { return "@" + string(m) + " begin" }

// Frame returns the script with its marks. An error of a command ends the script.
func (m Marks) Frame(script string) string {
	return fmt.Sprintf(`echo "%s"; (set -euo pipefail; %s); echo "@%s exit=$?"`, m.Begin(), script, m)
}

var exitCode = regexp.MustCompile(`^[0-9]{1,3}\z`)

// Read returns the output between the marks, and the exit code of the script. It is false
// without a proof of the end: the script can still run then.
func (m Marks) Read(reply Reply) (out, code string, ok bool) {
	out = strings.TrimRight(m.Partial(reply), "\n") // Without a begin, it is empty, and so has no end.
	last := strings.LastIndex(out, "\n") + 1
	code, ended := strings.CutPrefix(out[last:], "@"+string(m)+" exit=")
	if !ended || !exitCode.MatchString(code) || code == "0" && reply.Code != 0 {
		return "", "", false
	}
	return out[:last], code, true
}

// Partial returns the output after the first mark, also without a proof of the end. Only complete
// lines that are each a proof of their own count.
func (m Marks) Partial(reply Reply) string {
	_, out, _ := strings.Cut(strings.ReplaceAll(string(reply.Out), "\r", ""), m.Begin()+"\n")
	return out
}

// RandomHex returns n random bytes as text.
func RandomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
