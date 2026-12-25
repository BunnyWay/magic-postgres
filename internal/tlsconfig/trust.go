package tlsconfig

import (
	"bytes"
	"crypto/x509"
	"strings"
	"time"
)

// Trust tells how a client can verify the server.
type Trust string

const (
	// TrustPinned needs a copy of the certificate on the client.
	TrustPinned Trust = "self-signed"
	// TrustPublic needs nothing on the client.
	TrustPublic Trust = "public authority"
	// TrustPrivate needs the certificate of the customer's authority.
	TrustPrivate Trust = "own authority"
)

// Trust finds out how a client can verify the certificate. "roots" are the
// known authorities. Nil means those of the system.
func (m *Material) Trust(roots *x509.CertPool, now time.Time) Trust {
	c, others := m.chain[0], x509.NewCertPool()
	for _, o := range m.chain[1:] {
		others.AddCert(o)
	}
	if _, err := c.Verify(x509.VerifyOptions{Roots: roots, Intermediates: others, CurrentTime: now}); err == nil {
		return TrustPublic
	}
	if bytes.Equal(c.RawSubject, c.RawIssuer) && c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) == nil {
		return TrustPinned
	}
	return TrustPrivate
}

// Instructions are the lines that tell the customer how a client verifies the
// server. A self-signed certificate is in them. It is public.
func (m *Material) Instructions(t Trust) []string {
	switch t {
	case TrustPublic:
		return []string{
			"A public authority signed the certificate.",
			"Connect with `sslmode=verify-full` and `sslrootcert=system`. Then your client checks the server.",
		}
	case TrustPrivate:
		return []string{
			"The certificate is from your authority.",
			"Connect with `sslmode=verify-full`, and with the certificate of your authority in `sslrootcert`. Then your client checks the server.",
		}
	}
	// Without a name for clients outside, only this mode works for them. It is as
	// strong here, because the client trusts exactly one certificate.
	mode := "verify-full"
	if m.only(inside) {
		mode = "verify-ca"
	}
	return append([]string{
		"The certificate is self-signed.",
		"With `sslmode=require`, the traffic is encrypted, but your client does not check the server.",
		"To check it, save the certificate below on your client as `server.crt`.",
		"Then connect with `sslmode=" + mode + "` and `sslrootcert=server.crt`.",
		"The SHA-256 fingerprint is " + m.Fingerprint() + ".",
	}, strings.Split(strings.TrimSpace(string(m.Certificate())), "\n")...)
}
