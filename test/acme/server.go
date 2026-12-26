// Package acme is a stand-in for a public authority: Pebble, the test authority
// of Let's Encrypt, in the test process. It checks each name over HTTP, as a real
// one does, but always at the container of the test. So a name can be a public
// address, and nobody connects to it.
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
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/letsencrypt/pebble/v2/ca"
	"github.com/letsencrypt/pebble/v2/db"
	"github.com/letsencrypt/pebble/v2/va"
	"github.com/letsencrypt/pebble/v2/wfe"
)

// Host is the name of this computer in a container.
const Host = "host.docker.internal"

// Server is one authority. It knows each name.
type Server struct {
	// Directory is its address for a container.
	Directory string
	// Trust has the certificates for the connection to the authority, and for
	// its certificates. Root has only the second one.
	Trust, Root []byte

	http *http.Server

	mu     sync.Mutex
	reach  func() (string, error)
	down   bool
	held   chan struct{}
	calls  []string
	checks int
	// open has the checks that nobody asked for yet, by their path.
	open map[string]challenge
	// accounts has the address of the account in each answer.
	accounts map[string]bool
}

type challenge struct{ name, token string }

// Start opens the authority on a free port of all addresses, because a
// container must connect. Its certificates have this life. It checks all names at
// the address from "reach".
func Start(life time.Duration, reach func() (string, error)) (*Server, error) {
	// Pebble has no other way for these. Without the first one, it refuses a
	// random part of the good requests. With the second one, it leaves the checks
	// to this package.
	os.Setenv("PEBBLE_WFE_NONCEREJECT", "0")
	os.Setenv("PEBBLE_VA_ALWAYS_VALID", "1")
	s := &Server{reach: reach, open: map[string]challenge{}, accounts: map[string]bool{}}
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		return nil, err
	}
	quiet := log.New(io.Discard, "", 0)
	store := db.NewMemoryStore()
	// The name is the one of Let's Encrypt.
	authority := ca.New(quiet, store, "", "ecdsa", 0, 1, map[string]ca.Profile{
		"shortlived": {Description: "of the test", ValidityPeriod: uint64(life / time.Second)}})
	front := wfe.New(quiet, store, va.New(quiet, 0, 0, true, "", store), authority, nil, true, false, 0, 0)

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
func (s *Server) Close() { s.http.Close() }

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
		if refusal := s.check(r.URL.Path); refusal != "" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, `{"type":"urn:ietf:params:acme:error:%s","status":403}`, refusal)
			return
		}
		got := httptest.NewRecorder()
		real.ServeHTTP(got, r)
		s.learn(r.URL.Path, got)
		for k, v := range got.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(got.Code)
		w.Write(got.Body.Bytes())
	})
}

// learn reads the answers of Pebble.
func (s *Server) learn(path string, got *httptest.ResponseRecorder) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if path == "/sign-me-up" {
		s.accounts[got.Header().Get("Location")] = true
	}
	var a struct {
		Identifier struct{ Value string }
		Challenges []struct{ Type, URL, Token string }
	}
	if !strings.HasPrefix(path, "/authZ/") || json.Unmarshal(got.Body.Bytes(), &a) != nil {
		return
	}
	for _, c := range a.Challenges {
		if u, err := url.Parse(c.URL); err == nil && c.Type == "http-01" {
			s.open[u.Path] = challenge{a.Identifier.Value, c.Token}
		}
	}
}

// check looks at port 80 before Pebble hears that the answer is ready. It returns
// the type of the problem, or nothing.
func (s *Server) check(path string) (refusal string) {
	s.mu.Lock()
	c, asked := s.open[path]
	if asked {
		s.checks++
	}
	s.mu.Unlock()
	if !asked {
		return ""
	}
	address, err := s.reach()
	if err != nil {
		return "connection"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/.well-known/acme-challenge/"+c.token, nil)
	if err != nil {
		return "connection"
	}
	r.Host = c.name
	answer, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(r)
	if err != nil {
		return "connection"
	}
	defer answer.Body.Close()
	if text, _ := io.ReadAll(io.LimitReader(answer.Body, 1<<10)); answer.StatusCode != http.StatusOK || !strings.HasPrefix(string(text), c.token+".") {
		return "unauthorized"
	}
	return ""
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
