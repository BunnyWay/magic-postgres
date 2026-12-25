package tls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"time"
)

// certificateLife is longer than the longest run with its deployment.
const certificateLife = 3 * time.Hour

// serverName is reserved, so it never exists in DNS and no public authority signs it.
func serverName(run string) string { return "db-" + run + ".test" }

// pair is a certificate for one name, from an authority for only this name. The key of
// the authority exists only in newPair, so nobody can sign a second certificate.
type pair struct{ ca, certificate, key, print string }

func newPair(name string, now time.Time) (p pair, err error) {
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return p, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return p, err
	}
	from, to := now.Add(-time.Hour), now.Add(certificateLife)
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "magic-postgres test " + name},
		NotBefore: from, NotAfter: to, KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		PermittedDNSDomainsCritical: true, PermittedDNSDomains: []string{name}}
	ca, err := x509.CreateCertificate(rand.Reader, root, root, authority.Public(), authority)
	if err != nil {
		return p, err
	}
	if root, err = x509.ParseCertificate(ca); err != nil {
		return p, err
	}
	leaf, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: from, NotAfter: to, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
		root, key.Public(), authority)
	if err != nil {
		return p, err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return p, err
	}
	return pair{block("CERTIFICATE", ca), block("CERTIFICATE", leaf), block("PRIVATE KEY", private), fingerprint(leaf)}, nil
}

// block has no line break at the end, so the last line in .env has the closing quote.
func block(kind string, der []byte) string {
	return strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})))
}

// fingerprint has the form of openssl and of the image.
func fingerprint(der []byte) string {
	return strings.ReplaceAll(fmt.Sprintf("% X", sha256.Sum256(der)), " ", ":")
}
