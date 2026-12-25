package acmecert

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"sync"
	"testing"
	"time"
)

const life = 160 * time.Hour

func newKey(t testing.TB) crypto.Signer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// authority is a test authority with a client library in one. It checks the
// names over HTTP, as a real one does, but only in memory.
type authority struct {
	t         testing.TB
	doors     *doors
	rootKey   crypto.Signer
	key       crypto.Signer
	root, mid *x509.Certificate

	mu sync.Mutex
	// asked has the time of each request.
	asked []time.Time
	last  Order
	// change edits the next certificates, and fail refuses them.
	change func(*x509.Certificate)
	fail   func() error
	// instead replaces the complete work.
	instead func(context.Context, Order, *Challenge) ([]byte, error)
	// signFor replaces the key of the request.
	signFor crypto.PublicKey
}

func newAuthority(t testing.TB) *authority {
	t.Helper()
	a := &authority{t: t, doors: &doors{}, rootKey: newKey(t), key: newKey(t)}
	a.root = a.ca("Test root", nil, a.rootKey.Public())
	a.mid = a.ca("Test authority", a.root, a.key.Public())
	return a
}

func (a *authority) ca(name string, parent *x509.Certificate, public crypto.PublicKey) *x509.Certificate {
	a.t.Helper()
	c := &x509.Certificate{Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().Add(87600 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true}
	if parent == nil {
		parent = c
	}
	der, err := x509.CreateCertificate(rand.Reader, c, parent, public, a.rootKey)
	if err != nil {
		a.t.Fatal(err)
	}
	if c, err = x509.ParseCertificate(der); err != nil {
		a.t.Fatal(err)
	}
	return c
}

// weaken gives the authority a key that Go accepts, but Postgres does not.
func (a *authority) weaken() {
	a.t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		a.t.Fatal(err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.key, a.mid = key, a.ca("Weak authority", a.root, key.Public())
}

func (a *authority) roots() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(a.root)
	return pool
}

func (a *authority) set(edit func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	edit()
}

func (a *authority) requests() []time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]time.Time(nil), a.asked...)
}

func pems(all ...*x509.Certificate) []byte {
	var b bytes.Buffer
	for _, c := range all {
		_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	return b.Bytes()
}

func (a *authority) Obtain(ctx context.Context, o Order, c *Challenge) ([]byte, error) {
	a.mu.Lock()
	a.asked, a.last = append(a.asked, time.Now()), o
	fail, instead := a.fail, a.instead
	a.mu.Unlock()
	if instead != nil {
		return instead(ctx, o, c)
	}
	if fail != nil {
		return nil, fail()
	}
	all := []string{o.Names.Domain()}
	if all[0] == "" {
		all = nil
		for _, ip := range o.Names.Addresses() {
			all = append(all, ip.String())
		}
	}
	for _, name := range all {
		if err := c.Present(ctx, name, token, answer); err != nil {
			return nil, err
		}
		if got, err := a.doors.fetch(ctx, name, token); err != nil || got != answer {
			return nil, errors.Join(errors.New("the check failed"), err)
		}
		c.CleanUp(token)
	}
	return a.sign(o.CSR)
}

func (a *authority) sign(request []byte) ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	csr, err := x509.ParseCertificateRequest(request)
	if err != nil {
		return nil, err
	}
	leaf := &x509.Certificate{NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(life - time.Hour),
		DNSNames: csr.DNSNames, IPAddresses: csr.IPAddresses,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if a.change != nil {
		a.change(leaf)
	}
	public := csr.PublicKey
	if a.signFor != nil {
		public = a.signFor
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, a.mid, public, a.key)
	if err != nil {
		return nil, err
	}
	if leaf, err = x509.ParseCertificate(der); err != nil {
		return nil, err
	}
	return pems(leaf, a.mid), nil
}
