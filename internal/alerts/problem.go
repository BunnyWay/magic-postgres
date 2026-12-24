// Package alerts sends the events of the image to the webhook of the customer.
//
// It never blocks a caller, and a failed call has no effect on the database. It
// connects only to public addresses, only with HTTPS, and it never follows a
// redirect. The address of the webhook is a secret, because it often has a token.
//
// It does not know Postgres, the settings, or the log.
package alerts

// Reason says what is wrong. Each one is a sentence without a value, so that it
// can go into a log.
type Reason string

const (
	ReasonFormat  Reason = "the webhook address is not correct"
	ReasonHTTPS   Reason = "the webhook address must start with `https://`"
	ReasonUser    Reason = "the webhook address must not have a user or a password before the host name"
	ReasonPrivate Reason = "the webhook address is not on the public internet"

	ReasonName        Reason = "the image does not find the host name of the webhook"
	ReasonConnect     Reason = "the image cannot connect to the webhook"
	ReasonCertificate Reason = "the certificate of the webhook is not valid"
	ReasonSlow        Reason = "the webhook does not answer in time"
	ReasonRedirect    Reason = "the webhook sends a redirect, and the image does not follow it"
	ReasonRefused     Reason = "the webhook refuses the call"
	ReasonBroken      Reason = "the webhook reports a problem of its own"
	ReasonFull        Reason = "too many events wait for the webhook"
	ReasonStopped     Reason = "the image stopped before the call"
	ReasonUnknown     Reason = "the image has no text for this event"
)

func (r Reason) Error() string { return string(r) }
