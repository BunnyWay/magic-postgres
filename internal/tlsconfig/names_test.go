package tlsconfig

import (
	"net/netip"
	"strings"
	"testing"
)

func addresses(texts ...string) (out []netip.Addr) {
	for _, t := range texts {
		out = append(out, netip.MustParseAddr(t))
	}
	return out
}

func mustNames(t *testing.T, domain string, all ...string) Names {
	t.Helper()
	n, err := NewNames(domain, addresses(all...))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNames(t *testing.T) {
	n := mustNames(t, "DB.Example.com", "2606:4700::1", "9.9.9.9", "::ffff:9.9.9.9", "9.9.9.9")
	if n.Domain() != "db.example.com" {
		t.Errorf("the domain is %q", n.Domain())
	}
	if got := n.Addresses(); len(got) != 2 || got[0].String() != "9.9.9.9" || got[1].String() != "2606:4700::1" {
		t.Errorf("the addresses are %v", got)
	}
	if n := mustNames(t, ""); n.Domain() != "" || len(n.Addresses()) != 0 {
		t.Error("no name must be possible, for an app without an address")
	}
}

func TestNamesRefuse(t *testing.T) {
	label := strings.Repeat("a", 64)
	for _, domain := range []string{
		"localhost", "*.example.com", "db.example.com.", "db..example.com", ".example.com", "-db.example.com", "db-.example.com",
		"db_1.example.com", "db.example.com:5432", "https://db.example.com", "db.example.com\n", " db.example.com", "dä.example.com",
		"203.0.113.7", "203.0.113", "2001:db8::1", label + ".example.com", strings.Repeat("abcdefg.", 32) + "com",
	} {
		if _, err := NewNames(domain, nil); reason(err) != ReasonNames {
			t.Errorf("%q: %v", domain, err)
		}
	}
	for _, a := range []netip.Addr{{}, netip.MustParseAddr("0.0.0.0"), netip.MustParseAddr("::"), netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("::1"), netip.MustParseAddr("fe80::1"), netip.MustParseAddr("2001:db8::1%eth0"),
		netip.MustParseAddr("224.0.0.1"), netip.MustParseAddr("255.255.255.255")} {
		if _, err := NewNames("", []netip.Addr{a}); reason(err) != ReasonNames {
			t.Errorf("%v: %v", a, err)
		}
	}
}

// TestProvable shows which names an authority can check from the internet.
func TestProvable(t *testing.T) {
	for name, c := range map[string]struct {
		names  Names
		port80 bool
		want   Reason
	}{
		"IPv4":                    {mustNames(t, "", "9.9.9.9"), true, ""},
		"IPv6":                    {mustNames(t, "", "2606:4700::1"), true, ""},
		"domain":                  {mustNames(t, "db.example.com", "9.9.9.9"), true, ""},
		"domain, address unknown": {mustNames(t, "db.example.com"), true, ""},
		"port closed":             {mustNames(t, "", "9.9.9.9"), false, ReasonPort},
		"domain, port closed":     {mustNames(t, "db.example.com"), false, ReasonPort},
		"no name":                 {mustNames(t, ""), true, ReasonNoPublicName},
		"private":                 {mustNames(t, "", "10.0.0.1"), true, ReasonNoPublicName},
		"one of two is private":   {mustNames(t, "", "9.9.9.9", "fd00::1"), true, ReasonNoPublicName},
		"provider network":        {mustNames(t, "", "100.64.0.1"), true, ReasonNoPublicName},
		"documentation":           {mustNames(t, "", "203.0.113.7"), true, ReasonNoPublicName},
		"IPv6 documentation":      {mustNames(t, "", "2001:db8::1"), true, ReasonNoPublicName},
		"reserved domain":         {mustNames(t, "db.internal"), true, ReasonNoPublicName},
	} {
		if got := reason(c.names.Provable(c.port80)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
