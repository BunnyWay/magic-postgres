package scale

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/reference"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// TestArchive shows that a broken archive is an error, that a database without
// an archive is not, and that a stopped database is not ready.
func TestArchive(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := reference.NewS3(t)
	d := reference.Start(t, s)
	wait := func(dsn string) (bool, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		return WaitArchived(ctx, dsn)
	}
	if on, err := wait(d.DSN()); !on || err != nil {
		t.Errorf("a good archive: %v, %v", on, err)
	}
	s.SetFaults(s3.Outage())
	if _, err := connect(t, d.DSN()).Exec(t.Context(), "create table magic_x ()"); err != nil {
		t.Fatal(err)
	}
	if on, err := wait(d.DSN()); !on || err == nil || !strings.Contains(err.Error(), "still wait") {
		t.Errorf("a broken archive: %v, %v", on, err)
	}

	s.SetFaults()
	restored := reference.Restore(t, s)
	if on, err := wait(restored.DSN()); on || err != nil {
		t.Errorf("no archive: %v, %v", on, err)
	}
	dsn := restored.DSN()
	source, err := describe(t.Context(), connect(t, d.DSN()))
	if err != nil {
		t.Fatal(err)
	}
	ready := func(limit time.Duration, dsn string, source Server) (Server, error) {
		ctx, cancel := context.WithTimeout(t.Context(), limit)
		defer cancel()
		return WaitReady(ctx, dsn, source)
	}
	// ended is in the error only if the wait used all its time.
	const ended = "the database is not ready"
	copied, err := ready(time.Minute, dsn, source)
	if err != nil || copied.SystemID != source.SystemID || copied.Timeline <= source.Timeline {
		t.Errorf("the restored copy is not ready: %+v, %v", copied, err)
	}
	// Stop after two attempts. A fixed deadline can cut a new connection short
	// and replace the timeline error with a connection error.
	checkOldTimeline := func(dsn string, source Server) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		tries := 0
		_, err := waitReady(ctx, dsn, source, readyLimit, func(time.Duration) {
			tries++
			if tries == 2 {
				cancel()
			}
		})
		if tries != 2 || err == nil || !strings.Contains(err.Error(), "timeline") || !strings.Contains(err.Error(), ended) {
			t.Errorf("timeline %d after %d tries: %v", source.Timeline, tries, err)
		}
	}
	checkOldTimeline(d.DSN(), source)
	checkOldTimeline(dsn, copied) // The source itself can come from a restore.
	// A wait does not help with a different database.
	other := source
	other.SystemID = "1"
	if _, err := ready(time.Minute, dsn, other); err == nil || !strings.Contains(err.Error(), "different database") || strings.Contains(err.Error(), ended) {
		t.Errorf("a different database: %v", err)
	}
	restored.Kill()
	if _, err := ready(2*time.Second, dsn, source); err == nil {
		t.Error("a stopped database is ready")
	}
}

// TestArchiveAfterBackup shows that the wait ends when the archive is complete,
// also if its newest entry has an older name. A backup has a history file with the
// name of its first change file. If the backup needs a second change file, Postgres
// can archive that one first, and the history file after it.
func TestArchiveAfterBackup(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := reference.NewS3(t)
	d := reference.Start(t, s)
	c := connect(t, d.DSN())
	run := func(sql string) {
		t.Helper()
		if _, err := c.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(limit time.Duration) error {
		ctx, cancel := context.WithTimeout(t.Context(), limit)
		defer cancel()
		_, err := WaitArchived(ctx, d.DSN())
		return err
	}
	// The script has no limit of its own.
	limited := func(limit time.Duration) string {
		return fmt.Sprintf("set statement_timeout = %d;\n", limit.Milliseconds()) + ArchivedScript()
	}
	// older tells if the newest entry is a history file with an older name than the last change file.
	older := func() (is bool) {
		t.Helper()
		if err := c.QueryRow(t.Context(), `select last_archived_wal like '%.backup' and last_archived_wal collate "C" < pg_walfile_name(pg_switch_wal() - 1) from pg_stat_archiver`).Scan(&is); err != nil {
			t.Fatal(err)
		}
		return is
	}
	// A complete archive needs no long wait, but a busy computer can be slow.
	const patient = time.Minute
	run(fmt.Sprintf("set statement_timeout = %d", patient.Milliseconds()))
	run("select pg_backup_start('test', true)")
	run("create table magic_x ()")
	run("select pg_switch_wal()")
	run("select pg_backup_stop(true)")
	var history string // The path of its status file.
	if err := c.QueryRow(t.Context(), `select current_setting('data_directory') || '/pg_wal/archive_status/' || max(name collate "C") from pg_ls_archive_statusdir() where name like '%.backup.done'`).Scan(&history); err != nil {
		t.Fatal(err)
	}
	// If both files wait at the same time, Postgres archives the history file first. So
	// the test makes the history file wait again, after all other files are in the archive.
	again := func() {
		t.Helper()
		if out, err := d.Exec("mv", history, strings.TrimSuffix(history, ".done")+".ready"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		run("select pg_reload_conf()") // This wakes the archiver.
		run(waitWaiting(0))
	}
	// Postgres can write a change at any time, and this ends the state. So the state
	// must exist before and after the waits. Without new changes from the test, Postgres
	// soon writes nothing more.
	for deadline := time.Now().Add(2 * time.Minute); ; {
		again()
		before := older()
		if err := wait(patient); err != nil {
			t.Fatalf("a complete archive: %v", err)
		}
		if out, err := script(t, d, limited(patient)); err != nil {
			t.Fatalf("a complete archive, with the script: %v\n%s", err, out)
		}
		if before && older() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the newest entry never had an older name, so this test proves nothing")
		}
	}

	s.SetFaults(s3.Outage())
	run("create table magic_y ()")
	if err := wait(5 * time.Second); err == nil || !strings.Contains(err.Error(), "still wait") {
		t.Errorf("a broken archive: %v", err)
	}
	// 57014 is the time limit.
	if out, err := script(t, d, limited(5*time.Second)); err == nil || !strings.Contains(out, "57014") {
		t.Errorf("a broken archive, with the script: %v\n%s", err, out)
	}
}

// TestSilentServer shows that one query without an answer does not block the
// wait.
func TestSilentServer(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var connections atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			go func() {
				b := pgproto3.NewBackend(c, c)
				b.ReceiveStartupMessage()
				b.Send(&pgproto3.AuthenticationOk{})
				b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
				b.Flush()
			}()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := waitReady(ctx, "postgres://a:b@"+l.Addr().String()+"/c?sslmode=disable", Server{}, 200*time.Millisecond, time.Sleep); err == nil {
		t.Error("a silent server is ready")
	}
	if n := connections.Load(); n < 3 {
		t.Errorf("only %d tries in 2 seconds", n)
	}
}
