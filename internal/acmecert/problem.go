// Package acmecert gets and renews the certificate of a public authority, and
// decides when. It is the pace and the guard around tlsconfig, which checks,
// stores, and publishes each certificate.
//
// The acmez library does the ACME protocol, behind Authority. Nothing here has
// its own protocol or cryptography. This package does not know Postgres, the settings, or the texts for the
// customer.
package acmecert

import "github.com/BunnyWay/magic-postgres/internal/tlsconfig"

// These reasons add to those of tlsconfig. The type is the same, so that a
// caller needs only one way to show them.
const (
	ReasonTerms     tlsconfig.Reason = "nobody accepted the terms of the authority"
	ReasonDirectory tlsconfig.Reason = "the address of the authority is not correct"
	ReasonAccount   tlsconfig.Reason = "the image cannot use the key of its account at the authority"
	ReasonEndpoint  tlsconfig.Reason = "the address for the checks of the authority is not correct"
	ReasonBusyPort  tlsconfig.Reason = "the image cannot listen for the checks of the authority"
	ReasonChallenge tlsconfig.Reason = "the check of the authority is not one that the image can answer"
	ReasonRequest   tlsconfig.Reason = "the request has other names than the app"
	ReasonPace      tlsconfig.Reason = "it is too early to ask the authority"
	ReasonRunning   tlsconfig.Reason = "the last request to the authority did not end"
	ReasonPlan      tlsconfig.Reason = "the image cannot keep the time of the next request on the volume"
	ReasonServed    tlsconfig.Reason = "Postgres does not use the certificate"
	ReasonDowngrade tlsconfig.Reason = "the only other certificate is one that clients cannot verify"
)

func problem(r tlsconfig.Reason, detail string, err error) error {
	return &tlsconfig.Problem{Reason: r, Detail: detail, Err: err}
}
