// Package replica manages physical replication: the login and the slot on the
// primary, and the copy on the volume of a replica.
package replica

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// Name is the name of the role and its physical slot.
const Name = "magic_postgres_replica"

// The comment and role start in one transaction. They also travel together in a backup.
const marker = "Magic Postgres physical replication"

// ErrConflict means that the image cannot claim the role or its slot.
var ErrConflict = errors.New("the replication name is in use")

// Prepare runs before clients can connect. A zero limit turns replication off.
// A closed primary keeps the limit and a role without login rights.
func Prepare(ctx context.Context, c *pgx.Conn, limitMB int64, open bool) error {
	var exists, owned bool
	err := c.QueryRow(ctx, `select true, coalesce(pg_catalog.shobj_description(oid, 'pg_authid') = $1, false)
		from pg_catalog.pg_roles where rolname = $2`, marker, Name).Scan(&exists, &owned)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !owned {
		if limitMB == 0 {
			return nil
		}
		if exists {
			return ErrConflict
		}
	}

	var slot string
	if err := c.QueryRow(ctx, `select coalesce((select slot_type from pg_catalog.pg_replication_slots
		where slot_name = $1), '')`, Name).Scan(&slot); err != nil {
		return err
	}
	if slot != "" && !owned {
		return ErrConflict
	}
	if slot != "" && slot != "physical" {
		return errors.New("the replication slot is not physical")
	}
	if slot != "" && (limitMB == 0 || !open) {
		if _, err := c.Exec(ctx, "select pg_catalog.pg_drop_replication_slot($1)", Name); err != nil {
			return err
		}
	}
	if limitMB == 0 {
		// Keep the marker until the slot and the saved limit are gone.
		if err := resetLimit(ctx, c); err != nil {
			return err
		}
		_, err := c.Exec(ctx, "drop role "+Name)
		return err
	}
	if !owned {
		if _, err := c.Exec(ctx, "create role "+Name+" replication nologin; comment on role "+Name+" is '"+marker+"'"); err != nil {
			return err
		}
	}
	if err := saveLimit(ctx, c, limitMB); err != nil {
		return err
	}
	login := "nologin"
	if open {
		login = "login"
	}
	_, err = c.Exec(ctx, "alter role "+Name+" "+login)
	return err
}

const savedLimit = `select setting from pg_catalog.pg_file_settings
	where name = 'max_slot_wal_keep_size' and error is null
	and sourcefile = pg_catalog.current_setting('data_directory') || '/postgresql.auto.conf'`

func resetLimit(ctx context.Context, c *pgx.Conn) error {
	var saved bool
	if err := c.QueryRow(ctx, "select exists("+savedLimit+")").Scan(&saved); err != nil || !saved {
		return err
	}
	_, err := c.Exec(ctx, "alter system reset max_slot_wal_keep_size")
	return err
}

// saveLimit checks the command and the file separately. An older image uses only the file.
func saveLimit(ctx context.Context, c *pgx.Conn, mb int64) error {
	value := strconv.FormatInt(mb, 10) + "MB"
	if _, err := c.Exec(ctx, "alter system set max_slot_wal_keep_size = '"+value+"'"); err != nil {
		return err
	}
	var ok bool
	err := c.QueryRow(ctx, `select
		pg_catalog.pg_size_bytes(pg_catalog.current_setting('max_slot_wal_keep_size')) = pg_catalog.pg_size_bytes($1)
		and $1 = (`+savedLimit+")", value).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("Postgres cannot confirm max_slot_wal_keep_size")
	}
	return nil
}
