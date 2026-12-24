package tlsconfig

import "testing"

// TestOutside shows that only a certificate and a list together open the
// database.
func TestOutside(t *testing.T) {
	s := newApp(t).mustStart()
	n, err := ParseNetworks("203.0.113.7")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		state    State
		networks Networks
		want     Reason
	}{
		"both":           {s, n, ""},
		"everyone":       {s, Everyone(), ""},
		"no certificate": {State{}, Everyone(), ReasonMissing},
		// Somebody can fill the public fields of a state by hand.
		"invented state": {State{File: s.File, Fingerprint: s.Fingerprint, Trust: s.Trust, Ends: s.Ends}, n, ReasonMissing},
		"no list":        {s, Networks{}, ReasonNetworks},
	} {
		o, err := c.state.Open(c.networks)
		if reason(err) != c.want || o.InternalOnly() != (c.want != "") || (len(o.Networks()) == 0) != o.InternalOnly() {
			t.Errorf("%s: %+v, %v", name, o, err)
		}
	}
	if o := InternalOnly(); !o.InternalOnly() || len(o.Networks()) != 0 {
		t.Error("the fallback is not closed")
	}
	if !(Outside{}).InternalOnly() {
		t.Error("an empty value must be closed")
	}
}
