package witness

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/netip"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
)

// Dial opens a connection. The tests replace it, so they never use the network.
type Dial func(ctx context.Context, network, address string) (net.Conn, error)

// Direct is the normal connection, without a proxy.
var Direct Dial = (&net.Dialer{Timeout: ConnectTime}).DialContext

const ConnectTime = 15 * time.Second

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

// Peer is the only server that a client accepts. Nothing here can make the check
// weaker, and there is no second try without it.
type Peer struct {
	Address, Name, Print string
	Roots                *x509.CertPool
	// Clock is set for a certificate after its end, and is a time in its life. All other
	// checks stay. So a client that checks nothing also connects.
	Clock time.Time
}

// NewPeer reads the certificate of the test authority.
func NewPeer(address, name, print, ca string) (Peer, error) {
	p := Peer{Address: address, Name: name, Print: print, Roots: x509.NewCertPool()}
	if name == "" || print == "" || !p.Roots.AppendCertsFromPEM([]byte(ca)) {
		return Peer{}, errors.New("the certificate of the test authority is missing")
	}
	return p, nil
}

var errPrint = errors.New("the certificate has a different fingerprint")

// Config is sslmode=verify-full, and also wants exactly the certificate of the run.
func (p Peer) Config() *tls.Config {
	now := time.Now
	if !p.Clock.IsZero() {
		now = func() time.Time { return p.Clock }
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: p.Roots, ServerName: p.Name, Time: now,
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.VerifiedChains) == 0 || Fingerprint(s.PeerCertificates[0].Raw) != p.Print {
				return errPrint
			}
			return nil
		}}
}

// Different tells if the server is not the one of the run.
func Different(err error) bool {
	_, ok := errors.AsType[*tls.CertificateVerificationError](err)
	return ok || errors.Is(err, errPrint)
}

// noRule is the refusal before the password. The address is the one that the server
// sees.
var noRule = regexp.MustCompile(`^no pg_hba\.conf entry for host "([^"]+)", user "[^"]*", database "[^"]*", (no encryption|SSL encryption)\z`)

// Refusal reads the error of a server.
func Refusal(code, message string) (Outcome, netip.Addr) {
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

// Knock starts a connection, and stops before the password. So it needs no secret,
// also without TLS and on the second computer.
func (p Peer) Knock(ctx context.Context, dial Dial, encrypted bool) (Outcome, netip.Addr, error) {
	none := netip.Addr{}
	ctx, cancel := context.WithTimeout(ctx, ConnectTime)
	defer cancel()
	conn, err := dial(ctx, "tcp4", p.Address)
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
		secure := tls.Client(conn, p.Config())
		if err := secure.HandshakeContext(ctx); Different(err) {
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
		o, seen := Refusal(m.Code, m.Message)
		return o, seen, nil
	case pgproto3.AuthenticationResponseMessage:
		return AsksPassword, none, nil // Also for a login without a password.
	}
	return Unknown, none, nil
}

// Open logs in, and the connection stays open. It sends the password only after the check of
// the certificate. The password is also bound to this certificate, so no computer in the middle
// can use it. After an error there is no connection, and the error has no text of the server.
func (p Peer) Open(ctx context.Context, dial Dial, password string) (*pgx.Conn, Outcome, netip.Addr, error) {
	none := netip.Addr{}
	host, number, err := net.SplitHostPort(p.Address)
	if err != nil {
		return nil, Unknown, none, errors.New("the address of the server is not usable")
	}
	// The settings PG... of this computer cannot replace a value from here.
	c, err := pgx.ParseConfig("host=" + host + " port=" + number + " user=postgres dbname=postgres sslmode=verify-full channel_binding=require")
	if err != nil {
		return nil, Unknown, none, errors.New("the client has no usable settings. Look at the variables PG... of this computer")
	}
	c.Password, c.TLSConfig, c.Fallbacks, c.ConnectTimeout = password, p.Config(), nil, ConnectTime
	c.DialFunc = func(ctx context.Context, _, address string) (net.Conn, error) { return dial(ctx, "tcp4", address) }
	c.LookupFunc = func(context.Context, string) ([]string, error) { return []string{host}, nil }
	c.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	ctx, cancel := context.WithTimeout(ctx, 2*ConnectTime)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, c)
	if err == nil {
		return conn, LoggedIn, none, nil
	}
	o, seen := Unknown, none
	if e, ok := errors.AsType[*pgconn.PgError](err); ok {
		if o, seen = Refusal(e.Code, e.Message); e.Code == "28P01" {
			o = WrongPassword
		}
	} else if Different(err) {
		o = WrongPeer
	} else if e, ok := errors.AsType[*net.OpError](err); ok && e.Op == "dial" {
		o = Unreachable
	}
	return nil, o, seen, errors.New("the login ended with " + string(o))
}

// ClientQuery asks the server for the address of the client.
const ClientQuery = "select coalesce(host(inet_client_addr()), '')"

// login is a complete login with a query. The address is the one that the server sees.
func (p Peer) login(ctx context.Context, dial Dial, password string) (Outcome, netip.Addr) {
	conn, o, seen, err := p.Open(ctx, dial, password)
	if err != nil {
		return o, seen
	}
	defer conn.Close(context.WithoutCancel(ctx))
	ctx, cancel := context.WithTimeout(ctx, ConnectTime)
	defer cancel()
	var client string
	if conn.QueryRow(ctx, ClientQuery).Scan(&client) != nil {
		return Unknown, netip.Addr{}
	}
	seen, _ = netip.ParseAddr(client)
	return LoggedIn, seen.Unmap()
}
