package alerts

import (
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// label is one part of a host name. A name in other letters needs its xn-- form.
var label = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// inside are the ends of names that only a machine or a private network knows.
// The check of the address finds the others, just before the connection.
var inside = []string{".localhost", ".local", ".internal", ".home.arpa"}

// parse reads the address of a webhook. Its errors never have a part of the
// address, so the error of url.Parse stays here.
func parse(text string) (*url.URL, error) {
	u, err := url.Parse(text)
	switch {
	case err != nil || text == "":
		return nil, ReasonFormat
	case u.Scheme != "https":
		return nil, ReasonHTTPS
	case u.User != nil:
		return nil, ReasonUser
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, ReasonFormat
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return nil, ReasonFormat
	}
	if a, err := netip.ParseAddr(u.Hostname()); err == nil {
		switch {
		case a.Zone() != "":
			return nil, ReasonFormat
		case !public(a):
			return nil, ReasonPrivate
		}
		return u, nil
	}
	return u, name(u.Hostname())
}

func name(host string) error {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	labels := strings.Split(host, ".")
	for _, l := range labels {
		if !label.MatchString(l) {
			return ReasonFormat
		}
	}
	// Some programs read a name with a number at the end as an IPv4 address.
	if last := labels[len(labels)-1]; len(host) > 253 || last[0] >= '0' && last[0] <= '9' {
		return ReasonFormat
	}
	if len(labels) == 1 {
		return ReasonPrivate
	}
	for _, end := range inside {
		if strings.HasSuffix(host, end) {
			return ReasonPrivate
		}
	}
	return nil
}

// internet is the only part of IPv6 that has public addresses.
var internet = netip.MustParsePrefix("2000::/3")

// reserved are the other addresses that are not public. The source is the IANA
// list of special addresses, for IPv4 and for IPv6.
var reserved = prefixes(
	"0.0.0.0/8", "10.0.0.0/8", "127.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
	// The metadata of a cloud is link-local, or in one of the next three.
	"169.254.0.0/16",
	"100.64.0.0/10", "192.0.0.0/24", "168.63.129.16/32",
	// Documentation, old tunnels, tests, multicast, and the future.
	"192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", "192.88.99.0/24", "198.18.0.0/15",
	"224.0.0.0/4", "240.0.0.0/4",
	// Tunnels, which can have a private IPv4 address inside, and documentation.
	"2001::/23", "2002::/16", "2001:db8::/32", "3fff::/20",
)

func prefixes(list ...string) (all []netip.Prefix) {
	for _, p := range list {
		all = append(all, netip.MustParsePrefix(p))
	}
	return all
}

// public tells if the image can connect to an address.
func public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.Zone() != "" || a.Is6() && !internet.Contains(a) {
		return false
	}
	for _, p := range reserved {
		if p.Contains(a) {
			return false
		}
	}
	return true
}
