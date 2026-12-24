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

// errAwaited is normal before the first certificate.
var errAwaited error = &tlsconfig.Problem{Reason: "there is no certificate of the authority yet"}

// renewal connects the database with the certificate of an authority. acmecert
// decides when to ask and which certificate is good. This part opens the
// database, and tells the customer.
//
// Only a certificate of an authority opens the database for other computers.
// The self-signed one is for the pod.
type renewal struct {
	manager  *tlsconfig.Manager
	plan     *acmecert.Plan
	networks tlsconfig.Networks
	say      func(message.Message, ...string)
	// rules replaces the access rules of the running Postgres.
	rules func(string) error

	// Only the goroutine of the controller uses the rest. open tells that the
	// networks can connect. fresh tells that nobody heard of the certificate
	// yet, and warned that the last message was a problem.
	open, fresh, warned bool
}

// automatic prepares the certificate of an authority. It asks nobody, and opens
// no port. The first connection finds the database closed for other computers.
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
	// Postgres can listen on all addresses only from its start.
	s.server.TLS = server.TLS{File: state.File, Public: true}
	s.outside.rules = access.Outside(tlsconfig.InternalOnly())
	s.outside.renewal = &renewal{manager: s.outside.manager, networks: networks, say: s.say,
		plan: acmecert.NewPlan(account, wanted.Directory, endpoint, wanted.Profile)}
	return nil
}

// database is the running Postgres.
type database interface {
	acmecert.Server
	Done() <-chan struct{}
}

// run works next to the database until it stops, or until the answer is called.
func (w *renewal) run(d database, rules func(string) error) (stop func()) {
	w.rules = rules
	c, err := acmecert.NewController(acmecert.Parts{Manager: w.manager, Server: d, Access: w, Report: w.report, Plan: w.plan})
	if err != nil {
		w.say(message.OutsideClosed, reason(err))
		return func() {}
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

// Open implements acmecert.Access. The controller already proved that Postgres
// shows this certificate.
func (w *renewal) Open(s tlsconfig.State) error {
	if s.Trust != tlsconfig.TrustPublic {
		if s.Downgrade != nil {
			return s.Downgrade
		}
		return errAwaited
	}
	who, err := s.Open(w.networks)
	if err != nil {
		return err
	}
	return w.rules(access.Outside(who))
}

// Close implements acmecert.Access. Open connections continue, and the pod can
// still connect.
func (w *renewal) Close() error { return w.rules(access.Outside(tlsconfig.InternalOnly())) }

// report tells the customer. No detail has a text of the authority.
func (w *renewal) report(e acmecert.Event) {
	next := "The next request to the authority is at " + e.Next.UTC().Format(time.RFC3339) + "."
	switch e.Kind {
	case acmecert.Renewed:
		if w.fresh = !w.open; w.open {
			w.renewed(e.State)
		}
	case acmecert.Opened:
		w.open = true
		if w.fresh || w.warned {
			w.renewed(e.State)
		}
		w.say(message.OutsideOpen, e.State.Instructions()...)
	case acmecert.Closed:
		w.open = false
		if e.Err == errAwaited {
			w.say(message.CertificateAwaited)
			return
		}
		w.warned = true
		w.say(message.OutsideClosed, reason(e.Err), next)
	case acmecert.Failed:
		w.warned = true
		w.say(message.CertificateFailed, reason(e.Err), next)
	case acmecert.NotStored:
		w.say(message.CertificateNotKept, reason(e.Err))
	}
}

func (w *renewal) renewed(s tlsconfig.State) {
	w.fresh, w.warned = false, false
	w.say(message.CertificateNew, shownAs(s))
}

var _ database = (*server.Running)(nil)
