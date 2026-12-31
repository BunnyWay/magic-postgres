package docker

import (
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
)

// Network is a private network of one test, with IPv4 and IPv6. It has no way
// to the internet.
type Network struct {
	t         *testing.T
	name      string
	four, six string
}

// NewNetwork creates a network. It lives as long as the test.
func NewNetwork(t *testing.T) *Network {
	t.Helper()
	return newNetwork(t, "fd6d")
}

// NewPublicNetwork is the same, but the image takes its IPv6 addresses for
// public ones. Nobody on the internet has them: IANA reserves 3000::/4. So a
// mistake in a test reaches nobody.
func NewPublicNetwork(t *testing.T) *Network {
	t.Helper()
	return newNetwork(t, "3ffd")
}

func newNetwork(t *testing.T, prefix string) *Network {
	t.Helper()
	var err error
	// Another network can have the same addresses.
	for range 20 {
		var b [2]byte
		rand.Read(b[:])
		n := &Network{t: t, name: "magic-test-" + strings.ToLower(rand.Text()[:12]),
			four: fmt.Sprintf("10.%d.%d.", 128+b[0]%64, b[1]), six: fmt.Sprintf("%s:%x:%x::", prefix, b[0], b[1])}
		if _, err = run(nil, "network", "create", "--internal", "--label", label, "--ipv6",
			"--subnet", n.four+"0/24", "--subnet", n.six+"/64", n.name); err == nil {
			t.Cleanup(func() { run(nil, "network", "rm", "-f", n.name) })
			return n
		}
	}
	t.Fatal(err)
	return nil
}

// Four and Six return the addresses of a computer in the network.
func (n *Network) Four(host int) string { return fmt.Sprintf("%s%d", n.four, host) }
func (n *Network) Six(host int) string  { return fmt.Sprintf("%s%x", n.six, host) }

// Join gives a running container two addresses in the network.
func (n *Network) Join(c *Container, host int) {
	n.t.Helper()
	must(n.t, nil, "network", "connect", "--ip", n.Four(host), "--ip6", n.Six(host), n.name, c.ID)
}

// Client starts a container that only waits. It is a computer outside the pod.
func (n *Network) Client(image string, host int) *Container {
	n.t.Helper()
	id := must(n.t, nil, "run", "-d", "--label", label, "--network", n.name, "--ip", n.Four(host), "--ip6", n.Six(host),
		"--entrypoint", "sleep", image, "infinity")
	n.t.Cleanup(func() { run(nil, "rm", "-f", id) })
	return &Container{t: n.t, ID: id}
}

// Put writes a file in a running container, for one user. The new file replaces
// the old one in one step.
func (c *Container) Put(path, content, owner string) {
	c.t.Helper()
	must(c.t, strings.NewReader(content), "exec", "-i", c.ID, "sh", "-ec",
		`umask 077; cat > "$1.new"; chown "$2" "$1.new"; mv "$1.new" "$1"`, "sh", path, owner)
}

// Leave cuts the network of a running container without a message to the other
// side. Join with the same number ends the cut.
func (n *Network) Leave(c *Container) {
	n.t.Helper()
	must(n.t, nil, "network", "disconnect", n.name, c.ID)
}
