package replica

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
)

// Answer is what a proven primary says. Positions count bytes from the start of WAL.
type Answer struct {
	SystemID uint64
	Timeline int
	Position int64
	// Kept tells that the slot exists, and that the primary has the WAL for the replica.
	Kept bool
}

var errNoIdentity = errors.New("the primary gives no identity")

// connect proves the primary with TLS and the password, and reads its identity.
func (p Primary) connect(ctx context.Context) (*pgconn.PgConn, Answer, error) {
	config, err := pgconn.ParseConfig(p.address() + proof)
	if err != nil {
		return nil, Answer{}, err
	}
	// An Ed25519 primary refuses the login before authentication. Without
	// this check the refusal looks like a problem with ALLOWED_IPS.
	config.TLSConfig.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 || !CanBind(state.PeerCertificates[0]) {
			return errors.New("the certificate does not permit channel binding")
		}
		return nil
	}
	config.Password = p.Password
	config.RuntimeParams["replication"] = "true"
	return meet(ctx, config)
}

// meet leaves no connection open after a failure.
func meet(ctx context.Context, config *pgconn.Config) (*pgconn.PgConn, Answer, error) {
	c, err := pgconn.ConnectConfig(ctx, config)
	if err != nil {
		return nil, Answer{}, err
	}
	a, err := identify(ctx, c)
	if err != nil {
		c.Close(ctx)
		return nil, Answer{}, err
	}
	return c, a, nil
}

func identify(ctx context.Context, c *pgconn.PgConn) (a Answer, err error) {
	row, err := one(ctx, c, "IDENTIFY_SYSTEM", 3)
	if err != nil {
		return a, err
	}
	if a.SystemID, err = strconv.ParseUint(string(row[0]), 10, 64); err != nil || a.SystemID == 0 {
		return a, errNoIdentity
	}
	if a.Timeline, err = strconv.Atoi(string(row[1])); err != nil || a.Timeline == 0 {
		return a, errNoIdentity
	}
	a.Position, err = position(string(row[2]))
	return a, err
}

// one returns the only row of a replication command.
func one(ctx context.Context, c *pgconn.PgConn, command string, columns int) ([][]byte, error) {
	results, err := c.Exec(ctx, command).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) < columns {
		return nil, errNoIdentity
	}
	return results[0].Rows[0], nil
}

// position reads a WAL position, for example "0/03000118".
func position(text string) (int64, error) {
	var high, low uint32
	if n, err := fmt.Sscanf(text, "%X/%X", &high, &low); err != nil || n != 2 {
		return 0, errNoIdentity
	}
	return int64(high)<<32 | int64(low), nil
}

// Ask looks at the primary and at the slot. It changes nothing there. received is
// the end of the WAL that the replica has on this timeline, or nil if not known.
func (p Primary) Ask(ctx context.Context, timeline int, received *int64) (Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, questionTime)
	defer cancel()
	c, a, err := p.connect(ctx)
	if err != nil {
		return a, err
	}
	defer c.Close(ctx)
	// Without a slot, all columns are empty. A slot that lost its WAL has no position.
	slot, err := one(ctx, c, "READ_REPLICATION_SLOT "+Name, 2)
	if err != nil {
		return a, err
	}
	a.Kept = string(slot[0]) == "physical" && slot[1] != nil
	// The slot can belong to a new replica. Then it does not keep the WAL of this one.
	if a.Kept && a.Timeline == timeline && received != nil && *received < a.Position {
		a.Kept, err = has(ctx, c, timeline, *received)
	}
	return a, err
}

// has asks the primary for WAL without the slot, and stops at the first answer.
func has(ctx context.Context, c *pgconn.PgConn, timeline int, from int64) (bool, error) {
	c.Frontend().SendQuery(&pgproto3.Query{String: fmt.Sprintf("START_REPLICATION PHYSICAL %X/%X TIMELINE %d", from>>32, uint32(from), timeline)})
	if err := c.Frontend().Flush(); err != nil {
		return false, err
	}
	for {
		answer, err := c.ReceiveMessage(ctx)
		if err != nil {
			return false, err
		}
		switch m := answer.(type) {
		case *pgproto3.ErrorResponse:
			if m.Code == "58P01" { // undefined_file: the primary removed the WAL segment
				return false, nil
			}
			return false, pgconn.ErrorResponseToPgError(m)
		case *pgproto3.CopyData:
			// "w" is WAL. The primary also sends other messages.
			if len(m.Data) > 0 && m.Data[0] == 'w' {
				return true, nil
			}
		}
	}
}

var historyFile = regexp.MustCompile(`^([0-9A-F]{8})\.history$`)

// Forked tells if the volume has the start of a newer history. The replica gets
// this file from a primary that came back from a backup.
func Forked(data string, timeline int) (bool, error) {
	files, err := os.ReadDir(filepath.Join(data, "pg_wal"))
	if err != nil {
		return false, err
	}
	for _, file := range files {
		if m := historyFile.FindStringSubmatch(file.Name()); m != nil {
			if n, _ := strconv.ParseInt(m[1], 16, 64); n > int64(timeline) {
				return true, nil
			}
		}
	}
	return false, nil
}

// View is one look at the replica itself.
type View struct {
	// Streaming tells that the receiver has a connection. Age is the time since
	// the last message of the primary.
	Streaming bool
	Age       time.Duration
	// End is the last position that the primary sent to this receiver. It is
	// empty until the first message. Received is the end of the WAL on the volume.
	// It is empty until PostgreSQL needs WAL from the primary.
	End, Received, Replay *int64
	// Replayed is the time of the last replayed change, from the primary.
	Replayed time.Time
	Paused   bool
}

// Watch reads the state of the replica.
func Watch(ctx context.Context, c *pgx.Conn) (v View, err error) {
	var age *float64
	var replayed *time.Time
	err = c.QueryRow(ctx, `
		select coalesce(r.status = 'streaming', false),
			extract(epoch from pg_catalog.clock_timestamp() - r.last_msg_receipt_time)::float8,
			pg_catalog.pg_wal_lsn_diff(r.latest_end_lsn, '0/0')::bigint,
			pg_catalog.pg_wal_lsn_diff(pg_catalog.pg_last_wal_receive_lsn(), '0/0')::bigint,
			pg_catalog.pg_wal_lsn_diff(pg_catalog.pg_last_wal_replay_lsn(), '0/0')::bigint,
			pg_catalog.pg_last_xact_replay_timestamp(),
			pg_catalog.pg_get_wal_replay_pause_state() = 'paused'
		from (select) o left join pg_catalog.pg_stat_wal_receiver r on true`).
		Scan(&v.Streaming, &age, &v.End, &v.Received, &v.Replay, &replayed, &v.Paused)
	if age == nil {
		v.Streaming = false
	} else {
		v.Age = time.Duration(*age * float64(time.Second))
	}
	if replayed != nil {
		v.Replayed = *replayed
	}
	return v, err
}

// Freeze stops the replay and the stream of the primary. So an old replica never
// holds the slot of a new one, and gets no more WAL. Reads continue. During the
// pause, PostgreSQL starts no new receiver. An administrator can end the pause.
func Freeze(ctx context.Context, c *pgx.Conn) error {
	if _, err := c.Exec(ctx, "select pg_catalog.pg_wal_replay_pause()"); err != nil {
		return err
	}
	var receiver int
	// pg_terminate_backend does not accept this process.
	err := c.QueryRow(ctx, "select pid from pg_catalog.pg_stat_activity where backend_type = 'walreceiver'").Scan(&receiver)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	if err := syscall.Kill(receiver, syscall.SIGTERM); !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
