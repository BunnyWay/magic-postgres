package settings

import (
	"strings"
	"testing"
)

const authority = "https://authority.example.com/directory"

// TestPublic has the values that the platform can give.
func TestPublic(t *testing.T) {
	const host = HostIP + "=5.5.5.5"
	endpoints := func(v string) string { return PublicEndpoints + "=" + v }
	for name, c := range map[string]struct {
		env []string
		// names are empty if nobody can ask an authority.
		names  string
		port80 bool
	}{
		"issuance off":            {[]string{host, endpoints("9.9.9.9:5432,9.9.9.9:80"), TLSAutoCert + "=off"}, "9.9.9.9", true},
		"both ports":              {[]string{host, endpoints("9.9.9.9:5432,9.9.9.9:80")}, "9.9.9.9", true},
		"other order, spaces":     {[]string{host, endpoints(" 9.9.9.9:80 , 9.9.9.9:5432,")}, "9.9.9.9", true},
		"other port of Postgres":  {[]string{host, endpoints("9.9.9.9:6432,9.9.9.9:80")}, "", false},
		"no port 80":              {[]string{host, endpoints("9.9.9.9:5432")}, "9.9.9.9", false},
		"port 80 of the computer": {[]string{host, endpoints("9.9.9.9:5432,5.5.5.5:80")}, "9.9.9.9", false},
		"port 80 of a different address": {[]string{host, endpoints("9.9.9.9:5432,8.8.8.8:5432,8.8.8.8:80")},
			"8.8.8.8", true},
		"with IPv6":               {[]string{host, endpoints("[2620:fe::fe]:5432,2620:fe::fe:80,9.9.9.9:5432,9.9.9.9:80")}, "9.9.9.9", true},
		"domain":                  {[]string{host, endpoints("9.9.9.9:5432,9.9.9.9:80"), TLSDomain + "=DB.example.com"}, "db.example.com", true},
		"domain, no port 80":      {[]string{host, endpoints("9.9.9.9:5432"), TLSDomain + "=db.example.com"}, "db.example.com", false},
		"name of the computer":    {[]string{HostIP + "=node-1", endpoints("node-1:31000,9.9.9.9:5432,9.9.9.9:80")}, "9.9.9.9", true},
		"address of the computer": {[]string{host, endpoints("5.5.5.5:5432,5.5.5.5:80")}, "", false},
		"domain on the computer":  {[]string{host, endpoints("5.5.5.5:5432,5.5.5.5:80"), TLSDomain + "=db.example.com"}, "", false},
		"computer unknown":        {[]string{endpoints("9.9.9.9:5432,9.9.9.9:80")}, "", false},
		"web app":                 {[]string{host, endpoints("9.9.9.9:80,9.9.9.9:443")}, "", false},
		"web app, domain":         {[]string{host, endpoints("9.9.9.9:80,9.9.9.9:443"), TLSDomain + "=db.example.com"}, "", false},
		"only port 80":            {[]string{host, endpoints("9.9.9.9:80")}, "", false},
		"only port 80, domain":    {[]string{host, endpoints("9.9.9.9:80"), TLSDomain + "=db.example.com"}, "", false},
		"web app elsewhere":       {[]string{host, endpoints("8.8.8.8:80,9.9.9.9:5432")}, "9.9.9.9", false},
		"two ports, no port 80":   {[]string{host, endpoints("9.9.9.9:5432,9.9.9.9:443")}, "9.9.9.9", false},
		"443, no port 80":         {[]string{host, endpoints("9.9.9.9:443")}, "", false},
		"only IPv6":               {[]string{host, endpoints("[2620:fe::fe]:5432,[2620:fe::fe]:80")}, "", false},
		"private":                 {[]string{host, endpoints("10.0.0.1:5432,10.0.0.1:80")}, "", false},
		"damaged":                 {[]string{host, endpoints("9.9.9.9,:80,9.9.9.9:x,x")}, "", false},
		"empty":                   {[]string{host, endpoints("")}, "", false},
		"no variable":             {[]string{host}, "", false},
		"domain, no variable":     {[]string{TLSDomain + "=db.example.com"}, "", false},
		"two values":              {[]string{host, endpoints("9.9.9.9:5432,9.9.9.9:80"), endpoints("8.8.8.8:5432")}, "", false},
	} {
		v, problems, warnings := Load(c.env)
		if len(problems)+len(warnings) > 0 {
			t.Errorf("%s: %v %v", name, problems, warnings)
		}
		p, ok := v.Public(c.env)
		got := p.Names.Domain()
		for _, a := range p.Names.Addresses() {
			got += a.String()
		}
		if ok != (c.names != "") || p.Wrong != nil || got != c.names || p.Port80 != c.port80 {
			t.Errorf("%s: %q, port 80 %v, %v", name, got, p.Port80, ok)
		}
		// The default list opens exactly these apps. A different list opens each one.
		if v.Outside() != ok {
			t.Errorf("%s: with the default, the access from outside is %v", name, v.Outside())
		}
		for list, open := range map[string]bool{"": ok, "0.0.0.0/0": ok, "203.0.113.7": true, "0.0.0.0/1, 128.0.0.0/1": true} {
			if v, _, _ := Load(append(Env(), append(c.env, AllowedIPs+"="+list)...)); v.Outside() != open {
				t.Errorf("%s: with the list %q, the access from outside is %v", name, list, v.Outside())
			}
		}
	}
}

