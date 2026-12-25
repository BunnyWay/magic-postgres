package tlsconfig

import (
	"errors"
	"os"
	"testing"
	"time"
)

// opens tells why clients outside cannot connect with this state.
func opens(s State) Reason {
	_, err := s.Open(Everyone())
	return reason(err)
}

// TestStartAfterTheEnd shows that a restart does not give the self-signed
// certificate to clients that knew one of an authority.
func TestStartAfterTheEnd(t *testing.T) {
	a, ca := withAuthority(t)
	own := a.mustStart()
	if got := opens(own); got != "" {
		t.Fatalf("before the first certificate: %q", got)
	}
	good := a.refresh(true, "")
	a.manager.Confirm()
	a.set(good.Ends.Add(time.Second))

	// The pod still has TLS, and the start does not wait for the authority.
	s := a.mustStart()
	if s.Fingerprint != own.Fingerprint || a.served() != own.Fingerprint || !s.Waiting || ca.requests() != 1 {
		t.Fatalf("the start gives %+v after %d requests", s, ca.requests())
	}
	if got := opens(s); got != ReasonExpired {
		t.Errorf("a start with an expired certificate: %q", got)
	}
	ca.fail = errors.New("down")
	if got := opens(a.refresh(false, ReasonAuthority)); got != ReasonExpired {
		t.Errorf("after a failure: %q", got)
	}
	ca.fail = nil
	if s := a.refresh(true, ""); s.Trust != TrustPublic || opens(s) != "" {
		t.Errorf("after the renewal: %+v", s)
	}
}

// TestEndWhileItRuns is the same without a restart.
func TestEndWhileItRuns(t *testing.T) {
	a, ca := withAuthority(t)
	a.mustStart()
	good := a.refresh(true, "")
	a.manager.Confirm()
	ca.fail = errors.New("down")
	a.set(good.Ends.Add(time.Second))
	if got := opens(a.refresh(true, ReasonAuthority)); got != ReasonExpired {
		t.Errorf("got %q", got)
	}
}

// TestUnusableIsNotMissing shows that only an authority that never gave a
// certificate permits the self-signed one.
func TestUnusableIsNotMissing(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*app)
		want   Reason
	}{
		"damaged":      {func(a *app) { _ = os.Truncate(a.stored(issuedFile), 100) }, ReasonFile},
		"all can read": {func(a *app) { _ = os.Chmod(a.stored(issuedFile), 0o644) }, ReasonFile},
		"clock behind": {func(a *app) { a.wait(-2 * day) }, ReasonNotYetValid},
		"other names":  {func(a *app) { a.config.Names = mustNames(t, "db.example.com") }, ReasonOtherNames},
		"other roots":  {func(a *app) { a.config.Roots = newAuthority(t).roots() }, ReasonUntrusted},
		// The customer does not want an authority any more.
		"no authority": {func(a *app) { a.config.Issuer = nil }, ""},
	} {
		a, _ := withAuthority(t)
		a.mustStart()
		a.refresh(true, "")
		a.manager.Confirm()
		c.change(a)
		s := a.mustStart()
		if got := opens(s); got != c.want || s.Trust != TrustPinned {
			t.Errorf("%s: %q, want %q, with %+v", name, got, c.want, s)
		}
	}
}

// TestRollbackDoesNotForget shows that a refused certificate does not hide the
// expired one that it replaced.
func TestRollbackDoesNotForget(t *testing.T) {
	a, ca := withAuthority(t)
	a.mustStart()
	good := a.refresh(true, "")
	a.manager.Confirm()
	a.set(good.Ends.Add(time.Second))
	a.mustStart()
	a.refresh(true, "")
	if err := a.manager.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := opens(a.manager.State()); got != ReasonExpired {
		t.Errorf("after the return: %q", got)
	}
	ca.fail = errors.New("down")
	if got := opens(a.refresh(false, ReasonAuthority)); got != ReasonMissing {
		t.Errorf("after a failure: %q", got)
	}
	if got := opens(a.mustStart()); got != ReasonMissing {
		t.Errorf("after a restart: %q", got)
	}
	ca.fail = nil
	if s := a.refresh(true, ""); s.Trust != TrustPublic || opens(s) != "" {
		t.Errorf("after the renewal: %+v", s)
	}

	// Postgres refused the first one, so no client ever knew it.
	a, _ = withAuthority(t)
	a.mustStart()
	a.refresh(true, "")
	if err := a.manager.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := opens(a.mustStart()); got != "" {
		t.Errorf("without an earlier one: %q", got)
	}
}
