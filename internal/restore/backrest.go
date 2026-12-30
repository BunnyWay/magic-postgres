package restore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Backrest is the Tool with pgBackRest 2.60.2. It writes a backup into a folder,
// and gives Postgres the command that reads the change files.
type Backrest struct {
	// Config is the file with the options and the key of the source. Postgres
	// reads it too, during the replay.
	Config, Stanza string
	// Command prepares a program that runs as the user of Postgres, without our
	// settings in its environment.
	Command func(ctx context.Context, name string, args ...string) *exec.Cmd
	// Every is the time between two looks at the progress. Zero means 10 seconds.
	Every time.Duration
}

// mapped is a text that each good restore can have. The image does not have each
// user and each group of the old computer.
var mapped = regexp.MustCompile(`^WARN: unknown (user|group)( '[^']*')? in backup manifest mapped to (current (user|group)|'[^']*')$`)

const (
	// walFolder is the only link that a restore accepts.
	walFolder = "pg_wal"
	// linkedWAL is the text for this link. The tool writes a normal directory. The
	// text is good one time, and only if the details of the backup have the link.
	linkedWAL = "WARN: contents of directory link '" + walFolder + "' will be restored in a directory at the same location"
)

// Restore writes the backup of the plan. The tool can end with 0 after a warning
// about damaged data, so each text that is not known is an error.
func (b Backrest) Restore(ctx context.Context, p Plan, folder string, report func(done, total int64)) error {
	args := append([]string{"--config=" + b.Config, "--stanza=" + b.Stanza, "--log-level-console=off", "--log-level-stderr=warn"}, p.ToolArgs(folder)...)
	cmd := b.Command(ctx, "pgbackrest", args...)
	text := said{linkedWAL: p.LinkedWAL}
	cmd.Stderr = &text

	done := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		tick := time.NewTicker(or(b.Every, 10*time.Second))
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				report(written(folder), p.Size)
			}
		}
	}()
	err := runGroup(cmd)
	close(done)
	<-watched

	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return because(ReasonTool, "", fmt.Errorf("%w\n%s", err, text.unknown))
	}
	if text.end(); text.unknown != "" {
		return because(ReasonTool, "the backup tool gave a warning", errors.New(text.unknown))
	}
	report(p.Size, p.Size)
	return nil
}

// said reads the text of the tool, and keeps the first part that is not
// harmless.
type said struct {
	// linkedWAL permits the text about pg_wal, until it arrives.
	linkedWAL bool

	rest    []byte
	unknown string
}

func (s *said) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' {
			s.end()
		} else if len(s.rest) < maxLine {
			s.rest = append(s.rest, b)
		}
	}
	return len(p), nil
}

func (s *said) end() {
	line := bytes.TrimRight(s.rest, " \r")
	switch {
	case s.linkedWAL && string(line) == linkedWAL:
		s.linkedWAL = false
	case len(line) > 0 && !mapped.Match(line) && len(s.unknown) < maxLine:
		s.unknown += string(line) + "\n"
	}
	s.rest = s.rest[:0]
}

// runGroup runs a program, and returns when it and all its children ended.
func runGroup(cmd *exec.Cmd) error {
	ownGroup(cmd)
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	err := cmd.Wait()
	return errors.Join(err, endGroup(cmd.Process.Pid))
}

// ownGroup makes it possible to stop a program together with its children.
func ownGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// endGroup stops the rest of a group. The first process of it already ended.
func endGroup(group int) error {
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if err := syscall.Kill(-group, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("a process does not end")
		}
	}
}

// written is the size of all files in a folder. Files can come and go.
func written(folder string) (sum int64) {
	_ = filepath.WalkDir(folder, func(_ string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return nil
		}
		if info, err := e.Info(); err == nil {
			sum += info.Size()
		}
		return nil
	})
	return sum
}

func or(d, other time.Duration) time.Duration {
	if d == 0 {
		return other
	}
	return d
}

// fetch is the restore_command of Postgres. The one that the tool writes is
// dangerous: Postgres reads each exit code from 1 to 125 as "there are no more
// changes", and then opens the database. The tool gives such a code too if S3
// does not answer.
//
// Only 1 means that S3 has no such file. After any other code, the command tries
// again, and then gives 255. This stops Postgres. A try can take longer than
// the patience, so there is always one.
func (b Backrest) fetch(folder string, patience time.Duration) string {
	args := []string{"--config=" + b.Config, "--stanza=" + b.Stanza, "--pg1-path=" + folder,
		// Without a process in the background, nothing stays after Postgres ends.
		"--no-archive-async"}
	for i, a := range args {
		args[i] = shell(a)
	}
	return fmt.Sprintf(`end=$(($(date +%%%%s)+%d)); while :; do pgbackrest %s archive-get %%f "%%p"; e=$?; [ $e -le 1 ] && exit $e; [ $(date +%%%%s) -ge $end ] && exit 255; sleep 1; done`,
		int(patience.Seconds()), strings.Join(args, " "))
}

// shell quotes a text for sh inside a command of Postgres, where a "%" has a
// meaning too.
func shell(text string) string {
	return "'" + strings.NewReplacer("'", `'\''`, "%", "%%").Replace(text) + "'"
}
