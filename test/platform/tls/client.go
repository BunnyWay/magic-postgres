package tls

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

// login sends the password only after the check of the certificate. The password is
// also bound to this certificate, so no computer in the middle can use it. The error
// never has text of the server.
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
	host, number, err := net.SplitHostPort(p.Address)
	if err != nil {
		return nil, s, Unknown, seen, err
	}
	// The settings PG... of this computer cannot replace a value from here.
	c, err := pgx.ParseConfig("host=" + host + " port=" + number + " user=postgres dbname=postgres sslmode=verify-full channel_binding=require")
	if err != nil {
		return nil, s, Unknown, seen, platform.Plain("the client has no usable settings. Look at the variables PG... of this computer")
	}
	c.Password, c.TLSConfig, c.Fallbacks, c.ConnectTimeout = password, p.Config(), nil, connectTime
	c.DialFunc = func(ctx context.Context, _, address string) (net.Conn, error) { return dial(ctx, "tcp4", address) }
	c.LookupFunc = func(context.Context, string) ([]string, error) { return []string{host}, nil }
	c.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	ctx, cancel := context.WithTimeout(ctx, 2*connectTime)
	defer cancel()
	conn, err = pgx.ConnectConfig(ctx, c)
	if err != nil {
		o, seen = Unknown, netip.Addr{}
		if e, ok := errors.AsType[*pgconn.PgError](err); ok {
			if o, seen = witness.Refusal(e.Code, e.Message); e.Code == "28P01" {
				o = WrongPassword
			}
		} else if witness.Different(err) {
			o = WrongPeer
		} else if e, ok := errors.AsType[*net.OpError](err); ok && e.Op == "dial" {
			o = Unreachable
		}
		return nil, s, o, seen, platform.Plain("the login ended with " + string(o))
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
