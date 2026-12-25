package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strconv"
	"syscall"
	"time"
)

// TLS describes how Postgres accepts connections over the network.
type TLS struct {
	// File has the certificate and its key. Without it, the configuration of the
	// customer decides about TLS.
	File string
	// Public makes Postgres listen on all addresses, and not only on localhost.
	// Without a file, it has no effect.
	Public bool
}

// options are for the network. The customer cannot replace them.
func (t TLS) options() [][2]string {
	if t.File == "" {
		return [][2]string{{"listen_addresses", "localhost"}}
	}
	listen := "localhost"
	if t.Public {
		listen = "*"
	}
	return [][2]string{
		{"listen_addresses", listen},
		{"ssl", "on"},
		{"ssl_cert_file", t.File},
		{"ssl_key_file", t.File},
		// With this option, a file of the customer can select other certificates.
		{"ssl_sni", "off"},
	}
}

// Rules replaces the access rules, and makes Postgres read them and its
// certificate again. It does not wait. Open connections continue.
func (s *Server) Rules(r *Running, rules string) error {
	if err := s.write("pg_hba.conf", rules); err != nil {
		return err
	}
	return r.Reload()
}

// Reload makes Postgres read its files again, also the certificate.
func (r *Running) Reload() error { return r.cmd.Process.Signal(syscall.SIGHUP) }

// Certificate returns the certificate that Postgres shows to a client now. It
// does not log in.
func (r *Running) Certificate(ctx context.Context) (*x509.Certificate, error) {
	return shown(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(int(r.port))))
}

// errNoTLS means that the server does not have a certificate that works.
var errNoTLS = errors.New("Postgres does not accept TLS")

func shown(ctx context.Context, address string) (*x509.Certificate, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	// The SSLRequest of the Postgres protocol: the length, and a fixed code.
	if _, err := c.Write([]byte{0, 0, 0, 8, 4, 210, 22, 47}); err != nil {
		return nil, err
	}
	// One byte only, because the next ones belong to TLS.
	answer := make([]byte, 1)
	if _, err := c.Read(answer); err != nil {
		return nil, err
	}
	if answer[0] != 'S' {
		return nil, errNoTLS
	}
	// The caller compares the certificate itself, and nothing secret goes over
	// this connection.
	secure := tls.Client(c, &tls.Config{InsecureSkipVerify: true})
	if err := secure.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	return secure.ConnectionState().PeerCertificates[0], nil
}
