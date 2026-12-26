package settings

import (
	"net/netip"
	"regexp"
	"strings"

	"github.com/BunnyWay/magic-postgres/internal/acmecert"
	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// The settings for a certificate of an authority. They work only together, so
// that no part of it happens without a decision of the customer.
const (
	ACMEDirectory   = "ACME_DIRECTORY"
	ACMEAcceptTerms = "ACME_ACCEPT_TERMS"
	ACMEListen      = "ACME_LISTEN"
	ACMEPublicIPs   = "ACME_PUBLIC_IPS"
	ACMEProfile     = "ACME_PROFILE"
)

// ACME tells how to get a certificate from an authority.
type ACME struct {
	Directory, Profile string
	AcceptTerms        bool
	// Names are what the authority proves.
	Names tlsconfig.Names
	// Listen is the address in the container for port 80 of the public address.
	Listen netip.AddrPort
}

// ACME returns nil if the customer does not want an authority.
func (v Values) ACME() (*ACME, error) {
	if !v.IsSet(ACMEDirectory) {
		return nil, nil
	}
	names, err := v.acmeNames()
	if err != nil {
		return nil, err
	}
	at, err := netip.ParseAddrPort(v.Get(ACMEListen))
	if err != nil {
		return nil, &tlsconfig.Problem{Reason: acmecert.ReasonEndpoint}
	}
	return &ACME{Directory: v.Get(ACMEDirectory), Profile: v.Get(ACMEProfile), AcceptTerms: v.Get(ACMEAcceptTerms) == "yes", Names: names, Listen: at}, nil
}

func (v Values) acmeNames() (tlsconfig.Names, error) {
	var addresses []netip.Addr
	if v.IsSet(ACMEPublicIPs) {
		var err error
		if addresses, err = addressList(v.Get(ACMEPublicIPs)); err != nil {
			return tlsconfig.Names{}, err
		}
	}
	names, err := tlsconfig.NewNames(v.Get(TLSDomain), addresses)
	if err != nil {
		return tlsconfig.Names{}, err
	}
	// ACMEListen is the promise about port 80.
	return names, names.Provable(true)
}

// acme finds ACME settings that do not work together.
func (v Values) acme() (problems []string) {
	some := false
	for _, name := range []string{ACMEDirectory, ACMEAcceptTerms, ACMEListen, ACMEPublicIPs, ACMEProfile} {
		some = some || v.IsSet(name)
	}
	if !some {
		return nil
	}
	var missing []string
	for _, name := range []string{ACMEDirectory, ACMEAcceptTerms, ACMEListen} {
		if !v.IsSet(name) {
			missing = append(missing, name)
		}
	}
	if !v.IsSet(TLSDomain) && !v.IsSet(ACMEPublicIPs) {
		missing = append(missing, TLSDomain+" or "+ACMEPublicIPs)
	}
	switch {
	case v.IsSet(TLSCertificate):
		return []string{ACMEDirectory + " and " + TLSCertificate + " must not be set together. Select one."}
	case len(missing) > 0:
		return []string{"The ACME settings are not complete. Set also: " + strings.Join(missing, ", ") + "."}
	case v.IsSet(TLSDomain) && v.IsSet(ACMEPublicIPs):
		return []string{TLSDomain + " and " + ACMEPublicIPs + " must not be set together. Select one."}
	case v.Get(TLSDomain) != "":
		if _, err := v.acmeNames(); err != nil {
			return []string{TLSDomain + " cannot work with an authority: " + err.Error() + "."}
		}
	}
	return nil
}

// directory has the same rule as the connection itself.
func directory(v string) string {
	if acmecert.CheckDirectory(v) != nil {
		return "must be an address with `https://`, without a user, a password, `?`, or `#`"
	}
	return ""
}

func accepted(v string) string {
	if v != "yes" {
		return "must be `yes`. If you do not accept the terms of the authority, remove all `ACME_` settings"
	}
	return ""
}

// listen needs the address too, so that nobody opens a port by accident.
func listen(v string) string {
	if a, err := netip.ParseAddrPort(v); err != nil || a.Port() == 0 || a.Addr().Zone() != "" {
		return "must be an IP address of the container and a port, for example `0.0.0.0:80`"
	}
	return ""
}

func addressList(v string) (all []netip.Addr, err error) {
	for _, entry := range strings.Split(v, ",") {
		a, err := netip.ParseAddr(strings.TrimSpace(entry))
		if err != nil {
			// The cause has the value.
			return nil, &tlsconfig.Problem{Reason: tlsconfig.ReasonNames}
		}
		all = append(all, a)
	}
	return all, nil
}

func publicIPs(v string) string {
	all, err := addressList(v)
	if err == nil {
		var names tlsconfig.Names
		if names, err = tlsconfig.NewNames("", all); err == nil {
			err = names.Provable(true)
		}
	}
	if err != nil {
		return "must be public IPv4 addresses without a range, separated by commas"
	}
	return ""
}

var profilePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}\z`)

func profile(v string) string {
	if !profilePattern.MatchString(v) {
		return "must have 1 to 64 letters, numbers, dots, dashes, or underscores"
	}
	return ""
}
