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

// Access opens and closes the way for clients outside the pod.
type Access interface {
	// Open permits the networks of the customer. It gets the state for
	// State.Open.
	Open(tlsconfig.State) error
	// Close refuses new connections from outside. It can come more than once.
	Close() error
}

// Kind is the type of an Event.
type Kind int

const (
	// Opened means that clients outside can connect.
	Opened Kind = iota + 1
	// Closed means that they cannot. Err has the reason.
	Closed
	// Renewed means that Postgres uses a new certificate.
	Renewed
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
	Access  Access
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
	// unsettledLook is the time between two looks while the access is closed, or
	// Postgres does not use the certificate.
	unsettledLook = time.Minute
	// urgentLook is for an access that must close, but did not.
	urgentLook = 10 * time.Second
	// loadTime is the longest time that Postgres needs to load a certificate.
	loadTime  = 10 * time.Second
	loadCheck = 100 * time.Millisecond
)

// Controller renews the certificate next to the database. Nothing else can call
// Refresh, Confirm, or Rollback of the same manager.
//
// Clients outside have access only while Postgres shows a valid certificate.
// After one certificate of an authority, no self-signed one replaces it: the
// access closes instead, and opens again with the next good certificate.
type Controller struct {
	parts Parts
	pace  pace

	// trusted tells that an authority signed a certificate that was in use.
	trusted bool
	// proven tells that Postgres shows the certificate of the manager.
	proven bool
	access access
	// unstored tells that the last event about the volume was a problem.
	unstored bool
}

type access int

const (
	unknown access = iota
	open
	closed
	// stuck means that Close did not work.
	stuck
)

// NewController checks the parts. The pair of a customer needs no controller,
// so it is an error.
func NewController(p Parts) (*Controller, error) {
	if p.Manager == nil || p.Server == nil || p.Access == nil {
		return nil, problem(tlsconfig.ReasonSetup, "", nil)
	}
	s := p.Manager.State()
	trusted := s.Trust == tlsconfig.TrustPublic
	if s.File == "" || s.RenewAt.IsZero() || !trusted && !s.Waiting {
		return nil, problem(tlsconfig.ReasonSetup, "", nil)
	}
	if p.Report == nil {
		p.Report = func(Event) {}
	}
	return &Controller{parts: p, pace: pace{jitter: p.Jitter}, trusted: trusted}, nil
}

// Run works until the context ends. A request in progress does not delay the
// end. Call it one time, after Postgres accepts connections.
func (c *Controller) Run(ctx context.Context) {
	if s := c.parts.Manager.State(); c.trusted && wall().Before(s.RenewAt) {
		c.pace.good(s.RenewAt, s.Ends)
	} else {
		c.pace.resume(c.parts.Plan)
	}
	for {
		// The access is first, so that it never waits for an authority.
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
	inner, cancel := context.WithCancel(ctx)
	defer cancel()
	a := &attempt{permitted: due}
	if c.trusted {
		a.protect = cancel
	}
	s, changed, err := m.Refresh(a.in(inner))
	if ctx.Err() != nil {
		return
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
		// The manager hides it behind the end of the context.
		err = a.err
	} else if err == nil && a.asked && !changed {
		// The manager refused what the issuer accepted.
		if err = s.Warning; err == nil {
			err = problem(tlsconfig.ReasonAuthority, "", nil)
		}
	}
	c.stored(m.State())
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
	if c.parts.Plan == nil {
		return nil
	}
	ahead := c.pace
	ahead.bad(nil, false)
	return c.parts.Plan.save(ahead.failures, ahead.next)
}

func (c *Controller) failed(err error, spent bool) {
	c.pace.bad(err, spent)
	if c.parts.Plan != nil {
		// After a problem here, the time from reserve stays.
		_ = c.parts.Plan.save(c.pace.failures, c.pace.next)
	}
	c.parts.Report(Event{Kind: Failed, State: c.parts.Manager.State(), Err: err, Next: c.pace.next})
}

// finish ends the plan after a good certificate. If the volume does not have
// the certificate, a restart loses it, and must not ask for another one soon.
func (c *Controller) finish() {
	switch {
	case c.parts.Plan == nil:
	case c.unstored:
		_ = c.parts.Plan.save(1, wall().Add(spentRetry))
	default:
		c.parts.Plan.clear()
	}
}

// activate makes Postgres use the certificate that the manager published, or
// goes back to the one from before.
func (c *Controller) activate(ctx context.Context, s tlsconfig.State) error {
	m := c.parts.Manager
	c.proven = false
	if c.trusted && s.Trust != tlsconfig.TrustPublic {
		// Postgres did not load it. If the way back is not possible, the access
		// closes, because no other certificate is good enough.
		return problem(ReasonDowngrade, "", errors.Join(s.Warning, m.Rollback()))
	}
	err := c.serves(ctx, s)
	if err == nil {
		c.proved(s)
		c.parts.Report(Event{Kind: Renewed, State: s})
		return nil
	}
	if ctx.Err() == nil {
		// After an error here, the new one stays, and settle tries it again.
		_ = m.Rollback()
	}
	return err
}

func (c *Controller) proved(s tlsconfig.State) {
	c.parts.Manager.Confirm()
	c.proven = true
	c.trusted = c.trusted || s.Trust == tlsconfig.TrustPublic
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

// settle opens the access if Postgres shows a good certificate, and closes it
// if not.
func (c *Controller) settle(ctx context.Context) {
	s := c.parts.Manager.State()
	err := c.usable(s)
	if err == nil && !c.proven {
		if err = c.serves(ctx, s); err == nil {
			c.proved(s)
		}
	}
	if err == nil && c.access != open {
		if err = c.parts.Access.Open(s); err == nil {
			c.access = open
			c.parts.Report(Event{Kind: Opened, State: s})
		}
	}
	if err == nil || ctx.Err() != nil || c.access == closed {
		return
	}
	if c.parts.Access.Close() != nil {
		c.access = stuck
		return
	}
	c.access = closed
	c.parts.Report(Event{Kind: Closed, State: s, Err: err, Next: c.pace.next})
}

func (c *Controller) usable(s tlsconfig.State) error {
	switch {
	case wall().After(s.Ends):
		return problem(tlsconfig.ReasonExpired, "it ended at "+s.Ends.UTC().Format(time.RFC3339), nil)
	case c.trusted && s.Trust != tlsconfig.TrustPublic:
		return problem(ReasonDowngrade, "", nil)
	}
	return nil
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
	// One second more, because the last moment is still valid.
	if left := time.Until(c.parts.Manager.State().Ends) + time.Second; left > 0 {
		wait = min(wait, left)
	}
	switch c.access {
	case stuck:
		wait = min(wait, urgentLook)
	case unknown, closed:
		wait = min(wait, unsettledLook)
	}
	return max(wait, time.Second)
}
