package tlsconfig

import (
	"os"
	"testing"
)

// TestOtherSetup shows which certificate a start uses if the one of the authority
// is not usable. None of these cases closes the access. A client can keep its copy
// of the self-signed one, also for a new address.
func TestOtherSetup(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*app)
		// keeps tells that the certificate of the authority stays.
		keeps   bool
		warning Reason
	}{
		"clock behind": {func(a *app) { a.wait(-2 * day) }, true, ""},
		"damaged":      {func(a *app) { _ = os.Truncate(a.stored(issuedFile), 100) }, false, ReasonFile},
		"all can read": {func(a *app) { _ = os.Chmod(a.stored(issuedFile), 0o644) }, false, ReasonFile},
		"other names":  {func(a *app) { a.config.Names = mustNames(t, "db.example.com") }, false, ""},
		"other roots":  {func(a *app) { a.config.Roots = newAuthority(t).roots() }, false, ""},
		// The customer does not want an authority any more.
		"no authority": {func(a *app) { a.config.Issuer = nil }, false, ""},
	} {
		a, _ := withAuthority(t)
		own := a.mustStart()
		good := a.refresh(true, "")
		a.manager.Confirm()
		c.change(a)
		s := a.mustStart()
		if _, err := s.Open(Everyone()); err != nil || (s.Fingerprint == good.Fingerprint) != c.keeps || (s.Trust == TrustPublic) != c.keeps || reason(s.Warning) != c.warning {
			t.Errorf("%s: %+v, %v", name, s, err)
		}
		if !c.keeps && name != "no authority" && s.Fingerprint != own.Fingerprint {
			t.Errorf("%s: there is a new self-signed certificate", name)
		}
	}
}
