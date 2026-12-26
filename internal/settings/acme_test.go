package settings

import (
	"slices"
	"strings"
	"testing"
)

const authority = "https://authority.example.com/directory"

func acmeEnv(more ...string) []string {
	return append([]string{ACMEDirectory + "=" + authority, ACMEAcceptTerms + "=yes", ACMEListen + "=0.0.0.0:80"}, more...)
}

func TestACME(t *testing.T) {
	for name, c := range map[string]struct {
		env    []string
		domain string
		ips    int
	}{
		"domain":    {acmeEnv(TLSDomain + "=db.example.com"), "db.example.com", 0},
		"addresses": {acmeEnv(ACMEPublicIPs+"=9.9.9.9, 8.8.8.8", ACMEProfile+"=shortlived"), "", 2},
	} {
		v, problems, warnings := Load(c.env)
		if len(problems)+len(warnings)+len(v.NotReady()) > 0 {
			t.Errorf("%s: %v %v %v", name, problems, warnings, v.NotReady())
			continue
		}
		a, err := v.ACME()
		if err != nil || a == nil {
			t.Errorf("%s: %+v %v", name, a, err)
			continue
		}
		if !a.AcceptTerms || a.Directory != authority || a.Listen.String() != "0.0.0.0:80" || a.Names.Domain() != c.domain || len(a.Names.Addresses()) != c.ips {
			t.Errorf("%s: %+v", name, a)
		}
	}
}

// TestACMEIsOff shows that no other setting causes a request to an authority.
func TestACMEIsOff(t *testing.T) {
	for _, env := range [][]string{nil, {AllowedIPs + "=0.0.0.0/0"}, {AllowedIPs + "=0.0.0.0/0", TLSDomain + "=db.example.com"}} {
		v, problems, _ := Load(env)
		if a, err := v.ACME(); a != nil || err != nil || len(problems) > 0 {
			t.Errorf("%v: %+v %v %v", env, a, err, problems)
		}
	}
	// The domain alone still has no effect, and the image says so.
	v, _, _ := Load([]string{TLSDomain + "=db.example.com"})
	if !slices.Contains(v.NotReady(), TLSDomain) {
		t.Error("nobody hears that the domain has no effect")
	}
}

// TestACMENeedsEachDecision leaves out or damages one setting at a time.
func TestACMENeedsEachDecision(t *testing.T) {
	name := TLSDomain + "=db.example.com"
	for _, c := range []struct {
		env  []string
		want string
	}{
		{[]string{ACMEDirectory + "=" + authority, ACMEListen + "=0.0.0.0:80", name}, ACMEAcceptTerms},
		{[]string{ACMEDirectory + "=" + authority, ACMEAcceptTerms + "=yes", name}, ACMEListen},
		{[]string{ACMEAcceptTerms + "=yes", ACMEListen + "=0.0.0.0:80", name}, ACMEDirectory},
		{[]string{ACMEPublicIPs + "=9.9.9.9"}, ACMEDirectory},
		{[]string{ACMEProfile + "=shortlived"}, ACMEDirectory},
		{acmeEnv(), TLSDomain + " or " + ACMEPublicIPs},
		{acmeEnv(name, ACMEPublicIPs+"=9.9.9.9"), "Select one"},
		{acmeEnv(ACMEPublicIPs+"=9.9.9.9", TLSCertificate+"=-----BEGIN -----END ", TLSKey+"=-----BEGIN -----END "), "Select one"},
		{acmeEnv(TLSDomain + "=db.internal"), "private network"},
		{append(acmeEnv(name), ACMEAcceptTerms+"=no"), ACMEAcceptTerms + " must be"},
	} {
		v, problems, _ := Load(c.env)
		if len(problems) != 1 || !strings.Contains(problems[0], c.want) {
			t.Errorf("%v: %v", c.env, problems)
		}
		if strings.Contains(strings.Join(problems, ""), "authority.example.com") {
			t.Errorf("a value is in %v", problems)
		}
		if a, err := v.ACME(); a != nil && err == nil && a.AcceptTerms && a.Listen.IsValid() && len(problems) == 0 {
			t.Errorf("%v: it is on", c.env)
		}
	}
}

func TestACMEValues(t *testing.T) {
	for name, values := range map[string][]string{
		// A plain port would silently mean all addresses.
		ACMEListen:      {"80", ":80", "0.0.0.0", "0.0.0.0:0", "localhost:80", "[fe80::1%eth0]:80"},
		ACMEDirectory:   {"http://a.example.com/", "a.example.com", "https://user:secret@a.example.com/", "https://a.example.com/?key=secret", "https:///x"},
		ACMEAcceptTerms: {"no", "true", "YES", "on"},
		ACMEPublicIPs:   {"10.0.0.1", "127.0.0.1", "203.0.113.7", "9.9.9.0/24", "9.9.9.9,", "db.example.com"},
		ACMEProfile:     {"a b", "a\nb", strings.Repeat("a", 65)},
	} {
		s, _ := find(name)
		for _, value := range values {
			wrong := s.check(value)
			if wrong == "" {
				t.Errorf("%s=%q is bad, but passes", name, value)
			}
			if strings.Contains(wrong, "secret") {
				t.Errorf("%s: the problem has the value", name)
			}
		}
	}
	for name, values := range map[string][]string{
		ACMEListen:    {"0.0.0.0:80", "[::]:80", "10.0.0.2:8080"},
		ACMEPublicIPs: {"9.9.9.9", "9.9.9.9, 8.8.8.8"},
		ACMEProfile:   {"shortlived"},
	} {
		s, _ := find(name)
		for _, value := range values {
			if wrong := s.check(value); wrong != "" {
				t.Errorf("%s=%q is good, but %s", name, value, wrong)
			}
		}
	}
}

// TestOnlyIPv4 shows that the refusal of IPv6 says what is correct.
func TestOnlyIPv4(t *testing.T) {
	for _, name := range []string{AllowedIPs, ACMEPublicIPs} {
		s, _ := find(name)
		for _, value := range []string{"2620:fe::fe", "::ffff:9.9.9.9", "9.9.9.9, 2620:fe::fe"} {
			if wrong := s.check(value); !strings.Contains(wrong, "must be") || !strings.Contains(wrong, "IPv4 addresses") {
				t.Errorf("%s=%q: %q", name, value, wrong)
			}
		}
	}
}

func TestACMENamesStayWithUs(t *testing.T) {
	env := acmeEnv("ACME_DIRECTRY=x", "ACME_EMAIL=x")
	if got := Strip(env); len(got) > 0 {
		t.Errorf("Postgres gets %v", got)
	}
	if _, _, warnings := Load(env); len(warnings) != 2 {
		t.Errorf("the warnings are %v", warnings)
	}
}
