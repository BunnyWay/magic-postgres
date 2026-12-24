package tlsconfig

import (
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// Names are what a client can write as the host. They come only from the
// settings and from the platform, and never from a client.
type Names struct {
	domain    string
	addresses []netip.Addr
}

// Domain is the domain of the customer in small letters, or empty.
func (n Names) Domain() string { return n.domain }

// Addresses are the public addresses of the app, in order.
func (n Names) Addresses() []netip.Addr { return slices.Clone(n.addresses) }

var domainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])\z`)

// NewNames checks the domain and the addresses. Both are optional.
func NewNames(domain string, addresses []netip.Addr) (Names, error) {
	n := Names{domain: strings.ToLower(domain)}
	if domain != "" && (len(domain) > 253 || !domainPattern.MatchString(n.domain)) {
		return Names{}, problem(ReasonNames, "the domain must be one complete name, for example `db.example.com`")
	}
	for _, a := range addresses {
		if a = a.Unmap(); !a.IsGlobalUnicast() || a.Zone() != "" {
			return Names{}, problem(ReasonNames, "an address of the app is not possible for a client outside")
		}
		n.addresses = append(n.addresses, a)
	}
	slices.SortFunc(n.addresses, netip.Addr.Compare)
	n.addresses = slices.Compact(n.addresses)
	return n, nil
}

// Provable tells if an authority can check the names from the internet. With a
// domain, the authority checks only the domain. "port80" must come from the
// platform.
func (n Names) Provable(port80 bool) error {
	asked := n.asked()
	switch {
	case asked.domain != "":
		if slices.ContainsFunc(reservedDomains, func(end string) bool { return strings.HasSuffix(asked.domain, end) }) {
			return problem(ReasonNoPublicName, "the domain exists only in a private network")
		}
	case len(asked.addresses) == 0:
		return problem(ReasonNoPublicName, "")
	case slices.ContainsFunc(asked.addresses, func(a netip.Addr) bool { return !public(a) }):
		return problem(ReasonNoPublicName, "an address of the app is not public")
	}
	if !port80 {
		return problem(ReasonPort, "")
	}
	return nil
}

// asked are the names for an authority. A certificate for both a domain and an
// address fails completely if one of them fails.
func (n Names) asked() Names {
	if n.domain != "" {
		return Names{domain: n.domain}
	}
	return n
}

var reservedDomains = []string{".local", ".localhost", ".internal", ".test", ".example", ".invalid", ".onion", ".arpa"}

// special are the networks of the IANA registries that no authority accepts.
// For IPv6, everything outside 2000::/3 is special too.
var special = prefixes("0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24",
	"203.0.113.0/24", "224.0.0.0/3", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20")

var internet6 = netip.MustParsePrefix("2000::/3")

func public(a netip.Addr) bool {
	return (a.Is4() || internet6.Contains(a)) && !slices.ContainsFunc(special, func(p netip.Prefix) bool { return p.Contains(a) })
}

func prefixes(all ...string) (out []netip.Prefix) {
	for _, p := range all {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}
