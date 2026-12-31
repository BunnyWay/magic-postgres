package server

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Followed is what a replica has from its primary.
type Followed struct {
	// Timeline is the history that the replica follows.
	Timeline int
	// Settings are the values of the primary that a standby needs at least.
	Settings []Setting
}

// Setting is one PostgreSQL setting with a number.
type Setting struct {
	Name  string
	Value int
}

// needed are the settings that a standby must not have with a smaller value, and
// their names in the answer of pg_controldata.
var needed = [][2]string{
	{"max_connections", "max_connections setting"},
	{"max_worker_processes", "max_worker_processes setting"},
	{"max_wal_senders", "max_wal_senders setting"},
	{"max_prepared_transactions", "max_prepared_xacts setting"},
	{"max_locks_per_transaction", "max_locks_per_xact setting"},
}

// Followed reads the folder of a replica, and changes nothing.
func (s *Server) Followed(ctx context.Context, data string) (Followed, error) {
	out, err := s.controlData(ctx, data)
	if err != nil {
		return Followed{}, err
	}
	return followed(out)
}

func followed(out string) (f Followed, err error) {
	values := map[string]int{}
	for line := range strings.Lines(out) {
		name, value, _ := strings.Cut(line, ":")
		if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
			values[name] = n
		}
	}
	f.Timeline = max(values["Latest checkpoint's TimeLineID"], values["Min recovery ending loc's timeline"])
	if f.Timeline == 0 {
		return Followed{}, errors.New("pg_controldata: the answer has no timeline")
	}
	for _, name := range needed {
		value, ok := values[name[1]]
		if !ok {
			return Followed{}, fmt.Errorf("pg_controldata: the answer has no %s", name[0])
		}
		f.Settings = append(f.Settings, Setting{name[0], value})
	}
	return f, nil
}
