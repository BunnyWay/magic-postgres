package tlsconfig

import "context"

// Request asks an authority for one certificate.
type Request struct {
	// Names are exactly the names of the certificate: one domain, or the
	// addresses of the app.
	Names Names
	// CSR is the signed request in DER form. The private key stays here.
	CSR []byte
}

// Issuer gets a certificate from an authority, for example with ACME. This is
// the only seam to the network.
//
// Issue proves the names, and returns the certificate and those of the
// authority in PEM form, the first one for the server. It stops when the
// context ends. Its answer is not trusted: the manager checks it before use.
type Issuer interface {
	Issue(ctx context.Context, r Request) (chain []byte, err error)
}
