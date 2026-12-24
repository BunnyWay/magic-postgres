package tlsconfig

import (
	"crypto/sha256"
	"crypto/x509"
	"fmt"
	"strings"
)

// Provide replaces the pair of the customer. The next Refresh publishes it.
//
// It works only if the customer already gave a pair at the start. So a
// certificate of the image never changes its identity while clients use it.
func (m *Manager) Provide(p *Material) error {
	m.work <- struct{}{}
	defer m.done()
	if p == nil || m.config.Provided == nil {
		return problem(ReasonSetup, "there is no pair of the customer")
	}
	m.config.Provided = p
	return nil
}

// Fingerprint is the SHA-256 fingerprint of a certificate, in the form of
// OpenSSL.
func Fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return strings.ReplaceAll(fmt.Sprintf("% X", sum[:]), " ", ":")
}
