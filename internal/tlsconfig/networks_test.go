package tlsconfig

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// reason returns the reason of a problem, or the text of any other error.
func reason(err error) Reason {
	var p *Problem
	if errors.As(err, &p) {
		return p.Reason
	}
	if err != nil {
		return Reason("not a problem: " + err.Error())
	}
	return ""
}

func texts(all []netip.Prefix) (out []string) {
	for _, p := range all {
		out = append(out, p.String())
	}
	return out
}

func TestNetworks(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"one address":             {"203.0.113.7", "203.0.113.7/32"},
		"spaces and order":        {" 203.0.113.0/24 ,198.51.100.7\n", "198.51.100.7/32 203.0.113.0/24"},
		"bits of the host":        {"203.0.113.7/24", "203.0.113.0/24"},
		"the same twice":          {"203.0.113.7,203.0.113.7/32", "203.0.113.7/32"},
		"one inside another":      {"203.0.113.7,203.0.113.0/24,203.0.113.128/25", "203.0.113.0/24"},
		"all, because it says so": {"0.0.0.0/0", "0.0.0.0/0"},
	} {
		n, err := ParseNetworks(c.in)
		if got := strings.Join(texts(n.List()), " "); err != nil || got != c.want {
			t.Errorf("%s: %q, %v, want %q", name, got, err, c.want)
		}
	}
}

// TestNetworksRefuse shows that a wrong list is an error, and never a list for
// everyone or a shorter list.
func TestNetworksRefuse(t *testing.T) {
	for _, in := range []string{
		"", " ", ",", "203.0.113.7,", "203.0.113.7,,203.0.113.8", "example.com", "203.0.113", "203.0.113.07",
		"203.0.113.0/33", "203.0.113.0/-1", "203.0.113.0/08", "203.0.113.0/", "fe80::1%eth0", "fe80::%eth0/64",
		"203.0.113.7:5432", "[2001:db8::1]", "203.0.113.1-203.0.113.9", "203.0.113.7 203.0.113.8", "*", "all",
		// An address for "nothing" is probably an error for "everyone".
		"0.0.0.0",
		// Only IPv4, also if the rest of the list is correct.
		"2001:db8::1", "2001:db8::/32", "::", "::/0", "0.0.0.0/0, ::/0", "::ffff:203.0.113.7", "::ffff:203.0.113.0/120",
	} {
		n, err := ParseNetworks(in)
		if reason(err) != ReasonNetworks || len(n.List()) != 0 {
			t.Errorf("%q: %v, %v", in, n.List(), err)
		}
		if long := strings.TrimSpace(in); len(long) > 6 && strings.Contains(err.Error(), long) {
			t.Errorf("the problem repeats the value %q", in)
		}
	}
	_, err := ParseNetworks("203.0.113.7, nonsense")
	if err == nil || !strings.Contains(err.Error(), "number 2") {
		t.Errorf("the problem does not name the entry: %v", err)
	}
}

func TestNetworksAreCopies(t *testing.T) {
	n := Everyone()
	n.List()[0] = netip.MustParsePrefix("203.0.113.7/32")
	if got := texts(Everyone().List()); !slices.Equal(got, []string{"0.0.0.0/0"}) || !slices.Equal(texts(n.List()), got) {
		t.Errorf("everyone is %v", got)
	}
	if len((Networks{}).List()) != 0 {
		t.Error("the zero value must be nobody")
	}
}
