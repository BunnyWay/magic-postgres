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
	"syscall"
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
				done <- serve(ctx, options{listen: at, address: "127.0.0.1", only: c.only, trust: file, life: 5 * time.Minute, port: app.Listener.Addr().(*net.TCPAddr).Port,
					hook: "127.0.0.1:0"}, io.Discard)
			}()
			defer func() {
				if cancel(); <-done != nil {
					t.Error("the program did not end normally")
				}
			}()
			var trust []byte
			for len(trust) == 0 && ctx.Err() == nil { // The file is empty for a moment.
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

// TestAway closes the directory, and opens it again with the same certificate. The webhook works
// all the time, and keeps only real events.
func TestAway(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	dir := t.TempDir()
	var at [2]string
	for i := range at {
		free, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		at[i] = free.Addr().String()
		free.Close()
	}
	o := options{listen: at[0], hook: at[1], address: "127.0.0.1", only: "127.0.0.1", life: time.Minute, port: 1,
		trust: filepath.Join(dir, "trust.pem"), events: filepath.Join(dir, "events"), path: filepath.Join(dir, "path")}
	done := make(chan error, 1)
	go func() { done <- serve(ctx, o, io.Discard) }()
	defer func() {
		if cancel(); <-done != nil {
			t.Error("the program did not end normally")
		}
	}()
	roots := x509.NewCertPool()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: roots}}}
	directory := func(want bool) {
		t.Helper()
		for ctx.Err() == nil {
			if trust, err := os.ReadFile(o.trust); err == nil {
				roots.AppendCertsFromPEM(trust)
			}
			r, err := client.Get("https://" + at[0] + wfe.DirectoryPath)
			if err == nil {
				r.Body.Close()
			}
			if (err == nil) == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("the directory did not become open=%t", want)
	}
	post := func(path, body string, want int) {
		t.Helper()
		r, err := client.Post("https://"+at[1]+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if r.Body.Close(); r.StatusCode != want {
			t.Errorf("%s %s: %d", path, body, r.StatusCode)
		}
	}
	const event = `{"event": "certificate_failed", "code": "MP612", "message": "x"}`
	directory(true)
	secret, err := os.ReadFile(o.path)
	if err != nil || len(secret) < 26 {
		t.Fatal(err)
	}
	for range 2 { // The same signal can come two times.
		syscall.Kill(os.Getpid(), syscall.SIGUSR1)
		directory(false)
	}
	post("/"+string(secret), event, http.StatusOK)
	post("/other", event, http.StatusNotFound)
	post("/"+string(secret), `{"event": "certificate_failed\nx", "code": "MP612"}`, http.StatusBadRequest)
	for range 2 {
		syscall.Kill(os.Getpid(), syscall.SIGUSR2)
		directory(true)
	}
	if text, err := os.ReadFile(o.events); err != nil || strings.Count(string(text), "\n") != 1 || !strings.HasPrefix(string(text), "certificate_failed MP612 ") {
		t.Errorf("%q %v", text, err)
	}
}
