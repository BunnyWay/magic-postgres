package tls

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"syscall"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

// The client is in the package witness, because the second computer uses it too.
type (
	Dial    = witness.Dial
	Outcome = witness.Outcome
	peer    = witness.Peer
)

const (
	LoggedIn      = witness.LoggedIn
	Denied        = witness.Denied
	NeedsTLS      = witness.NeedsTLS
	WrongPassword = witness.WrongPassword
	AsksPassword  = witness.AsksPassword
	WrongPeer     = witness.WrongPeer
	NoTLS         = witness.NoTLS
	Unreachable   = witness.Unreachable
	Unknown       = witness.Unknown
	port          = witness.Port
	connectTime   = witness.ConnectTime
)

// session is what the server says about our own connection.
type session struct {
	system, tls, started string
	client               netip.Addr
}

// startTime is the same for each connection, until Postgres starts again.
const startTime = "extract(epoch from pg_postmaster_start_time())"

const sessionQuery = "select (select system_identifier::text from pg_control_system()), s.ssl::text, coalesce(s.version, ''), " +
	"coalesce(host(inet_client_addr()), ''), " + startTime + "::text from pg_stat_ssl s where s.pid = pg_backend_pid()"

// login sends the password only to the correct server, and closes the connection after one
// question. The error never has text of the server.
func login(ctx context.Context, p peer, dial Dial, password string) (s session, o Outcome, seen netip.Addr, err error) {
	conn, s, o, seen, err := open(ctx, p, dial, password)
	if err == nil {
		conn.Close(context.WithoutCancel(ctx))
	}
	return s, o, seen, err
}

// connection is one that stays open after its login.
type connection = *pgx.Conn

// open is login, but the connection stays open. After an error there is none.
func open(ctx context.Context, p peer, dial Dial, password string) (conn connection, s session, o Outcome, seen netip.Addr, err error) {
	if conn, o, seen, err = p.Open(ctx, dial, password); err != nil {
		return nil, s, o, seen, platform.Plain(err.Error())
	}
	if s, err = ask(ctx, conn); err != nil {
		conn.Close(context.WithoutCancel(ctx))
		return nil, s, Unknown, seen, err
	}
	return conn, s, LoggedIn, s.client, nil
}

// ask returns what the server says about this connection now.
func ask(ctx context.Context, conn connection) (s session, err error) {
	ctx, cancel := context.WithTimeout(ctx, connectTime)
	defer cancel()
	var encrypted, client string
	if err := conn.QueryRow(ctx, sessionQuery).Scan(&s.system, &encrypted, &s.tls, &client, &s.started); err != nil {
		return s, platform.Plain("the login works, but a query does not")
	}
	if encrypted != "true" || s.system == "" {
		return s, stop("the server does not confirm TLS for this connection")
	}
	s.client, _ = netip.ParseAddr(client)
	s.client = s.client.Unmap()
	return s, nil
}

// closed tells if this answer proves that the server of the run is not there. A
// problem of this computer is no proof, and a server without TLS is none too.
func closed(o Outcome, err error) bool {
	switch o {
	case WrongPeer:
		return true
	case Unreachable, Unknown:
		var timeout net.Error
		return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EHOSTUNREACH) ||
			errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &timeout) && timeout.Timeout()
	}
	return false
}
