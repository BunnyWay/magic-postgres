package replica

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Slot is one look at the physical slot and its sender. Positions count bytes
// from the start of WAL. A sender can report a flush without a replay.
type Slot struct {
	Present, Lost, Streaming bool
	Current, Retained, Limit int64
	Replay                   *int64
	Reply                    time.Time
	restart                  string
	pid                      int32
	unreserved               bool
}

// Read uses the active process of the slot. A base backup can have a second sender.
func Read(ctx context.Context, c *pgx.Conn) (Slot, error) {
	var s Slot
	var reply *time.Time
	err := c.QueryRow(ctx, `
		select s.slot_name is not null, coalesce(s.wal_status = 'lost', false),
			coalesce(r.state in ('streaming', 'catchup'), false),
			pg_catalog.pg_wal_lsn_diff(wal.position, '0/0')::bigint,
			coalesce(pg_catalog.pg_wal_lsn_diff(wal.position, s.restart_lsn)::bigint, 0),
			pg_catalog.pg_size_bytes(pg_catalog.current_setting('max_slot_wal_keep_size'))
			  + pg_catalog.pg_size_bytes(pg_catalog.current_setting('max_wal_size')),
			pg_catalog.pg_wal_lsn_diff(r.replay_lsn, '0/0')::bigint, r.reply_time,
			coalesce(s.restart_lsn::text, ''), coalesce(r.pid, 0), coalesce(s.wal_status = 'unreserved', false)
		from (select pg_catalog.pg_current_wal_lsn() as position) wal
		left join pg_catalog.pg_replication_slots s on s.slot_name = $1 and s.slot_type = 'physical'
		left join pg_catalog.pg_stat_replication r on r.pid = s.active_pid and r.usename = $1`, Name).
		Scan(&s.Present, &s.Lost, &s.Streaming, &s.Current, &s.Retained, &s.Limit, &s.Replay, &reply, &s.restart, &s.pid, &s.unreserved)
	if reply != nil {
		s.Reply = *reply
	}
	return s, err
}

const stopSender = `select pg_catalog.pg_terminate_backend(r.pid, 1000)
	from pg_catalog.pg_replication_slots s join pg_catalog.pg_stat_replication r on r.pid = s.active_pid
	where s.slot_name = $1 and s.slot_type = 'physical' and r.usename = $1 and r.pid = $2
	and s.restart_lsn::text = $3`

// Unblock ends a sender that cannot send its final error after the checkpointer
// signals it. Let the checkpointer invalidate the slot and report it as lost.
func (s Slot) Unblock(ctx context.Context, c *pgx.Conn) error {
	if s.pid == 0 || !s.unreserved {
		return nil
	}
	_, err := c.Exec(ctx, stopSender+`
		and s.wal_status = 'unreserved'
		and exists (select from pg_catalog.pg_stat_activity where pid = r.pid and wait_event = 'ClientWrite')
		and exists (select from pg_catalog.pg_stat_activity
			where backend_type = 'checkpointer' and wait_event = 'ReplicationSlotDrop')`, Name, s.pid, s.restart)
	return err
}

// Release checks the slot again before each change. Never stop a different sender
// or drop a new slot in place of a lost one.
func (s Slot) Release(ctx context.Context, c *pgx.Conn) (dropped bool, err error) {
	if s.pid != 0 {
		if _, err := c.Exec(ctx, stopSender, Name, s.pid, s.restart); err != nil {
			return false, err
		}
	}
	tag, err := c.Exec(ctx, `select pg_catalog.pg_drop_replication_slot(slot_name)
		from pg_catalog.pg_replication_slots
		where slot_name = $1 and slot_type = 'physical' and not active
		and coalesce(restart_lsn::text, '') = $2 and (wal_status = 'lost') = $3`, Name, s.restart, s.Lost)
	dropped = err == nil && tag.RowsAffected() == 1
	if dropped && !s.Lost {
		_, err = c.Exec(ctx, "checkpoint")
	}
	return dropped, err
}
