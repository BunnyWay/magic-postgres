package tlsconfig

import "net/netip"

// Outside tells who can connect from outside the pod.
//
// There are two cases only. Either nobody can, or the networks can, and then
// each connection needs TLS and the password. No value permits a connection
// from outside without TLS. The zero value is nobody.
type Outside struct{ networks Networks }

// InternalOnly is the fallback when there is no usable certificate. The
// containers of the pod still connect with the password.
func InternalOnly() Outside { return Outside{} }

// Open permits connections from the networks. It needs a certificate that the
// manager published, so a problem with TLS cannot open the database. It refuses
// a self-signed one that replaces one of an authority.
func (s State) Open(n Networks) (Outside, error) {
	switch {
	case s.material == nil:
		return InternalOnly(), problem(ReasonMissing, "")
	case s.Downgrade != nil:
		return InternalOnly(), s.Downgrade
	case len(n.list) == 0:
		return InternalOnly(), problem(ReasonNetworks, "the list is empty")
	}
	return Outside{n}, nil
}

// InternalOnly tells if nobody can connect from outside.
func (o Outside) InternalOnly() bool { return len(o.networks.list) == 0 }

// Networks are the networks that can connect with TLS and the password.
func (o Outside) Networks() []netip.Prefix { return o.networks.List() }
