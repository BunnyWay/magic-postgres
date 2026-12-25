package tlsconfig

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"net/netip"
	"time"
)

const (
	// selfSignedLife is long, because each new certificate breaks the clients
	// that have a copy of the old one.
	selfSignedLife = 3650 * 24 * time.Hour
	// selfSignedRest is when a new one replaces it.
	selfSignedRest = 30 * 24 * time.Hour
	// skew is for clients with a clock that is a little late.
	skew = time.Hour
)

// inside are the names in the pod. They are only in our own certificate.
var inside = Names{domain: "localhost", addresses: []netip.Addr{netip.AddrFrom4([4]byte{127, 0, 0, 1}), netip.IPv6Loopback()}}

// newSelfSigned makes a certificate for the names, and for the pod. It is not
// an authority. So a client that trusts it trusts only this server.
func newSelfSigned(n Names, now time.Time) (*Material, error) {
	key, err := generate()
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "magic-postgres"},
		NotBefore: now.Add(-skew), NotAfter: now.Add(selfSignedLife),
		DNSNames: append(domains(n), domains(inside)...), IPAddresses: append(ips(n), ips(inside)...),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return nil, because(ReasonCreate, err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, because(ReasonCreate, err)
	}
	return &Material{chain: []*x509.Certificate{c}, key: key}, nil
}

// generate makes a new key. All Postgres clients support this type.
func generate() (crypto.Signer, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, because(ReasonCreate, err)
	}
	return key, nil
}

// request asks for a certificate with exactly these names.
func request(n Names, key crypto.Signer) (Request, error) {
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: domains(n), IPAddresses: ips(n)}, key)
	if err != nil {
		return Request{}, because(ReasonCreate, err)
	}
	return Request{Names: n, CSR: csr}, nil
}
