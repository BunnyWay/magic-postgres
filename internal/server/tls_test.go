package server

import (
	"net"
	"slices"
	"strings"
	"testing"
)

func last(options [][2]string, name string) (value string) {
	for _, o := range options {
		if o[0] == name {
			value = o[1]
		}
	}
	return value
}

// TestTLSOptions shows that Postgres never listens outside without TLS, and
// that the customer cannot change this.
func TestTLSOptions(t *testing.T) {
	s := &Server{Args: []string{"-c", "ssl=off", "-c", "listen_addresses=*"}, Extra: "ssl = off"}
	for _, c := range []struct {
		tls         TLS
		listen, ssl string
	}{
		{TLS{}, "localhost", ""},
		{TLS{Public: true}, "localhost", ""},
		{TLS{File: "/run/x.pem"}, "localhost", "on"},
		{TLS{File: "/run/x.pem", Public: true}, "*", "on"},
	} {
		s.TLS = c.tls
		all := s.fixed()
		if got := last(all, "listen_addresses"); got != c.listen {
			t.Errorf("%+v: listens on %q", c.tls, got)
		}
		if got := last(all, "ssl"); got != c.ssl {
			t.Errorf("%+v: ssl is %q", c.tls, got)
		}
		if last(all, "ssl_cert_file") != c.tls.File || last(all, "ssl_key_file") != c.tls.File {
			t.Errorf("%+v: the files are not correct in %v", c.tls, all)
		}
		if c.ssl == "" {
			continue
		}
		args := s.options("/v")
		if slices.Index(args, "ssl=on") < slices.Index(args, "ssl=off") {
			t.Errorf("%+v: the customer turns TLS off with the command", c.tls)
		}
		if config := s.configuration("/v"); strings.LastIndex(config, "\nssl = 'on'") < strings.LastIndex(config, "\nssl = off") {
			t.Errorf("%+v: the customer turns TLS off with a setting", c.tls)
		}
	}
}

// TestCertificateNeedsTLS shows that a refusal of TLS is an error.
func TestCertificateNeedsTLS(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.Read(make([]byte, 8))
		c.Write([]byte("N"))
	}()
	if c, err := shown(t.Context(), l.Addr().String()); err == nil {
		t.Errorf("got %v", c)
	}
}
