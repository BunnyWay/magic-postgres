package tls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/netip"
	"regexp"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Dial opens a connection. The tests replace it, so they never use the network.
type Dial func(ctx context.Context, network, address string) (net.Conn, error)

// Direct is the normal connection, without a proxy.
var Direct Dial = (&net.Dialer{Timeout: connectTime}).DialContext

const connectTime = 15 * time.Second

// Outcome is what the server did with a client.
type Outcome string

const (
	LoggedIn      Outcome = "logged-in"
	Denied        Outcome = "denied-by-list"   // The certificate was correct, but no rule fits.
	NeedsTLS      Outcome = "denied-no-tls"    // No rule permits a connection without TLS.
	WrongPassword Outcome = "wrong-password"   // Only after TLS, and after a rule that fits.
	AsksPassword  Outcome = "asks-password"    // A rule fits, so the address is on the list.
	WrongPeer     Outcome = "different-server" // The certificate is not the one of the run.
	NoTLS         Outcome = "no-tls-offered"
	Unreachable   Outcome = "unreachable"
	Unknown       Outcome = "unknown"
)

// peer is the only server that a client accepts. Nothing here can make the check
// weaker, and there is no second try without it.
type peer struct {
	address, name, print string
	roots                *x509.CertPool
	// clock is set for a certificate after its end, and is a time in its life. All other
	// checks stay. So a client that checks nothing also connects.
	clock time.Time
}

func newPeer(address, name, print, ca string) (peer, error) {
	p := peer{address: address, name: name, print: print, roots: x509.NewCertPool()}
	if name == "" || print == "" || !p.roots.AppendCertsFromPEM([]byte(ca)) {
		return peer{}, platform.Plain("the certificate of the test authority is missing")
	}
	return p, nil
}

var errPrint = errors.New("the certificate has a different fingerprint")

// config is sslmode=verify-full, and also wants exactly the certificate of the run.
func (p peer) config() *tls.Config {
	now := time.Now
	if !p.clock.IsZero() {
		now = func() time.Time { return p.clock }
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: p.roots, ServerName: p.name, Time: now,
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.VerifiedChains) == 0 || fingerprint(s.PeerCertificates[0].Raw) != p.print {
				return errPrint
			}
			return nil
		}}
}

func wrongPeer(err error) bool {
	_, ok := errors.AsType[*tls.CertificateVerificationError](err)
	return ok || errors.Is(err, errPrint)
}

// noRule is the refusal before the password. The address is the one that the server
// sees.
var noRule = regexp.MustCompile(`^no pg_hba\.conf entry for host "([^"]+)", user "[^"]*", database "[^"]*", (no encryption|SSL encryption)\z`)

func refusal(code, message string) (Outcome, netip.Addr) {
	m := noRule.FindStringSubmatch(message)
	if code != "28000" || m == nil {
		return Unknown, netip.Addr{}
	}
	seen, _ := netip.ParseAddr(m[1])
	if m[2] == "no encryption" {
		return NeedsTLS, seen.Unmap()
	}
	return Denied, seen.Unmap()
}

// knock starts a connection, and stops before the password. So it needs no secret,
// also without TLS and on the second computer.
func (p peer) knock(ctx context.Context, dial Dial, encrypted bool) (Outcome, netip.Addr, error) {
	none := netip.Addr{}
	ctx, cancel := context.WithTimeout(ctx, connectTime)
	defer cancel()
	conn, err := dial(ctx, "tcp4", p.address)
	if err != nil {
		return Unreachable, none, err
	}
	defer func() { conn.Close() }()
	if end, ok := ctx.Deadline(); ok {
		conn.SetDeadline(end)
	}
	if encrypted {
		request, err := (&pgproto3.SSLRequest{}).Encode(nil)
		if err != nil {
			return Unknown, none, err
		}
		if _, err := conn.Write(request); err != nil {
			return Unreachable, none, err
		}
		var answer [1]byte
		if _, err := io.ReadFull(conn, answer[:]); err != nil {
			return Unreachable, none, err
		}
		switch answer[0] {
		case 'S':
		case 'N':
			return NoTLS, none, nil
		default:
			return Unknown, none, nil
		}
		secure := tls.Client(conn, p.config())
		if err := secure.HandshakeContext(ctx); wrongPeer(err) {
			return WrongPeer, none, err
		} else if err != nil {
			return Unknown, none, err
		}
		conn = secure
	}
	front := pgproto3.NewFrontend(conn, conn)
	front.Send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": "postgres", "database": "postgres"}})
	if err := front.Flush(); err != nil {
		return Unknown, none, err
	}
	m, err := front.Receive()
	if err != nil {
		return Unknown, none, err
	}
	switch m := m.(type) {
	case *pgproto3.ErrorResponse:
		o, seen := refusal(m.Code, m.Message)
		return o, seen, nil
	case pgproto3.AuthenticationResponseMessage:
		return AsksPassword, none, nil // Also for a login without a password.
	}
	return Unknown, none, nil
}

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
func (p peer) login(ctx context.Context, dial Dial, password string) (s session, o Outcome, seen netip.Addr, err error) {
	conn, s, o, seen, err := p.open(ctx, dial, password)
	if err == nil {
		conn.Close(context.WithoutCancel(ctx))
	}
	return s, o, seen, err
}

// connection is one that stays open after its login.
type connection = *pgx.Conn

// open is login, but the connection stays open. After an error there is none.
func (p peer) open(ctx context.Context, dial Dial, password string) (conn connection, s session, o Outcome, seen netip.Addr, err error) {
	host, number, err := net.SplitHostPort(p.address)
	if err != nil {
		return nil, s, Unknown, seen, err
	}
	// The settings PG... of this computer cannot replace a value from here.
	c, err := pgx.ParseConfig("host=" + host + " port=" + number + " user=postgres dbname=postgres sslmode=verify-full channel_binding=require")
	if err != nil {
		return nil, s, Unknown, seen, platform.Plain("the client has no usable settings. Look at the variables PG... of this computer")
	}
	c.Password, c.TLSConfig, c.Fallbacks, c.ConnectTimeout = password, p.config(), nil, connectTime
	c.DialFunc = func(ctx context.Context, _, address string) (net.Conn, error) { return dial(ctx, "tcp4", address) }
	c.LookupFunc = func(context.Context, string) ([]string, error) { return []string{host}, nil }
	c.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	ctx, cancel := context.WithTimeout(ctx, 2*connectTime)
	defer cancel()
	conn, err = pgx.ConnectConfig(ctx, c)
	if err != nil {
		o, seen = Unknown, netip.Addr{}
		if e, ok := errors.AsType[*pgconn.PgError](err); ok {
			if o, seen = refusal(e.Code, e.Message); e.Code == "28P01" {
				o = WrongPassword
			}
		} else if wrongPeer(err) {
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
