package access

import (
	"net/netip"
	"strings"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// Outside are the rules while Postgres listens on all addresses. Each
// connection over the network needs TLS and the password.
//
// This is also true for the pod. A proxy of the platform can make a connection
// from outside look like one from the pod, and nobody proved that this does not
// happen.
func Outside(o tlsconfig.Outside) string {
	networks := append([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}, o.Networks()...)
	var b strings.Builder
	b.WriteString(Closed)
	for _, n := range networks {
		b.WriteString("hostssl all all " + n.String() + " scram-sha-256\n")
	}
	return b.String()
}
