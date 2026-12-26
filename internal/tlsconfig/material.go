package tlsconfig

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// Material is a certificate with its private key. Each value passed the same
// checks, from any source. It never prints the key.
type Material struct {
	// chain starts with the certificate of the server.
	chain []*x509.Certificate
	key   crypto.Signer
}

// Parse checks a certificate and its key, both in PEM form. The certificates of
// the authority can follow the one of the server.
//
// It refuses what Postgres or its clients would refuse later, because Postgres
// does not start with a certificate that it cannot load.
func Parse(certificate, key []byte, now time.Time) (*Material, error) {
	if bytes.Contains(certificate, []byte("PRIVATE KEY-----")) {
		return nil, problem(ReasonKeyInside, "")
	}
	m, err := parse(certificate, key)
	if err != nil {
		return nil, err
	}
	if err := m.Valid(now); err != nil {
		return nil, err
	}
	return m, nil
}

// decode reads the content of our own file. It can be expired.
func decode(content []byte) (*Material, error) { return parse(content, content) }

func parse(certificate, key []byte) (*Material, error) {
	m := &Material{}
	found, err := split(certificate)
	if err != nil {
		return nil, err
	}
	for _, b := range found {
		if b.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, &Problem{ReasonNotPEM, "the image cannot read a certificate", err}
		}
		m.chain = append(m.chain, c)
	}
	if len(m.chain) == 0 {
		return nil, problem(ReasonNotPEM, "there is no certificate")
	}
	if m.key, err = parseKey(key); err != nil {
		return nil, err
	}
	if !same(m.key.Public(), m.chain[0].PublicKey) {
		return nil, problem(ReasonMismatch, "")
	}
	if err := m.strong(); err != nil {
		return nil, err
	}
	if c := m.chain[0]; !forServer(c) {
		return nil, problem(ReasonNotServer, "")
	}
	// The last check uses the form that Postgres reads.
	if _, err := tls.X509KeyPair(m.encode(), m.encode()); err != nil {
		return nil, problem(ReasonMismatch, "")
	}
	return m, nil
}

// split finds all parts of a PEM text. The library skips a damaged part without
// an error, so this counts them.
func split(text []byte) (found []*pem.Block, err error) {
	begins := bytes.Count(text, []byte("-----BEGIN "))
	for {
		b, rest := pem.Decode(text)
		if b == nil {
			break
		}
		found, text = append(found, b), rest
	}
	if len(found) != begins {
		return nil, problem(ReasonNotPEM, "a part is damaged or not complete")
	}
	return found, nil
}

func parseKey(text []byte) (crypto.Signer, error) {
	found, err := split(text)
	if err != nil {
		return nil, err
	}
	found = slices.DeleteFunc(found, func(b *pem.Block) bool { return !strings.HasSuffix(b.Type, "PRIVATE KEY") })
	if len(found) != 1 {
		return nil, problem(ReasonNotPEM, "there must be one private key")
	}
	b := found[0]
	if b.Type == "ENCRYPTED PRIVATE KEY" || strings.Contains(b.Headers["Proc-Type"], "ENCRYPTED") {
		return nil, problem(ReasonKeyLocked, "")
	}
	var key any
	switch b.Type {
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(b.Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(b.Bytes)
	default:
		key, err = x509.ParsePKCS8PrivateKey(b.Bytes)
	}
	signer, ok := key.(crypto.Signer)
	if err != nil || !ok {
		// The cause stays out, because it is about a secret.
		return nil, problem(ReasonNotPEM, "the image cannot read the private key")
	}
	return signer, nil
}

func same(a, b crypto.PublicKey) bool {
	k, ok := a.(interface{ Equal(crypto.PublicKey) bool })
	return ok && k.Equal(b)
}

// strong follows the rules that OpenSSL has in Debian. It checks each
// certificate that Postgres sends, because OpenSSL does this too.
func (m *Material) strong() error {
	for i, c := range m.chain {
		var ok bool
		switch k := c.PublicKey.(type) {
		case *rsa.PublicKey:
			ok = k.N.BitLen() >= 2048
		case *ecdsa.PublicKey:
			ok = k.Curve == elliptic.P256() || k.Curve == elliptic.P384() || k.Curve == elliptic.P521()
		case ed25519.PublicKey:
			ok = true
		}
		switch c.SignatureAlgorithm {
		case x509.UnknownSignatureAlgorithm, x509.MD2WithRSA, x509.MD5WithRSA, x509.SHA1WithRSA, x509.DSAWithSHA1, x509.DSAWithSHA256, x509.ECDSAWithSHA1:
			// Nobody uses the signature of a root.
			ok = ok && i > 0 && bytes.Equal(c.RawSubject, c.RawIssuer)
		}
		if !ok {
			return problem(ReasonWeak, fmt.Sprintf("this is certificate number %d", i+1))
		}
	}
	return nil
}

func forServer(c *x509.Certificate) bool {
	if c.KeyUsage != 0 && c.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return false
	}
	return len(c.ExtKeyUsage)+len(c.UnknownExtKeyUsage) == 0 ||
		slices.Contains(c.ExtKeyUsage, x509.ExtKeyUsageServerAuth) || slices.Contains(c.ExtKeyUsage, x509.ExtKeyUsageAny)
}

