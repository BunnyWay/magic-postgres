package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Private returns a server for a look at the database before anything acts on
// it. It has its own socket, so no client finds it. It runs no scheduled job,
// no replication, and no automatic cleanup, because all of them can write to an
// index. Call it after Check, and call Discard after its last use.
//
// Each call has a new folder. A killed start can leave an empty lock file for
// its socket, and Postgres never starts again with such a file.
func (s *Server) Private() (*Server, error) {
	sockets, err := os.MkdirTemp(Folder, "private-")
	if err != nil {
		return nil, err
	}
	return s.private(sockets), s.Own(sockets)
}

// Discard deletes the folder of the socket of a private server. The server must
// not run.
func (s *Server) Discard() error {
	if filepath.Dir(s.sockets) != Folder {
		return nil
	}
	return os.RemoveAll(s.sockets)
}

func (s *Server) private(sockets string) *Server {
	p := *s
	p.sockets, p.TLS, p.Archive, p.Held = sockets, TLS{}, nil, slices.Clone(s.Held)
	p.DropJobs()
	if s.Standby != nil {
		// The files of the replica are enough for a look.
		p.Standby = &Standby{}
	}
	if s.Backups {
		// Postgres marks its files for the archive, but sends nothing. With
		// "off", it could delete files that the archive does not have.
		p.Held = append(p.Held, [2]string{"archive_mode", "on"})
	}
	p.Held = append(p.Held, [][2]string{
		{"archive_library", ""},
		{"archive_command", ""},
		{"listen_addresses", ""},
		{"max_logical_replication_workers", "0"},
		{"autovacuum", "off"},
		{"event_triggers", "off"},
		{"session_preload_libraries", ""},
		{"local_preload_libraries", ""},
	}...)
	return &p
}

// Alone asks one question in the single-user mode of Postgres. This mode opens
// each database, also one that accepts no connections, and it needs no user. No
// other Postgres can use the folder at the same time. Each statement is one
// line, and only the last one gives a text, with the name "answer".
func (s *Server) Alone(ctx context.Context, data, database string, statements ...string) (string, error) {
	if err := s.files(data); err != nil {
		return "", err
	}
	cmd := s.Command(ctx, "postgres", append(append([]string{"--single"}, s.options(data)...), database)...)
	// A clean stop, and not a crash.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	var out, log bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(strings.Join(statements, "\n")+"\n"), &out, &log
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	text, found := answer(out.String())
	if err != nil || !found {
		return "", fmt.Errorf("%w\n%s", errors.Join(errors.New("the single-user mode gave no answer"), err), bytes.TrimSpace(log.Bytes()))
	}
	return text, nil
}

// answer finds the value in the output of the single-user mode:
//
//	1: answer = "value"	(typeid = 25, len = -1, typmod = -1, byval = f)
func answer(out string) (text string, found bool) {
	for line := range strings.Lines(out) {
		if _, value, ok := strings.Cut(line, ` 1: answer = "`); ok {
			if end := strings.LastIndex(value, "\"\t(typeid = "); end >= 0 {
				text, found = value[:end], true
			}
		}
	}
	return text, found
}
