// Command authority is Pebble, the test authority of Let's Encrypt, as a program for an
// app on Magic Containers. Its certificates live some minutes, so a test can see a renewal.
//
// Its endpoint is public, so it connects only to port 80 of the one address in -only. If
// not, anybody could make it ask private services, and read their answers in the errors.
// It has no way to skip the check of port 80. It is a separate program because its source is one file: each file goes to the
// container in small parts.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"flag"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path"
	"syscall"
	"time"

	"github.com/letsencrypt/pebble/v2/acme"
	"github.com/letsencrypt/pebble/v2/ca"
	"github.com/letsencrypt/pebble/v2/db"
	"github.com/letsencrypt/pebble/v2/va"
	"github.com/letsencrypt/pebble/v2/wfe"
)

// profile has the name of the one that the image orders for an IP address.
const profile = "shortlived"

type options struct {
	listen, address, only, trust string
	life                         time.Duration
	// port is what the authority checks. Only a test changes it.
	port int
}

func main() {
	o := options{port: 80}
	flag.StringVar(&o.listen, "listen", ":14000", "where the directory listens")
	flag.StringVar(&o.address, "address", "", "the IP address or the name that the image uses for the directory")
	flag.StringVar(&o.only, "only", "", "the IP address of the database: the only one that the authority checks")
	flag.StringVar(&o.trust, "trust", "trust.pem", "gets the certificates that the image must trust, when the directory listens")
	flag.DurationVar(&o.life, "life", 5*time.Minute, "the life of a certificate")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, o, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

// serve works until the context ends. Each start has new roots and no accounts.
func serve(ctx context.Context, o options, out io.Writer) error {
	only, err := netip.ParseAddr(o.only)
	if o.address == "" || err != nil || o.life < time.Second {
		return errors.New("-address or -only is missing or wrong, or -life is too short")
	}
	// Pebble has no other way for these. The first one accepts each name without a check.
	os.Unsetenv("PEBBLE_VA_ALWAYS_VALID")
	os.Setenv("PEBBLE_VA_NOSLEEP", "1")
	os.Setenv("PEBBLE_WFE_NONCEREJECT", "0") // If not, it refuses a random part of the good requests.
	os.Setenv("PEBBLE_AUTHZREUSE", "0")      // If not, it skips the check of port 80 in half of the renewals. Now in 1 of 100.

	l := log.New(out, "", log.LstdFlags|log.LUTC)
	store := db.NewMemoryStore()
	authority := ca.New(l, store, "", "ecdsa", 0, 1, map[string]ca.Profile{
		profile: {Description: o.life.String(), ValidityPeriod: uint64(o.life / time.Second)}})
	front := wfe.New(l, store, va.New(l, o.port, 443, true, "", store), authority, nil, true, false, 0, 0)

	pair, err := own(o.address)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", o.listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	var trust []byte
	for _, der := range [][]byte{pair.Certificate[0], authority.GetRootCert(0).Cert.Raw} {
		trust = append(trust, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	if err := os.WriteFile(o.trust, trust, 0o600); err != nil {
		return err
	}
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	l.Printf("directory: https://%s%s, life: %s", net.JoinHostPort(o.address, port), wfe.DirectoryPath, o.life)

	s := &http.Server{Handler: guard(front.Handler(), store, only.String()), ErrorLog: l, TLSConfig: &tls.Config{Certificates: []tls.Certificate{pair}}}
	defer context.AfterFunc(ctx, func() { s.Close() })()
	if err := s.ServeTLS(listener, "", ""); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// guard refuses each challenge for a different name, or for a different port than 80. Only a
// request to a challenge makes Pebble connect to somebody, and it reads the challenge from
// the same store.
func guard(next http.Handler, store *db.MemoryStore, only string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c := store.GetChallengeByID(path.Base(r.URL.Path)); c != nil && (c.Type != acme.ChallengeHTTP01 || c.Authz.Identifier.Value != only) {
			http.Error(w, "this authority is for port 80 of one address", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// own is the certificate of the directory itself.
func own(address string) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test directory"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(address); ip != nil {
		c.IPAddresses = []net.IP{ip}
	} else {
		c.DNSNames = []string{address}
	}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, err
}
