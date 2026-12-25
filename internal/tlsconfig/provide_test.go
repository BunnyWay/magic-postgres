package tlsconfig

import (
	"testing"
	"time"
)

// TestProvide replaces the pair of the customer while the database runs.
func TestProvide(t *testing.T) {
	ca := newAuthority(t)
	pair := func(end time.Duration) *Material {
		key, c := newKey(t), leaf("db.example.com")
		c.NotAfter = now.Add(end)
		m, err := Parse(ca.sign(key.Public(), c), keyPEM(t, key), now)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	a, first, second := newApp(t), pair(10*day), pair(20*day)
	a.config.Provided = first
	a.mustStart()

	if err := a.manager.Provide(second); err != nil {
		t.Fatal(err)
	}
	if s := a.refresh(true, ""); s.Fingerprint != second.Fingerprint() {
		t.Error("the new pair is not in use")
	}
	// Postgres did not accept it. The next refresh must not try it again.
	if err := a.manager.Rollback(); err != nil {
		t.Fatal(err)
	}
	if s := a.refresh(false, ""); s.Fingerprint != first.Fingerprint() {
		t.Error("the old pair is not in use")
	}

	// After the end of the old one, a new one still works.
	a.wait(11 * day)
	if _, changed, err := a.manager.Refresh(t.Context()); changed || reason(err) != ReasonExpired {
		t.Errorf("changed is %v, and the problem is %v", changed, err)
	}
	if err := a.manager.Provide(second); err != nil {
		t.Fatal(err)
	}
	a.refresh(true, "")

	own := newApp(t)
	own.mustStart()
	if err := own.manager.Provide(second); reason(err) != ReasonSetup {
		t.Errorf("a self-signed certificate changes to %v", err)
	}
	if err := a.manager.Provide(nil); reason(err) != ReasonSetup {
		t.Errorf("no pair gives %v", err)
	}
}
