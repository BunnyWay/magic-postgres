package tlsconfig

import (
	"context"
	"crypto/x509"
	"errors"
	"testing"
	"time"
)

// slowly makes each order take some time. The certificate begins at the end of
// the order, without a margin.
func slowly(a *app, ca *authority, takes time.Duration) {
	ca.change = func(c *x509.Certificate) { c.NotBefore = a.now() }
	a.config.Issuer = during(func(ctx context.Context, r Request) ([]byte, error) {
		a.wait(takes)
		return ca.Issue(ctx, r)
	})
}

type during func(context.Context, Request) ([]byte, error)

func (d during) Issue(ctx context.Context, r Request) ([]byte, error) { return d(ctx, r) }

// TestCertificateFromNow shows that a certificate which did not exist at the
// start of the order is good, the first time and at a renewal.
func TestCertificateFromNow(t *testing.T) {
	a, ca := withAuthority(t)
	slowly(a, ca, 3*time.Minute)
	a.mustStart()
	var last State
	for _, step := range []string{"first", "renewal"} {
		began := a.now()
		s := a.refresh(true, "")
		if c := s.material.chain[0]; !c.NotBefore.Equal(began.Add(3 * time.Minute)) {
			t.Fatalf("%s: the test is wrong, the certificate begins at %v", step, c.NotBefore)
		}
		if s.Trust != TrustPublic || s.Waiting || s.Fingerprint == last.Fingerprint {
			t.Errorf("%s: the trust is %q, waiting is %v", step, s.Trust, s.Waiting)
		}
		a.manager.Confirm()
		last = s
		a.set(s.RenewAt)
	}
	if s := a.mustStart(); s.Fingerprint != last.Fingerprint || s.Trust != TrustPublic {
		t.Errorf("after a restart: %+v", s)
	}
}

// TestAnswerAfterASlowOrder shows that the later moment does not make the checks
// weaker.
func TestAnswerAfterASlowOrder(t *testing.T) {
	for name, c := range map[string]struct {
		from, to time.Duration
		want     Reason
	}{
		"ended during the order": {-time.Hour, 2 * time.Minute, ReasonExpired},
		"begins after the order": {3*time.Minute + time.Second, 90 * day, ReasonNotYetValid},
		"needs a renewal now":    {-time.Hour, time.Hour, ReasonAuthority},
	} {
		a, ca := withAuthority(t)
		slowly(a, ca, 3*time.Minute)
		ca.change = func(l *x509.Certificate) { l.NotBefore, l.NotAfter = now.Add(c.from), now.Add(c.to) }
		own := a.mustStart()
		if s := a.refresh(false, c.want); s.Fingerprint != own.Fingerprint {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

// TestOldOneEndsDuringTheOrder shows that a failed renewal does not keep a
// certificate that ended while the authority worked.
func TestOldOneEndsDuringTheOrder(t *testing.T) {
	a, ca := withAuthority(t)
	slowly(a, ca, 3*time.Minute)
	own := a.mustStart()
	good := a.refresh(true, "")
	a.manager.Confirm()
	ca.fail = errors.New("down")
	a.set(good.Ends.Add(-time.Minute))
	if s := a.refresh(true, ReasonAuthority); s.Fingerprint != own.Fingerprint || s.Trust != TrustPinned {
		t.Errorf("an expired certificate is in use until %v, and it is %v", s.Ends, a.now())
	}
}

// TestRollbackAfterASlowOrder shows that the way back uses the time of the
// return, and not the one of the order.
func TestRollbackAfterASlowOrder(t *testing.T) {
	for name, c := range map[string]struct {
		left time.Duration
		want Reason
	}{"still valid": {time.Hour, ""}, "ended during the order": {time.Minute, ReasonExpired}} {
		a, ca := withAuthority(t)
		slowly(a, ca, 3*time.Minute)
		a.mustStart()
		good := a.refresh(true, "")
		a.manager.Confirm()
		a.set(good.Ends.Add(-c.left))
		want := a.refresh(true, "")
		if c.want == "" {
			want = good
		}
		if err := a.manager.Rollback(); reason(err) != c.want {
			t.Errorf("%s: the return says %v", name, err)
		}
		if s := a.manager.State(); s.Fingerprint != want.Fingerprint || a.served() != want.Fingerprint || s.Trust != TrustPublic {
			t.Errorf("%s: %+v", name, s)
		}
	}
}
