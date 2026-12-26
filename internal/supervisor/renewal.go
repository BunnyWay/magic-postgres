package supervisor

import (
	"context"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/access"
	"github.com/BunnyWay/magic-postgres/internal/acmecert"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

const (
	// reasonVolume stops everything: a certificate that disappears with the
	// container uses up the limits of the authority.
	reasonVolume tlsconfig.Reason = "the volume cannot keep the certificate. Attach it to " + root
)

// renewal connects the database with the certificate of an authority. acmecert
// decides when to ask and which certificate is good. This part tells the
// customer.
//
// It has no part in the access from outside. ALLOWED_IPS opens it at the start,
// and a failure of the authority never closes it.
type renewal struct {
	manager *tlsconfig.Manager
	plan    *acmecert.Plan
	say     func(message.Message, ...string)
}

// automatic prepares the certificate of an authority, and connections from
// outside. It asks nobody. Until the first certificate, Postgres uses the
// self-signed one.
func (s *supervisor) automatic() error {
	if s.volume == "" || s.volume == s.data {
		return &tlsconfig.Problem{Reason: reasonVolume}
	}
	wanted, err := s.values.ACME()
	if err != nil {
		return err
	}
	networks, err := tlsconfig.ParseNetworks(s.values.Get(settings.AllowedIPs))
	if err != nil {
		return err
	}
	// The customer promised with the setting that port 80 leads there.
	endpoint, err := acmecert.NewEndpoint(wanted.Names, true, wanted.Listen)
	if err != nil {
		return err
	}
	// Next to the database, as the certificates: never in a backup.
	account, err := acmecert.OpenAccount(s.data+".acme", s.data)
	if err != nil {
		return err
	}
	authority, err := acmecert.NewACME(acmecert.ACMEConfig{Directory: wanted.Directory, AcceptTerms: wanted.AcceptTerms, Account: account})
	if err != nil {
		return err
	}
	issuer, err := acmecert.NewIssuer(acmecert.Config{Authority: authority, Endpoint: endpoint, Profile: wanted.Profile})
	if err != nil {
		return err
	}
	state, err := s.certificate(tlsconfig.Config{Names: wanted.Names, Issuer: issuer})
	if err != nil {
		return err
	}
	who, err := state.Open(networks)
	if err != nil {
		return err
	}
	if state.Warning != nil {
		s.say(message.CertificateNotKept, reason(state.Warning))
	}
	s.server.TLS = server.TLS{File: state.File, Public: true}
	s.outside.rules, s.outside.open = access.Outside(who), true
	s.outside.renewal = &renewal{manager: s.outside.manager, say: s.say,
		plan: acmecert.NewPlan(account, wanted.Directory, endpoint, wanted.Profile)}
	return nil
}

// database is the running Postgres.
type database interface {
	acmecert.Server
	Done() <-chan struct{}
}

// run works next to the database until it stops, or until the answer is called.
func (w *renewal) run(d database) (stop func()) {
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
		w.say(message.CertificateNew, append([]string{shownAs(e.State)}, e.State.Instructions()...)...)
	case acmecert.Failed:
		facts := []string{reason(e.Err), "The next request to the authority is at " + e.Next.UTC().Format(time.RFC3339) + "."}
		w.say(message.CertificateFailed, append(facts, unverified(e.State)...)...)
	case acmecert.NotStored:
		w.say(message.CertificateNotKept, reason(e.Err))
	}
}

// unverified tells why no client can check the server now. Without a reason, it
// is empty.
func unverified(s tlsconfig.State) []string {
	var why string
	switch {
	case s.Waiting:
		why = "There is no certificate of the authority yet, so Postgres uses a self-signed one."
	case time.Now().After(s.Ends):
		why = "The certificate of the authority ended at " + s.Ends.UTC().Format(time.RFC3339) + ". Postgres continues to use it."
	default:
		return nil
	}
	return []string{why,
		"With `sslmode=require`, clients can connect. The traffic is encrypted, but your client does not check the server.",
		"With `sslmode=verify-full`, clients refuse the connection until a new certificate arrives."}
}

// instructions tell the customer how a client connects now.
func (o *outside) instructions() []string {
	s := o.manager.State()
	if o.renewal != nil {
		if now := unverified(s); now != nil {
			return now
		}
	}
	return s.Instructions()
}

var _ database = (*server.Running)(nil)