func TestACMESettings(t *testing.T) {
	v, _, _ := Load(nil)
	if got := v.Get(TLSAutoCert); got != "on" {
		t.Errorf("automatic certificates default to %q", got)
	}
	if got := v.Get(ACMEDirectory); got != "https://acme-v02.api.letsencrypt.org/directory" {
		t.Errorf("the default is %q", got)
	}
	const pair = "=-----BEGIN -----END "
	if _, problems, _ := Load([]string{ACMEDirectory + "=" + authority, TLSCertificate + pair, TLSKey + pair}); len(problems) != 1 || !strings.Contains(problems[0], "Select one") {
		t.Errorf("two sources of the certificate: %v", problems)
	}
	if _, problems, _ := Load([]string{ACMEDirectory + "=" + v.Get(ACMEDirectory), TLSCertificate + pair, TLSKey + pair}); len(problems) > 0 {
		t.Errorf("the default is not a second source: %v", problems)
	}
	for _, line := range []string{
		ACMEDirectory + "=http://a.example.com/", ACMEDirectory + "=a.example.com", ACMEDirectory + "=https://user:secret@a.example.com/",
		ACMEDirectory + "=https://a.example.com/?key=secret", ACMEDirectory + "=https:///x",
		TLSAutoCert + "=no", TLSDomain + "=9.9.9.9", TLSDomain + "=db",
	} {
		if _, problems, _ := Load([]string{line}); len(problems) != 1 || strings.Contains(problems[0], "secret") {
			t.Errorf("%s: %v", line, problems)
		}
	}
}

// TestPrivateDomain shows that a domain that no authority accepts does not stop
// the start.
func TestPrivateDomain(t *testing.T) {
	for _, name := range []string{"db.local", "db.internal", "db.example.1"} {
		env := []string{HostIP + "=5.5.5.5", PublicEndpoints + "=9.9.9.9:5432,9.9.9.9:80", TLSDomain + "=" + name}
		v, problems, warnings := Load(env)
		if len(problems)+len(warnings) > 0 {
			t.Errorf("%s: %v %v", name, problems, warnings)
		}
		if p, ok := v.Public(env); !ok || p.Wrong == nil {
			t.Errorf("%s: an authority must check it", name)
		}
		if _, ok := v.Public(env[2:]); ok {
			t.Errorf("%s: there is a public address without the platform", name)
		}
	}
}

// TestOnlyIPv4 shows that the refusal of IPv6 says what is correct.
func TestOnlyIPv4(t *testing.T) {
	s, _ := find(AllowedIPs)
	for _, value := range []string{"2620:fe::fe", "::ffff:9.9.9.9", "9.9.9.9, 2620:fe::fe"} {
		if wrong := s.check(value); !strings.Contains(wrong, "must be") || !strings.Contains(wrong, "IPv4 addresses") {
			t.Errorf("%q: %q", value, wrong)
		}
	}
}

// TestACMENamesStayWithUs has a typing error, and a setting of an older image.
func TestACMENamesStayWithUs(t *testing.T) {
	env := []string{ACMEDirectory + "=" + authority, "ACME_DIRECTRY=x", "ACME_PROFILE=x"}
	if got := Strip(env); len(got) > 0 {
		t.Errorf("Postgres gets %v", got)
	}
	if _, problems, warnings := Load(env); len(warnings) != 2 || len(problems) > 0 {
		t.Errorf("the warnings are %v, the problems %v", warnings, problems)
	}
}
