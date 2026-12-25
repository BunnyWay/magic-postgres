package backup

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// Tool runs the backup tool. It is the only place that starts it.
type Tool struct {
	// Config is the file with the options and the secrets.
	Config string
	// Command prepares a program that runs as the user of Postgres, without our
	// settings in its environment.
	Command func(ctx context.Context, name string, args ...string) *exec.Cmd
}

// Run returns the complete answer. If the context ends, the tool can end
// cleanly, so that it leaves no process.
func (t Tool) Run(ctx context.Context, args ...string) Output {
	cmd := t.Command(ctx, "pgbackrest", Args(t.Config, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	o := Output{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	var ended *exec.ExitError
	switch {
	case errors.As(err, &ended):
		o.Exit = ended.ExitCode()
	case err != nil:
		o.Exit = -1
	}
	return o
}

// answerTimeout is how long the tool tries one question again. The tool itself
// has a longer limit, and the log would then say nothing for minutes.
const answerTimeout = "--io-timeout=15"

// inspect asks the tool what the repository has. It changes nothing.
func (t Tool) inspect(ctx context.Context, want Want) Repository {
	info := t.Run(ctx, "info", "--output=json", answerTimeout)
	files := t.Run(ctx, "repo-ls", "--recurse", "--output=json", answerTimeout)
	return Inspect(info, "", files, want)
}

// verify downloads backups, and compares each file with its checksum. Without a
// label, it reads the complete repository. It changes nothing.
func (t Tool) verify(ctx context.Context, label string) Output {
	args := []string{"verify", "--output=text", "--verbose"}
	if label != "" {
		args = append(args, "--set="+label)
	}
	return t.Run(ctx, args...)
}
