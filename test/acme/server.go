// Package acme is a stand-in for a public authority: Pebble, the test authority
// of Let's Encrypt, in the test process. It checks names over HTTP, as a real
// one does, but only on this computer.
package acme

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/letsencrypt/pebble/v2/ca"
	"github.com/letsencrypt/pebble/v2/db"
	"github.com/letsencrypt/pebble/v2/va"
	"github.com/letsencrypt/pebble/v2/wfe"
	"github.com/miekg/dns"
)

const (
	// Host is the name of this computer in a container.
	Host = "host.docker.internal"

	// Short is a profile with a life of ShortLife, and Long has 90 days.
	Short     = "short"
	Long      = "long"
	ShortLife = 40 * time.Second
)

// Server is one authority. It knows only one domain.
type Server struct {
	// Directory is its address for a container.
	Directory string
	// Trust has the certificates for the connection to the authority, and for
	// its certificates. Root has only the second one.
	Trust, Root []byte

	http   *http.Server
	others []io.Closer

	mu     sync.Mutex
	reach  func() (string, error)
	down   bool
	held   chan struct{}
	calls  []string
	checks int
	// accounts has the address of the account in each answer.
	accounts map[string]bool
}

// Start opens the authority on a free port of all addresses, because a
// container must connect. It checks "domain" at the address from "reach".
func Start(domain string, reach func() (string, error)) (*Server, error) {
	// Pebble has no other way for these. Without the first one, it refuses a
	// random part of the good requests.
	os.Setenv("PEBBLE_WFE_NONCEREJECT", "0")
	os.Setenv("PEBBLE_VA_NOSLEEP", "1")
	s := &Server{reach: reach, accounts: map[string]bool{}}
	door, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	names, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		return nil, err
	}
	s.others = []io.Closer{door, names}
	go s.forward(door)
	go func() { _ = (&dns.Server{Listener: names, Handler: resolver(domain)}).ActivateAndServe() }()

	quiet := log.New(io.Discard, "", 0)
	store := db.NewMemoryStore()
	authority := ca.New(quiet, store, "", "ecdsa", 0, 1, map[string]ca.Profile{
		Short: {Description: "seconds", ValidityPeriod: uint64(ShortLife / time.Second)},
		Long:  {Description: "90 days", ValidityPeriod: 90 * 24 * 3600}})
	checks := va.New(quiet, door.Addr().(*net.TCPAddr).Port, 1, true, names.Addr().String(), store)
	front := wfe.New(quiet, store, checks, authority, nil, true, false, 0, 0)

	pair, own, err := certificate()
	if err != nil {
		return nil, err
	}
	s.Root = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authority.GetRootCert(0).Cert.Raw})
	s.Trust = append(bytes.Clone(own), s.Root...)
	s.Directory = fmt.Sprintf("https://%s:%d%s", Host, listener.Addr().(*net.TCPAddr).Port, wfe.DirectoryPath)
	s.http = &http.Server{Handler: s.wrap(front.Handler()), ErrorLog: quiet, TLSConfig: &tls.Config{Certificates: []tls.Certificate{pair}}}
	go s.http.ServeTLS(listener, "", "")
	return s, nil
}

// Close stops everything, and cuts all connections.
func (s *Server) Close() {
	s.http.Close()
	for _, o := range s.others {
		o.Close()
	}
}

// Down makes the authority refuse all requests.
func (s *Server) Down(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

// Hold makes each request wait until the answer is called.
func (s *Server) Hold() (release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := make(chan struct{})
	s.held = held
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.held = nil
		close(held)
	}
}

// Calls counts all requests, also the refused ones.
func (s *Server) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

// Orders counts the certificates that somebody asked for, Checks the
// connections to port 80, and Accounts the different accounts.
func (s *Server) Orders() (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if c == "/order-plz" {
			n++
		}
	}
	return n
}

func (s *Server) Checks() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checks
}

func (s *Server) Accounts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.accounts)
}

func (s *Server) wrap(real http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls = append(s.calls, r.URL.Path)
		held := s.held
		s.mu.Unlock()
		if held != nil {
			select {
			case <-held:
			case <-r.Context().Done():
				return
			}
		}
		s.mu.Lock()
		down := s.down
		s.mu.Unlock()
		if down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		real.ServeHTTP(w, r)
		if r.URL.Path == "/sign-me-up" {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.accounts[w.Header().Get("Location")] = true
		}
	})
}

// forward leads port 80 of the domain to the container of the test.
func (s *Server) forward(door net.Listener) {
	for {
		in, err := door.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.checks++
		s.mu.Unlock()
		go func() {
			defer in.Close()
			address, err := s.reach()
			if err != nil {
				return
			}
			out, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(context.Background(), "tcp", address)
			if err != nil {
				return
			}
			defer out.Close()
			go func() {
				defer out.Close()
				io.Copy(out, in)
			}()
			io.Copy(in, out)
		}()
	}
}

// resolver finds the domain on this computer, and nothing else.
func resolver(domain string) dns.Handler {
	return dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(q)
		if name := q.Question[0].Name; strings.EqualFold(name, domain+".") && q.Question[0].Qtype == dns.TypeA {
			m.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeA, Class: dns.ClassINET}, A: net.IPv4(127, 0, 0, 1)}}
		}
		_ = w.WriteMsg(m)
	})
}

// certificate is for the server of the authority itself.
func certificate() (pair tls.Certificate, own []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return pair, nil, err
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test directory"}, DNSNames: []string{Host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		return pair, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
