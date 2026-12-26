package settings

import (
	"net/netip"
	"slices"
	"strings"

	"github.com/BunnyWay/magic-postgres/internal/acmecert"
	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// ACMEDirectory replaces the authority, for a test. The certificate needs no
// setting: the platform tells the public address.
const ACMEDirectory = "ACME_DIRECTORY"

// Variables of the platform. It sets them when it creates the container.
const (
	// PublicEndpoints is a list of IP:port, separated by commas. For a service
	// without a public address, it has the address of the computer.
	PublicEndpoints = "BUNNYNET_MC_PUBLIC_ENDPOINTS"
	// HostIP is the address of the computer. Many apps share it.
	HostIP = "BUNNYNET_MC_HOSTIP"
)

// postgresPort is the public port of Postgres in the template and the guides.
const postgresPort = 5432

// Public is the way from the internet to this container.
type Public struct {
	// Names are for the certificate: the domain of the customer, or the public
	// addresses.
	Names tlsconfig.Names
	// Wrong tells why no authority accepts the domain. Such a name is not a reason
	// to stop the start, because Postgres works without this certificate.
	Wrong error
	// Port80 tells that an authority can check the names.
	Port80 bool
}

// Public returns false if the platform names no public address for Postgres.
// Then nobody can prove a name, and the image must not ask an authority.
func (v Values) Public(environ []string) (Public, bool) {
	host := platform(environ, HostIP)
	if host == "" {
		// Nobody can tell the address of the computer from a public one.
		return Public{}, false
	}
	var public []netip.AddrPort
	for entry := range strings.SplitSeq(platform(environ, PublicEndpoints), ",") {
		entry = strings.TrimSpace(entry)
		at, err := netip.ParseAddrPort(entry)
		if err != nil || !at.Addr().Is4() || strings.HasPrefix(entry, host+":") {
			continue
		}
		if _, err := provable("", at.Addr()); err != nil {
			continue
		}
		public = append(public, at)
	}
	// The platform does not tell where a port leads. Only an address with the public
	// port of the template is for Postgres. Port 80 of the others can be for a web
	// app in the same pod, so the image must not take it.
	var all, checked []netip.Addr
	for _, at := range public {
		if at.Port() != postgresPort {
			continue
		}
		all = append(all, at.Addr())
		if slices.Contains(public, netip.AddrPortFrom(at.Addr(), 80)) {
			checked = append(checked, at.Addr())
		}
	}
	if len(all) == 0 {
		return Public{}, false
	}
	p := Public{Port80: len(checked) > 0}
	if p.Port80 {
		all = checked
	}
	if v.IsSet(TLSDomain) {
		all = nil
	}
	p.Names, p.Wrong = provable(v.Get(TLSDomain), all...)
	return p, true
}

// provable gives the names, or tells why no authority accepts them.
func provable(domain string, addresses ...netip.Addr) (tlsconfig.Names, error) {
	names, err := tlsconfig.NewNames(domain, addresses)
	if err == nil {
		err = names.Provable(true)
	}
	return names, err
}

// directory has the same rule as the connection itself.
func directory(v string) string {
	if acmecert.CheckDirectory(v) != nil {
		return "must be an address with `https://`, without a user, a password, `?`, or `#`"
	}
	return ""
}
