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
//
// The replication role cannot use a normal session. Only the networks in the
// list can use it for replication. The pod has no extra permission.
func Outside(o tlsconfig.Outside, role string, replicate bool) string {
	networks := append([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}, o.Networks()...)
	var b strings.Builder
	if role != "" {
		b.WriteString(Without(role, ""))
		if replicate {
			for _, n := range o.Networks() {
				b.WriteString("hostssl replication " + role + " " + n.String() + " scram-sha-256\n")
			}
		}
	}
	b.WriteString(Closed)
	for _, n := range networks {
		b.WriteString("hostssl all all " + n.String() + " scram-sha-256\n")
	}
	return b.String()
}

// Without puts a refusal of all database sessions of a role before other rules.
func Without(role, rules string) string {
	return "local all " + role + " reject\nhost all " + role + " all reject\n" + rules
}
