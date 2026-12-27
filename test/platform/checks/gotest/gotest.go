// Package gotest starts Go tests of this repository for a live test tool.
package gotest

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
)

// Run starts Go tests, and returns their output without the secret. out also
// gets each line, if it is not nil. id is the run that starts them. After an error or a signal,
// everything of this run in Docker goes.
func Run(ctx context.Context, repo, id, secret string, out io.Writer, count int, limit time.Duration, pkg, run string, env ...string) (string, error) {
	// A killed test does not remove its files.
	temp, err := os.MkdirTemp("", id+"-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	cmd := exec.CommandContext(ctx, "go", "test", fmt.Sprintf("-count=%d", count), "-v", "-timeout="+limit.String(), "-run="+run, pkg)
	cmd.Dir = repo
	cmd.Env = append(append(os.Environ(), env...), docker.RunVariable+"="+id, "TMPDIR="+temp)
	// The end of ctx stops the whole group, so no test uses the zone during its removal.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	reader, writer := io.Pipe()
	cmd.Stdout, cmd.Stderr = writer, writer
	var text strings.Builder
	text.WriteString("\n")
	done := make(chan error, 1)
	go func() {
		lines := bufio.NewScanner(reader)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			line := lines.Text()
			if secret != "" {
				line = strings.ReplaceAll(line, secret, "[removed]")
			}
			fmt.Fprintln(&text, line)
			if out != nil {
				fmt.Fprintln(out, line)
			}
		}
		reader.CloseWithError(lines.Err())
		done <- lines.Err()
	}()
	err = cmd.Run()
	writer.Close()
	err = cmp.Or(err, <-done)
	if err != nil {
		// The death of a test skips its own cleanup.
		err = errors.Join(fmt.Errorf("%s: %w", pkg, err), docker.RemoveRun(id))
	}
	return text.String(), err
}
