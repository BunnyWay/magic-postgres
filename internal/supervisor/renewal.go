package supervisor

import (
	"context"
	"net/netip"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/acmecert"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

const (
	// reasonVolume stops each request: a certificate that disappears with the
	// container uses up the limits of the authority.
	reasonVolume tlsconfig.Reason = "the volume cannot keep the certificate. Attach it to " + root
	// profile is the only one of Let's Encrypt for an IP address.
	profile = "shortlived"
)

// checked is where the container answers the checks of the authority. The port is
// open only during a request.
var checked = netip.AddrPortFrom(netip.IPv4Unspecified(), 80)

// renewal connects the database with the certificate of an authority. acmecert
// decides when to ask and which certificate is good. This part tells the
// customer.
//
// It has no part in the access from outside. ALLOWED_IPS opens it at the start,
// and a failure of the authority, or a problem here, never closes it.
type renewal struct {
	manager *tlsconfig.Manager
	names   tlsconfig.Names
	issuer  tlsconfig.Issuer
	// plan is nil if a problem with the volume or the account stops each request.
	// Then the last certificate stays in use, or the self-signed one.
	plan *acmecert.Plan
	// open tells that ALLOWED_IPS permits connections from outside.
	open bool
	say  func(message.Message, ...string)
}

// nobody is the authority if there is a problem here.
type nobody struct{}

func (nobody) Issue(context.Context, tlsconfig.Request) ([]byte, error) {
	return nil, &tlsconfig.Problem{Reason: tlsconfig.ReasonSetup}
}

// automatic plans the certificate of an authority for the public address, or for
// the domain. It asks nobody. Until the first certificate, Postgres uses the
// self-signed one. The answer is false without a public address.
//
// Without port 80, or with a domain that no authority accepts, there is no renewal, so the certificate is self-signed. One of
// the authority on the volume would stay after its end, and nobody could renew it.
func (s *supervisor) automatic(environ []string) bool {
	public, ok := s.values.Public(environ)
	if !ok {
		var unused []string
		for _, name := range []string{settings.TLSDomain, settings.ACMEDirectory} {
			if s.values.IsSet(name) {
				unused = append(unused, name)
			}
		}
		if len(unused) > 0 {
			s.say(message.SettingsUnused, unused...)
		}
		return false
	}
	var wrong []string
	if public.Wrong != nil {
		wrong = append(wrong, reason(public.Wrong), "Set TLS_DOMAIN to a domain name that exists on the internet, or remove it.")
	}
	if !public.Port80 {
		wrong = append(wrong, reason(&tlsconfig.Problem{Reason: tlsconfig.ReasonPort}),
			"Add port 80 to the Anycast endpoint. It must lead to port 80 of this container.")
	}
	if len(wrong) > 0 {
		s.say(message.CertificateImpossible, append(wrong, "Until then, Postgres uses the self-signed certificate.")...)
		return true
	}
	w := &renewal{names: public.Names, issuer: nobody{}, open: s.values.IsSet(settings.AllowedIPs), say: s.say}
	s.outside.renewal = w
	if err := s.authority(w); err != nil {
		s.say(message.CertificateImpossible, reason(err))
	}
	return true
}

// authority connects the renewal with the authority.
func (s *supervisor) authority(w *renewal) error {
	if s.volume == "" || s.volume == s.data {
		return &tlsconfig.Problem{Reason: reasonVolume}
	}
	endpoint, err := acmecert.NewEndpoint(w.names, true, checked)
	if err != nil {
		return err
	}
	// Next to the database, as the certificates: never in a backup.
	account, err := acmecert.OpenAccount(s.data+".acme", s.data)
	if err != nil {
		return err
	}
	directory := s.values.Get(settings.ACMEDirectory)
	authority, err := acmecert.NewACME(acmecert.ACMEConfig{Directory: directory, Account: account})
	if err != nil {
		return err
	}
	issuer, err := acmecert.NewIssuer(acmecert.Config{Authority: authority, Endpoint: endpoint, Profile: profile})
	if err != nil {
		return err
	}
	w.issuer, w.plan = issuer, acmecert.NewPlan(account, directory, endpoint)
	return nil
}

// database is the running Postgres.
type database interface {
	acmecert.Server
	Done() <-chan struct{}
}

// run works next to the database until it stops, or until the answer is called.
func (w *renewal) run(d database) (stop func()) {
	if w.plan == nil {
		return func() {}
	}
	c, err := acmecert.NewController(acmecert.Parts{Manager: w.manager, Server: d, Report: w.report, Plan: w.plan})
	if err != nil {
		w.say(message.CertificateFailed, reason(err))
		return func() {}
	}
	if w.manager.State().Waiting {
		w.say(message.CertificateAwaited)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	// If not, the end of Postgres looks like a problem with the certificate.
	go func() {
		select {
		case <-d.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// report tells the customer. No detail has a text of the authority.
func (w *renewal) report(e acmecert.Event) {
	switch e.Kind {
	case acmecert.Renewed:
		facts := []string{shownAs(e.State)}
		if w.open {
			facts = append(facts, e.State.Instructions()...)
		} else {
			facts = append(facts, "ALLOWED_IPS is not set, so only containers in the same app can connect.")
		}
		w.say(message.CertificateNew, facts...)
	case acmecert.Failed:
		facts := []string{reason(e.Err), "The next request to the authority is at " + e.Next.UTC().Format(time.RFC3339) + "."}
		w.say(message.CertificateFailed, append(facts, w.unverified(e.State)...)...)
	case acmecert.NotStored:
		w.say(message.CertificateNotKept, reason(e.Err))
	}
}

// unverified tells why no client can check the server now. Without a reason, it
// is empty. If nobody asks an authority, the self-signed certificate stays, so
// clients can use a copy of it.
func (w *renewal) unverified(s tlsconfig.State) []string {
	var why string
	switch {
	case s.Waiting && w.plan == nil:
		return nil
	case s.Waiting:
		why = "There is no certificate of the authority yet, so Postgres uses a self-signed one."
	case time.Now().After(s.Ends):
		why = "The certificate of the authority ended at " + s.Ends.UTC().Format(time.RFC3339) + ". Postgres continues to use it."
	default:
		return nil
	}
	if !w.open {
		return []string{why}
	}
	until := "until a new certificate arrives."
	if w.plan == nil {
		until = "until you correct the problem in MP614 and start the container again. Then the image asks for a new certificate."
	}
	return []string{why,
		"With `sslmode=require`, clients can connect. The traffic is encrypted, but your client does not check the server.",
		"With `sslmode=verify-full`, clients refuse the connection " + until}
}

// instructions tell the customer how a client connects now.
func (o *outside) instructions() []string {
	s := o.manager.State()
	if o.renewal != nil {
		if now := o.renewal.unverified(s); now != nil {
			return now
		}
	}
	return s.Instructions()
}

var _ database = (*server.Running)(nil)
