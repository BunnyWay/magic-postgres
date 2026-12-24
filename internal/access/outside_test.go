package access

import (
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// TestOutside shows that each line for the network needs TLS and the password.
func TestOutside(t *testing.T) {
	const pod = Closed + "hostssl all all 127.0.0.1/32 scram-sha-256\nhostssl all all ::1/128 scram-sha-256\n"
	if got := Outside(tlsconfig.InternalOnly()); got != pod {
		t.Errorf("nobody outside: %q", got)
	}

	folder := func(name string) *tlsconfig.Folder {
		f, err := tlsconfig.OpenFolder(t.TempDir()+"/"+name, "", tlsconfig.NoGroup)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	m, err := tlsconfig.New(tlsconfig.Config{Store: folder("store"), Active: folder("active")})
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	networks, err := tlsconfig.ParseNetworks("203.0.113.7, 2001:db8::/32, 10.0.0.1/8")
	if err != nil {
		t.Fatal(err)
	}
	o, err := s.Open(networks)
	if err != nil {
		t.Fatal(err)
	}
	got := Outside(o)
	rest, ok := strings.CutPrefix(got, pod)
	if want := "hostssl all all 10.0.0.0/8 scram-sha-256\nhostssl all all 203.0.113.7/32 scram-sha-256\nhostssl all all 2001:db8::/32 scram-sha-256\n"; !ok || rest != want {
		t.Errorf("the rules are %q", got)
	}
}
