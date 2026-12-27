package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/letsencrypt/pebble/v2/wfe"
	"github.com/mholt/acmez/v3"
	"github.com/mholt/acmez/v3/acme"
)

// answer is port 80 of the app.
type answer struct {
	text  string
	asked atomic.Int32
}

func (a *answer) Present(_ context.Context, c acme.Challenge) error {
	if a.text == "" {
		a.text = c.KeyAuthorization
	}
	return nil
}
func (a *answer) CleanUp(context.Context, acme.Challenge) error { return nil }
func (a *answer) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	a.asked.Add(1)
	io.WriteString(w, a.text)
}

// refused is the text of the guard. Pebble has other errors with the same code.
const refused = "port 80 of one address"

// TestAuthority gets a certificate with a short life, none with a wrong answer, and makes no
// connection to a different address or port, also if this one would give the correct answer.
func TestAuthority(t *testing.T) {
	for _, c := range []struct{ name, only, kind, text, want string }{
		{"good", "127.0.0.1", acme.ChallengeTypeHTTP01, "", ""},
		{"wrong answer", "127.0.0.1", acme.ChallengeTypeHTTP01, "wrong", "unauthorized"},
		{"different address", "127.0.0.2", acme.ChallengeTypeHTTP01, "", refused},
		{"different port", "127.0.0.1", acme.ChallengeTypeTLSALPN01, "", refused},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("PEBBLE_VA_ALWAYS_VALID", "1") // The program must ignore it.
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			a := &answer{text: c.text}
			app := httptest.NewServer(a)
			defer app.Close()
			free, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			at, file := free.Addr().String(), filepath.Join(t.TempDir(), "trust.pem")
			free.Close()
			done := make(chan error, 1)
			go func() {
				done <- serve(ctx, options{at, "127.0.0.1", c.only, file, 5 * time.Minute, app.Listener.Addr().(*net.TCPAddr).Port}, io.Discard)
			}()
			defer func() {
				if cancel(); <-done != nil {
					t.Error("the program did not end normally")
				}
			}()
			var trust []byte
			for trust == nil && ctx.Err() == nil {
				time.Sleep(10 * time.Millisecond)
				trust, _ = os.ReadFile(file)
			}
			roots := x509.NewCertPool()
			if !roots.AppendCertsFromPEM(trust) {
				t.Fatal("no certificates to trust")
			}
			key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			client := acmez.Client{ChallengeSolvers: map[string]acmez.Solver{c.kind: a},
				Client: &acme.Client{Directory: "https://" + at + wfe.DirectoryPath,
					HTTPClient: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}}}
			account, err := client.NewAccount(ctx, acme.Account{PrivateKey: key, TermsOfServiceAgreed: true})
			if err != nil {
				t.Fatal(err)
			}
			leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			der, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}, leafKey)
			csr, _ := x509.ParseCertificateRequest(der)
			order, err := acmez.OrderParametersFromCSR(account, csr)
			if err != nil {
				t.Fatal(err)
			}
			order.Profile = profile
			chains, err := client.ObtainCertificate(ctx, order)
			if asked := a.asked.Load(); (asked > 0) != (c.want != refused) {
				t.Errorf("the authority sent %d requests to the app", asked)
			}
			if c.want != "" {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("want a refusal with %q, and not: %v", c.want, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			first, rest := pem.Decode(chains[0].ChainPEM)
			leaf, err := x509.ParseCertificate(first.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			others := x509.NewCertPool()
			others.AppendCertsFromPEM(rest)
			if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: others, DNSName: "127.0.0.1"}); err != nil {
				t.Error(err)
			}
			if life := leaf.NotAfter.Sub(leaf.NotBefore).Round(5 * time.Second); life != 5*time.Minute {
				t.Errorf("the life is %s", life)
			}
		})
	}
}
