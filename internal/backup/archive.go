package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/settings"
)

const (
	// stopLimit is how long the archive can continue after the container begins
	// to stop. The platform permits 30 seconds for everything.
	stopLimit = 10 * time.Second
	// uploadLimit is how long an upload can run while the volume is almost
	// full. Bunny S3 needs up to 6 seconds for a rare slow request.
	uploadLimit = 10 * time.Second
	// urgentLimit is the same when Postgres can fill the rest in seconds.
	urgentLimit = 3 * time.Second
)

// archiving is what the archive command must know. It is a file without
// secrets.
type archiving struct {
	// Config is the file of the backup tool.
	Config string
	// Stopping is a file that exists when the container stops.
	Stopping string
	// WAL is the folder pg_wal.
	WAL     string
	Journal Store
	// Histories are the history files on the volume before the start of Postgres.
	Histories []string
}

// Archive uploads one file of Postgres. Postgres runs it for each file, and
// keeps the file until there is no error. "setup" is the file of Prepare.
//
// If S3 does not take the file and the volume is almost full, it gives up all
// files that wait. The journal has this gap before Postgres can delete a file.
// To give up fewer files saves nothing: after the first one, no restore can use
// the others.
func Archive(ctx context.Context, setup, file string, environ []string) error {
	return archiveFile(ctx, setup, file, environ, ReadSpace)
}

func archiveFile(ctx context.Context, setup, file string, environ []string, look func(string, int64) (Space, error)) error {
	content, err := os.ReadFile(setup)
	if err != nil {
		return err
	}
	var a archiving
	if err := json.Unmarshal(content, &a); err != nil {
		return err
	}
	p := Push{File: filepath.Base(file)}
	if a.Journal.gaveUp(p.File) {
		return nil
	}
	// The tool replaces such a file in S3 without a question. So only CheckHistories
	// uploads them, before Postgres starts. Here, the file only leaves the queue: if
	// not, the change files after it never reach S3.
	if historyPattern.MatchString(p.File) {
		if !slices.Contains(a.Histories, p.File) {
			return errors.New("only the start of the image uploads a history file")
		}
		if p.History, err = os.ReadFile(file); err != nil {
			return err
		}
		p.At = time.Now()
		_, err := a.Journal.Record(p)
		return err
	}
	// Postgres writes nothing to a file after it asks for the archive.
	if info, err := os.Stat(file); err == nil {
		p.Written = info.ModTime()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go cancelAfterStop(ctx, cancel, a.Stopping)

	// No answer about the volume is not a reason to give up a file.
	full := func() (Space, bool) {
		s, err := look(a.WAL, a.Journal.SegmentSize)
		return s, err == nil && s.High()
	}
	upload, end := context.WithCancel(ctx)
	defer end()
	go func() {
		for begin := time.Now(); upload.Err() == nil; {
			if s, high := full(); high && (time.Since(begin) > uploadLimit || s.urgent() && time.Since(begin) > urgentLimit) {
				end()
			}
			wait(upload, 250*time.Millisecond)
		}
	}()

	environ = settings.Strip(environ)
	tool := Tool{Config: a.Config, Command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = environ
		return cmd
	}}
	p.Result, p.At = tool.Run(upload, "archive-push", file), time.Now()
	if ctx.Err() != nil && p.Result.failed() {
		return errors.New("the container stops")
	}
	if p.Result.failed() {
		if s, high := full(); high {
			p.From, p.To = s.Queue.First, s.Queue.Last
		}
	}
	answer, err := a.Journal.Record(p)
	if err != nil {
		return fmt.Errorf("the image cannot record what happened to it, so it stays on the volume: %w", err)
	}
	if !answer.Acknowledge() {
		return errors.New(p.Result.reason())
	}
	return nil
}

// cancelAfterStop ends the command soon after the stop begins. The tool only
// waits for its own second process, so nothing breaks. Without this, an S3
// outage makes a clean stop impossible.
func cancelAfterStop(ctx context.Context, cancel func(), stopping string) {
	for ctx.Err() == nil {
		if info, err := os.Stat(stopping); err == nil && time.Since(info.ModTime()) > stopLimit {
			cancel()
		}
		wait(ctx, 100*time.Millisecond)
	}
}

// wait returns after some time, or when the context ends.
func wait(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
