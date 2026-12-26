package acmecert

import (
	"errors"
	"math/rand/v2"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
	"github.com/mholt/acmez/v3/acme"
)

// The limits of Let's Encrypt are the reason for these values: 5 failed checks
// of a name in one hour, and 5 certificates with the same names in 7 days.
const (
	// startSpread keeps many apps that start together apart.
	startSpread = 30 * time.Second
	// longestSpread limits the random delay of a renewal.
	longestSpread = 12 * time.Hour

	// The pause doubles from the first to the longest.
	firstRetry   = 15 * time.Minute
	longestRetry = 6 * time.Hour
	// routeRetry replaces only the first pause, and only if the authority cannot
	// connect: the platform can send traffic to a new pod some seconds too late.
	routeRetry = 90 * time.Second
	// spentRetry is the pause after a certificate that nobody can use.
	spentRetry = 34 * time.Hour
	// longestLater limits what an authority can ask for.
	longestLater = 48 * time.Hour
)

// pace decides when the next request is possible.
type pace struct {
	jitter   func(most time.Duration) time.Duration
	failures int
	next     time.Time
}

// spread returns a random time up to "most".
func (p *pace) spread(most time.Duration) time.Duration {
	if most <= 0 {
		return 0
	}
	if p.jitter == nil {
		return rand.N(most)
	}
	return min(max(p.jitter(most), 0), most)
}

// soon permits a request almost now.
func (p *pace) soon() { p.next = wall().Add(p.spread(startSpread)) }

// resume continues the plan from before a restart. Without a plan, it permits a
// request almost now.
func (p *pace) resume(plan *Plan) {
	p.soon()
	if plan == nil {
		return
	}
	failures, next, err := plan.load()
	switch {
	case err != nil:
		// Nobody knows what happened before, so this counts as a failure.
		p.bad(err, false)
	case !next.IsZero():
		p.failures = failures
		// The clock from before can be wrong.
		if latest := wall().Add(longestPause); next.After(latest) {
			next = latest
		}
		if next.After(p.next) {
			p.next = next
		}
	}
}

// good plans the renewal of a certificate.
func (p *pace) good(renewAt, ends time.Time) {
	p.failures = 0
	p.next = renewAt.Add(p.spread(min(ends.Sub(renewAt)/10, longestSpread)))
}

// bad plans the next try after a failure. "spent" tells that the authority gave
// a certificate for nothing. The random part only makes the pause longer.
func (p *pace) bad(err error, spent bool) {
	wait := longestRetry
	// The shift is small, so that it cannot overflow.
	if p.failures < 10 {
		wait = min(firstRetry<<p.failures, longestRetry)
	}
	// The count continues, so the next pause is the second one, and a restart
	// does not permit another short one.
	if p.failures == 0 && unreachable(err) {
		wait = routeRetry
	}
	p.failures++
	if spent {
		wait = spentRetry
	}
	var later *Later
	if errors.As(err, &later) {
		wait = max(wait, min(later.After, longestLater))
	}
	p.next = wall().Add(wait + p.spread(wait/4))
}

// unreachable tells that the authority could not connect to port 80.
func unreachable(err error) bool {
	var p *tlsconfig.Problem
	return errors.As(err, &p) && p.Reason == tlsconfig.ReasonAuthority && p.Detail == details[acme.ProblemTypeConnection]
}

func (p *pace) due() bool { return !wall().Before(p.next) }

// wall is the time without the part that stops while the node sleeps.
func wall() time.Time { return time.Now().Round(0) }
