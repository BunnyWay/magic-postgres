package tlsconfig

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Networks are the addresses that can connect from outside. The zero value is
// nobody, so a forgotten value never opens the database.
type Networks struct{ list []netip.Prefix }

// Everyone is the default of the customer: each address.
func Everyone() Networks {
	return Networks{[]netip.Prefix{netip.PrefixFrom(netip.IPv4Unspecified(), 0)}}
}

// List returns the networks in order. None is inside another.
func (n Networks) List() []netip.Prefix { return slices.Clone(n.list) }

// ParseNetworks reads IPv4 addresses and ranges, separated by commas. One wrong
// entry makes the complete list wrong. An empty list is wrong too: only the
// caller knows if the customer set nothing, and then it uses Everyone.
func ParseNetworks(text string) (Networks, error) {
	var all []netip.Prefix
	for i, entry := range strings.Split(text, ",") {
		p, wrong := network(strings.TrimSpace(entry))
		if wrong != "" {
			return Networks{}, problem(ReasonNetworks, fmt.Sprintf("entry number %d %s", i+1, wrong))
		}
		all = append(all, p)
	}
	// The larger networks are first, so each network meets those around it.
	slices.SortFunc(all, func(a, b netip.Prefix) int { return a.Bits() - b.Bits() })
	var n Networks
	for _, p := range all {
		if !slices.ContainsFunc(n.list, func(larger netip.Prefix) bool { return larger.Overlaps(p) }) {
			n.list = append(n.list, p)
		}
	}
	slices.SortFunc(n.list, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })
	return n, nil
}

func network(entry string) (p netip.Prefix, wrong string) {
	const unknown = "is not an IPv4 address or range"
	if !strings.Contains(entry, "/") {
		a, err := netip.ParseAddr(entry)
		if err != nil || !a.Is4() {
			return p, unknown
		}
		if a.IsUnspecified() {
			return p, "is no address of a client. For all addresses, add the length `/0`"
		}
		return netip.PrefixFrom(a, a.BitLen()), ""
	}
	p, err := netip.ParsePrefix(entry)
	if err != nil || !p.Addr().Is4() {
		return p, unknown
	}
	return p.Masked(), ""
}
