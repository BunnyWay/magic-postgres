package acmecert

import (
	"context"
	"crypto/x509"
	"errors"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// Server is the running Postgres.
type Server interface {
	// Reload tells Postgres to load the certificate again.
	Reload() error
	// Certificate is the one that Postgres shows to a client now.
	Certificate(ctx context.Context) (*x509.Certificate, error)
}

// Kind is the type of an Event.
type Kind int

const (
	// Renewed means that Postgres uses a new certificate.
	Renewed Kind = iota + 1
	// Failed means that there is no new certificate. Err has the reason, and
	// Next is the time of the next try.
	Failed
	// NotStored means that the certificate works, but it is not on the volume.
	NotStored
)

// Event is for the log and for an alert.
type Event struct {
	Kind  Kind
	State tlsconfig.State
	Err   error
	Next  time.Time
}

// Parts are what a Controller connects.
type Parts struct {
	// Manager must have an Issuer of this package, and Prepare must be over.
	Manager *tlsconfig.Manager
	Server  Server
	// Report gets each event, one after the other. It must not block. It can be
	// nil.
	Report func(Event)
	// Jitter returns a random time between zero and "most". Nil is the usual
	// one.
	Jitter func(most time.Duration) time.Duration
	// Plan keeps the pauses over a restart. Without it, a restart asks again.
	Plan *Plan
}

const (
	// longestLook limits the time between two looks, because the clock of the
	// node can change.
	longestLook = time.Hour
	// unsettledLook is the time between two looks while Postgres does not use the
	// certificate.
	unsettledLook = time.Minute
	// loadTime is the longest time that Postgres needs to load a certificate.
	loadTime  = 10 * time.Second
	loadCheck = 100 * time.Millisecond
)

// Controller renews the certificate next to the database. Nothing else can call
// Refresh, Confirm, or Rollback of the same manager.
//
// It has no part in the access from outside: a failure of the authority must not
// close it. Postgres keeps its certificate until the next good one, also after
// its end.
type Controller struct {
	parts Parts
	pace  pace

	// proven tells that Postgres shows the certificate of the manager.
	proven bool
	// untold tells that nobody heard of this certificate yet.
	untold bool
	// unstored tells that the last event about the volume was a problem.
	unstored bool
}

// NewController checks the parts. The pair of a customer needs no controller,
// so it is an error.
func NewController(p Parts) (*Controller, error) {
	if p.Manager == nil || p.Server == nil {
		return nil, problem(tlsconfig.ReasonSetup, "", nil)
	}
	s := p.Manager.State()
	if s.File == "" || s.RenewAt.IsZero() || s.Trust != tlsconfig.TrustPublic && !s.Waiting {
		return nil, problem(tlsconfig.ReasonSetup, "", nil)
	}
	if p.Report == nil {
		p.Report = func(Event) {}
	}
	return &Controller{parts: p, pace: pace{jitter: p.Jitter}}, nil
}

// Run works until the context ends. A request in progress does not delay the
// end. Call it one time, after Postgres accepts connections.
func (c *Controller) Run(ctx context.Context) {
	c.pace.resume(c.parts.Plan)
	if s := c.parts.Manager.State(); !s.Waiting && wall().Before(s.RenewAt) {
		c.pace.good(s.RenewAt, s.Ends)
	}
	for {
		c.settle(ctx)
		if c.refresh(ctx); ctx.Err() == nil {
			c.settle(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.pause()):
		}
	}
}

// refresh gets a new certificate if it is time. It also tries again to write to
// the volume.
func (c *Controller) refresh(ctx context.Context) {
	m := c.parts.Manager
	due := c.pace.due()
	if !due && !c.unstored {
		return
	}
	if due {
		if err := c.reserve(); err != nil {
			c.failed(err, false)
			return
		}
	}
	a := &attempt{permitted: due}
	s, changed, err := m.Refresh(a.in(ctx))
	if ctx.Err() != nil {
		return
	}
	if due {
		c.pace.end(a.asked && !a.obtained)
	}
	spent := a.obtained
	if changed {
		err = c.activate(ctx, s)
		if ctx.Err() != nil {
			return
		}
		spent = err != nil
	} else if err != nil && a.err == nil {
		// The manager has the certificate, but could not publish it. The next
		// try needs no request.
		spent = false
	}
	if a.err != nil {
		// For the manager, it is only a warning.
		err = a.err
	} else if err == nil && a.asked && !changed {
		// The manager refused what the issuer accepted.
		if err = s.Warning; err == nil {
			err = problem(tlsconfig.ReasonAuthority, "", nil)
		}
	}
	if a.err == nil {
		// If not, the state has this problem, and not the one of the volume.
		c.stored(m.State())
	}
	switch {
	case !due && !changed:
		// This was only for the volume, so the plan stays.
		if c.pace.failures == 0 {
			c.finish()
		}
	case err != nil:
		c.failed(err, spent)
	default:
		c.pace.good(s.RenewAt, s.Ends)
		c.finish()
	}
}

// reserve counts the next request as a failure before it begins, because
// nobody can write anything after a crash.
func (c *Controller) reserve() error {
	c.pace.begin()
	if c.parts.Plan == nil {
		return nil
	}
	ahead := c.pace
	ahead.bad(nil, false)
	err := c.parts.Plan.save(planned{ahead.failures, ahead.next, ahead.checks})
	if err != nil {
		c.pace.end(false)
	}
	return err
}

func (c *Controller) failed(err error, spent bool) {
	c.pace.bad(err, spent)
	if c.parts.Plan != nil {
		// After a problem here, the time from reserve stays.
		_ = c.parts.Plan.save(planned{c.pace.failures, c.pace.next, c.pace.checks})
	}
	c.parts.Report(Event{Kind: Failed, State: c.parts.Manager.State(), Err: err, Next: c.pace.next})
}

// finish ends the plan after a good certificate. If the volume does not have
// the certificate, a restart loses it, and must not ask for another one soon.
func (c *Controller) finish() {
	c.pace.forget()
	switch {
	case c.parts.Plan == nil:
	case c.unstored:
		_ = c.parts.Plan.save(planned{1, wall().Add(spentRetry), c.pace.checks})
	case len(c.pace.checks) > 0:
		_ = c.parts.Plan.save(planned{Checks: c.pace.checks})
	default:
		c.parts.Plan.clear()
	}
}

// activate makes Postgres use the certificate that the manager published, or
// goes back to the one from before.
func (c *Controller) activate(ctx context.Context, s tlsconfig.State) error {
	m := c.parts.Manager
	c.proven, c.untold = false, true
	err := c.serves(ctx, s)
	if err == nil {
		c.proved(s)
		return nil
	}
	if ctx.Err() == nil {
		// After an error here, the new one can stay. Then settle tries it again.
		_ = m.Rollback()
		c.untold = m.State().Fingerprint == s.Fingerprint
	}
	return err
}

func (c *Controller) proved(s tlsconfig.State) {
	c.parts.Manager.Confirm()
	c.proven = true
	if c.untold {
		c.untold = false
		c.parts.Report(Event{Kind: Renewed, State: s})
	}
}

// serves waits until Postgres shows the certificate to a client. It reloads
// only if this is necessary.
func (c *Controller) serves(ctx context.Context, s tlsconfig.State) error {
	var reloaded bool
	for until := time.Now().Add(loadTime); ; {
		shown, err := c.parts.Server.Certificate(ctx)
		if err == nil && shown != nil && tlsconfig.Fingerprint(shown) == s.Fingerprint {
			return nil
		}
		if !reloaded {
			if err := c.parts.Server.Reload(); err != nil {
				return problem(ReasonServed, "", err)
			}
			reloaded = true
		}
		if time.Now().After(until) {
			return problem(ReasonServed, "", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(loadCheck):
		}
	}
}

// settle makes sure that Postgres shows the certificate of the manager.
func (c *Controller) settle(ctx context.Context) {
	if c.proven {
		return
	}
	if s := c.parts.Manager.State(); c.serves(ctx, s) == nil {
		c.proved(s)
	}
}

// stored reports a volume problem one time.
func (c *Controller) stored(s tlsconfig.State) {
	var p *tlsconfig.Problem
	bad := errors.As(s.Warning, &p) && (p.Reason == tlsconfig.ReasonStorage || p.Reason == tlsconfig.ReasonFile)
	if bad && !c.unstored {
		c.parts.Report(Event{Kind: NotStored, State: s, Err: s.Warning})
	}
	c.unstored = bad
}

// pause is the time until the next look.
func (c *Controller) pause() time.Duration {
	wait := min(longestLook, time.Until(c.pace.next))
	if !c.proven {
		wait = min(wait, unsettledLook)
	}
	return max(wait, time.Second)
}
