package tlsconfig

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net"
	"sync"
	"testing"
	"time"
)

// now is the moment of most tests.
var now = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

func blocks(kind string, all ...[]byte) []byte {
	var b bytes.Buffer
	for _, der := range all {
		_ = pem.Encode(&b, &pem.Block{Type: kind, Bytes: der})
	}
	return b.Bytes()
}

func newKey(t testing.TB) crypto.Signer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func keyPEM(t testing.TB, key crypto.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return blocks("PRIVATE KEY", der)
}

// authority signs certificates inside the test. It implements Issuer.
type authority struct {
	t            testing.TB
	key          crypto.Signer
	root, middle *x509.Certificate

	mu sync.Mutex
	// asked counts the requests.
	asked int
	// last is the newest request.
	last Request
	// change edits the next certificates, and fail refuses them.
	change func(*x509.Certificate)
	fail   error
	// wait blocks each request until the context ends.
	wait bool
	// clock is the time of the authority.
	clock func() time.Time
	// lifetime of the certificates.
	lifetime time.Duration
}

func newAuthority(t testing.TB) *authority {
	t.Helper()
	a := &authority{t: t, key: newKey(t), clock: func() time.Time { return now }, lifetime: 160 * time.Hour}
	ca := func(name string, parent *x509.Certificate, public crypto.PublicKey, signer crypto.Signer) *x509.Certificate {
		c := &x509.Certificate{Subject: pkix.Name{CommonName: name}, NotBefore: now.Add(-day), NotAfter: now.Add(3650 * day),
			KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true}
		if parent == nil {
			parent = c
		}
		der, err := x509.CreateCertificate(rand.Reader, c, parent, public, signer)
		if err != nil {
			t.Fatal(err)
		}
		c, err = x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	rootKey := newKey(t)
	a.root = ca("Test root", nil, rootKey.Public(), rootKey)
	a.middle = ca("Test authority", a.root, a.key.Public(), rootKey)
	return a
}

func (a *authority) roots() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(a.root)
	return pool
}

// sign makes a chain for a public key.
func (a *authority) sign(public crypto.PublicKey, c *x509.Certificate) []byte {
	a.t.Helper()
	der, err := x509.CreateCertificate(rand.Reader, c, a.middle, public, a.key)
	if err != nil {
		a.t.Fatal(err)
	}
	return blocks("CERTIFICATE", der, a.middle.Raw)
}

func leaf(names ...string) *x509.Certificate {
	c := &x509.Certificate{NotBefore: now.Add(-time.Hour), NotAfter: now.Add(90 * day),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			c.IPAddresses = append(c.IPAddresses, ip)
		} else {
			c.DNSNames = append(c.DNSNames, n)
		}
	}
	return c
}

func (a *authority) Issue(ctx context.Context, r Request) ([]byte, error) {
	a.mu.Lock()
	a.asked, a.last = a.asked+1, r
	change, fail, wait := a.change, a.fail, a.wait
	a.mu.Unlock()
	if wait {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if fail != nil {
		return nil, fail
	}
	csr, err := x509.ParseCertificateRequest(r.CSR)
	if err != nil {
		return nil, err
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, err
	}
	c := leaf()
	c.DNSNames, c.IPAddresses = csr.DNSNames, csr.IPAddresses
	c.NotBefore, c.NotAfter = a.clock().Add(-time.Hour), a.clock().Add(a.lifetime-time.Hour)
	if change != nil {
		change(c)
	}
	return a.sign(csr.PublicKey, c), nil
}

func (a *authority) requests() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked
}