// Valid tells if the certificate is valid at a moment.
func (m *Material) Valid(at time.Time) error {
	switch c := m.chain[0]; {
	case at.Before(c.NotBefore):
		return problem(ReasonNotYetValid, "it starts at "+c.NotBefore.UTC().Format(time.RFC3339))
	case at.After(c.NotAfter):
		return problem(ReasonExpired, "it ended at "+c.NotAfter.UTC().Format(time.RFC3339))
	}
	return nil
}

// Ends is the last moment of the certificate.
func (m *Material) Ends() time.Time { return m.chain[0].NotAfter }

// Fingerprint is the SHA-256 fingerprint, in the form of OpenSSL.
func (m *Material) Fingerprint() string { return Fingerprint(m.chain[0]) }

// Certificate returns the public part in PEM form.
func (m *Material) Certificate() []byte {
	var b bytes.Buffer
	for _, c := range m.chain {
		// A write to memory does not fail.
		_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	return b.Bytes()
}

// encode returns the content of one file for both the certificate and the key.
// So one rename replaces both, and Postgres never reads a pair that does not
// match.
func (m *Material) encode() []byte {
	// The types that strong permits always have this form.
	key, _ := encodeKey(m.key)
	return append(m.Certificate(), key...)
}

func encodeKey(key crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, because(ReasonCreate, err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func (m *Material) equal(other *Material) bool { return bytes.Equal(m.encode(), other.encode()) }

func (m *Material) sameKey(other *Material) bool { return same(m.key.Public(), other.key.Public()) }

// covers tells if a client can use each of the names.
func (m *Material) covers(n Names) bool {
	c := m.chain[0]
	return (n.domain == "" || c.VerifyHostname(n.domain) == nil) &&
		!slices.ContainsFunc(n.addresses, func(a netip.Addr) bool { return c.VerifyHostname(a.String()) != nil })
}

// only tells if the certificate has exactly these names, and no other.
func (m *Material) only(n Names) bool {
	c := m.chain[0]
	return m.covers(n) && len(c.DNSNames) == len(domains(n)) && len(c.IPAddresses) == len(n.addresses) &&
		len(c.EmailAddresses)+len(c.URIs) == 0 && !slices.ContainsFunc(c.DNSNames, func(d string) bool { return !strings.EqualFold(d, n.domain) })
}

func domains(n Names) []string {
	if n.domain == "" {
		return nil
	}
	return []string{n.domain}
}

func ips(n Names) (out []net.IP) {
	for _, a := range n.addresses {
		out = append(out, a.AsSlice())
	}
	return out
}

func (m Material) text() string {
	if len(m.chain) == 0 {
		return "no certificate"
	}
	return "certificate " + m.Fingerprint()
}

// Format prints the fingerprint for each verb, because "%+v" would print the
// key.
func (m Material) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, m.text()) }

// LogValue does the same for a structured log.
func (m Material) LogValue() slog.Value { return slog.StringValue(m.text()) }

// MarshalJSON does the same for JSON.
func (m Material) MarshalJSON() ([]byte, error) { return []byte(`"` + m.text() + `"`), nil }

var errNoAnswer = errors.New("the authority gave an empty answer")
