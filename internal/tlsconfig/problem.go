// Package tlsconfig decides which TLS certificate the database uses, and who
// can connect from outside. It is the only part that makes, checks, and stores
// certificates.
//
// It does not know Postgres, the settings, or the texts for the customer. It
// connects to nobody.
package tlsconfig

import "errors"

// Reason says what is wrong. Each one is a sentence without a value, so that it
// can go into a log.
type Reason string

const (
	ReasonNetworks     Reason = "the list of allowed IP addresses is not correct"
	ReasonNames        Reason = "a name for the certificate is not correct"
	ReasonNoPublicName Reason = "the app has no public address or domain that an authority can check"
	ReasonPort         Reason = "port 80 is not open, so an authority cannot check the address"

	ReasonNotPEM      Reason = "the certificate or the key is not in PEM format"
	ReasonKeyInside   Reason = "the certificate contains a private key"
	ReasonKeyLocked   Reason = "the private key has a passphrase"
	ReasonMismatch    Reason = "the private key does not belong to the first certificate"
	ReasonWeak        Reason = "the certificate or the key is too weak, or of a type that Postgres clients do not support"
	ReasonNotServer   Reason = "the certificate is not for a server"
	ReasonNotYetValid Reason = "the certificate is not valid yet"
	ReasonExpired     Reason = "the certificate is expired"
	ReasonOtherNames  Reason = "the certificate has other names than the request"
	ReasonUntrusted   Reason = "no known authority signed the certificate"

	ReasonFolder    Reason = "the folder for the certificates is not safe"
	ReasonInBackup  Reason = "the folder for the certificates would go into the backups"
	ReasonFile      Reason = "the file with the certificate is not safe, or is damaged"
	ReasonMissing   Reason = "there is no certificate"
	ReasonStorage   Reason = "the image cannot write the certificate"
	ReasonAuthority Reason = "the authority gave no certificate"
	ReasonCreate    Reason = "the image cannot create a certificate"
	ReasonSetup     Reason = "a part that TLS needs is missing"
)

// Problem is each error of this package, except the end of the context.
type Problem struct {
	Reason Reason
	// Detail has facts for the customer. It never has the value of a setting,
	// or a text of a different program.
	Detail string
	// Err is the cause. Error leaves it out, because it can have a text of a
	// different program. It never has a part of a private key.
	Err error
}

func (p *Problem) Error() string {
	if p.Detail == "" {
		return string(p.Reason)
	}
	return string(p.Reason) + ": " + p.Detail
}

func (p *Problem) Unwrap() error { return p.Err }

func problem(r Reason, detail string) error { return &Problem{Reason: r, Detail: detail} }

// because keeps the reason of a part that already found a better one. Without
// an error, there is no problem.
func because(r Reason, err error) error {
	if err == nil {
		return nil
	}
	var p *Problem
	if errors.As(err, &p) {
		return p
	}
	return &Problem{Reason: r, Err: err}
}

func is(err error, r Reason) bool {
	var p *Problem
	return errors.As(err, &p) && p.Reason == r
}
