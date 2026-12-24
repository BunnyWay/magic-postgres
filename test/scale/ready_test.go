package scale

import (
	"context"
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
	ready := func(dsn string, source Server) (Server, time.Duration, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		start := time.Now()
		server, err := WaitReady(ctx, dsn, source)
		return server, time.Since(start), err
	}
	copied, _, err := ready(dsn, source)
	if err != nil || copied.SystemID != source.SystemID || copied.Timeline <= source.Timeline {
		t.Errorf("the restored copy is not ready: %+v, %v", copied, err)
	}
	// The old database can still answer, so the wait continues.
	if _, took, err := ready(d.DSN(), source); err == nil || !strings.Contains(err.Error(), "timeline") || took < time.Second {
		t.Errorf("the source after %v: %v", took, err)
	}
	// The source itself can come from a restore.
	if _, _, err := ready(dsn, copied); err == nil || !strings.Contains(err.Error(), "timeline") {
		t.Errorf("a copy that is not newer than the source: %v", err)
	}
	// A wait does not help with a different database.
	other := source
	other.SystemID = "1"
	if _, took, err := ready(dsn, other); err == nil || !strings.Contains(err.Error(), "different database") || took > time.Second {
		t.Errorf("a different database after %v: %v", took, err)
	}
	restored.Kill()
	if _, _, err := ready(dsn, source); err == nil {
		t.Error("a stopped database is ready")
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
	if _, err := waitReady(ctx, "postgres://a:b@"+l.Addr().String()+"/c?sslmode=disable", Server{}, 200*time.Millisecond); err == nil {
		t.Error("a silent server is ready")
	}
	if n := connections.Load(); n < 3 {
		t.Errorf("only %d tries in 2 seconds", n)
	}
}
