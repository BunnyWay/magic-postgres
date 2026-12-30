package scale

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// readyLimit is the time for one try, with its connection. A platform can
	// accept a connection and then send nothing.
	readyLimit = 5 * time.Second
	// archiveLimit is the time for one query about the archive.
	archiveLimit = 30 * time.Second
)

// WaitReady returns when a restored copy of the verified source accepts writes.
// During a restore, the database can refuse connections, or accept only reads.
// The old database can still answer too. Its timeline shows that, so the wait
// continues.
func WaitReady(ctx context.Context, dsn string, source Server) (Server, error) {
	return waitReady(ctx, dsn, source, readyLimit, time.Sleep)
}

func waitReady(ctx context.Context, dsn string, source Server, limit time.Duration, pause func(time.Duration)) (server Server, _ error) {
	s := &session{dsn: dsn}
	defer s.close()
	last := errors.New("no answer")
	for ctx.Err() == nil {
		recovery := true
		trying, cancel := context.WithTimeout(ctx, limit)
		err := s.try(trying, func(c *pgx.Conn) (err error) {
			if err := c.QueryRow(trying, "select pg_is_in_recovery()").Scan(&recovery); err != nil || recovery {
				return err
			}
			server, err = describe(trying, c)
			return err
		})
		cancel()
		if err == nil && !recovery {
			problems := notRestored(source, server)
			if len(problems) == 0 {
				return server, nil
			}
			err = errors.New(strings.Join(problems, ", "))
			if server.SystemID != source.SystemID {
				return server, err // No wait changes this.
			}
		}
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			last = err
			s.close()
		} else {
			last = errors.New("the restore is not complete")
		}
		pause(200 * time.Millisecond)
	}
	return server, errors.Join(errors.New("the database is not ready"), last)
}

// archived is the condition that this change file is in the archive. The newest entry
// alone does not show it: after a backup with more than one change file, this is the
// history file, and its name is older than the last change file. The status shows it,
// until a checkpoint removes both files.
func archived(file string) string {
	return `(exists (select from pg_ls_archive_statusdir() where name = ` + file + ` || '.done')
        or coalesce((select last_archived_wal collate "C" >= ` + file + ` from pg_stat_archiver), false))`
}

// WaitArchived returns when all changes until now are in the archive. It
// returns false if the database has no archive.
func WaitArchived(ctx context.Context, dsn string) (bool, error) {
	s := &session{dsn: dsn}
	defer s.close()
	var mode, file string
	err := s.do(ctx, func(c *pgx.Conn) error {
		ctx, cancel := context.WithTimeout(ctx, archiveLimit)
		defer cancel()
		if err := c.QueryRow(ctx, "select current_setting('archive_mode')").Scan(&mode); err != nil || mode == "off" {
			return err
		}
		return c.QueryRow(ctx, "select pg_walfile_name(pg_switch_wal() - 1)").Scan(&file)
	})
	if err != nil || mode == "off" {
		return false, err
	}
	var waiting, failed int
	for {
		var complete bool
		err := s.do(ctx, func(c *pgx.Conn) error {
			ctx, cancel := context.WithTimeout(ctx, archiveLimit)
			defer cancel()
			return c.QueryRow(ctx, "select "+archived("$1::text")+", failed_count, "+scriptWaiting+" from pg_stat_archiver", file).Scan(&complete, &failed, &waiting)
		})
		switch {
		case ctx.Err() != nil:
			return true, fmt.Errorf("%d change files still wait for the archive, after %d failures", waiting, failed)
		case err != nil:
			return true, err
		case waiting == 0 && complete:
			return true, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
}
