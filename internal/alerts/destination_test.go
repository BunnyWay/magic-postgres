package alerts

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for text, want := range map[string][2]string{
		"https://hooks.example.com/services/T0/B0?x=1": {"hooks.example.com", ""},
		"HTTPS://Hooks.Example.com":                    {"Hooks.Example.com", ""},
		"https://hooks.example.com.:8443/":             {"hooks.example.com.", "8443"},
		"https://xn--bcher-kva.example/hook":           {"xn--bcher-kva.example", ""},
		"https://8.8.8.8/hook":                         {"8.8.8.8", ""},
		"https://[2606:4700::1111]:444/hook":           {"2606:4700::1111", "444"},
	} {
		u, err := parse(text)
		if err != nil {
			t.Errorf("%s: %v", text, err)
		} else if got := [2]string{u.Hostname(), u.Port()}; got != want {
			t.Errorf("%s: got %q, want %q", text, got, want)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	long := strings.Repeat("a", 64) + ".example.com"
	for text, want := range map[string]Reason{
		"":                               ReasonFormat,
		"hooks.example.com":              ReasonHTTPS,
		"//hooks.example.com/token":      ReasonHTTPS,
		"http://hooks.example.com/token": ReasonHTTPS,
		"ftp://hooks.example.com/token":  ReasonHTTPS,
		"file:///etc/passwd":             ReasonHTTPS,
		"https:hooks.example.com/token":  ReasonFormat,
		"https:///token":                 ReasonFormat,
		"https://:443/token":             ReasonFormat,

		"https://user@hooks.example.com/token":      ReasonUser,
		"https://user:token@hooks.example.com":      ReasonUser,
		"https://hooks.example.com@127.0.0.1/token": ReasonUser,

		"https://hooks.example.com:0/token":     ReasonFormat,
		"https://hooks.example.com:65536/token": ReasonFormat,
		"https://hooks.example.com:/token":      ReasonFormat,
		"https://hooks.example.com:http/token":  ReasonFormat,
		"https://hooks.example.com/a\r\ntoken":  ReasonFormat,
		" https://hooks.example.com/token":      ReasonFormat,
		"https://hooks_1.example.com/token":     ReasonFormat,
		"https://hooks..example.com/token":      ReasonFormat,
		"https://-hooks.example.com/token":      ReasonFormat,
		"https://bücher.example/token":          ReasonFormat,
		"https://%31%32%37.0.0.1/token":         ReasonFormat,
		"https://" + long + "/token":            ReasonFormat,

		// Names that only exist inside a machine or a network.
		"https://localhost/token":                ReasonPrivate,
		"https://LOCALHOST./token":               ReasonPrivate,
		"https://a.localhost/token":              ReasonPrivate,
		"https://db/token":                       ReasonPrivate,
		"https://printer.local/token":            ReasonPrivate,
		"https://metadata.google.internal/token": ReasonPrivate,
		"https://nas.home.arpa/token":            ReasonPrivate,

		// Some programs read these as an address.
		"https://2130706433/token":      ReasonFormat,
		"https://127.1/token":           ReasonFormat,
		"https://0177.0.0.1/token":      ReasonFormat,
		"https://0x7f.0.0.0x1/token":    ReasonFormat,
		"https://8.8.8.8./token":        ReasonFormat,
		"https://169.254.169.254/token": ReasonPrivate,
		"https://10.0.0.1:8443/token":   ReasonPrivate,
		"https://[::1]/token":           ReasonPrivate,
		"https://[::ffff:10.0.0.1]/":    ReasonPrivate,
		"https://[fe80::1%25eth0]/x":    ReasonFormat,
	} {
		_, err := parse(text)
		if !errors.Is(err, want) {
			t.Errorf("%q: got %v, want %v", text, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "token") {
			t.Errorf("%q: the error has a part of the address: %v", text, err)
		}
	}
}

func TestPublic(t *testing.T) {
	for _, a := range []string{
		"8.8.8.8", "1.1.1.1", "9.255.255.255", "11.0.0.0", "100.63.255.255", "100.128.0.0", "126.255.255.255",
		"128.0.0.0", "169.253.255.255", "169.255.0.0", "172.15.255.255", "172.32.0.0", "192.167.255.255",
		"192.169.0.0", "198.17.255.255", "198.20.0.0", "223.255.255.255",
		"2001:200::1", "2606:4700::1111", "2a00:1450::1", "::ffff:8.8.8.8",
	} {
		if !public(netip.MustParseAddr(a)) {
			t.Errorf("%s is public", a)
		}
	}
	for _, a := range []string{
		"0.0.0.0", "0.1.2.3", "10.0.0.0", "10.255.255.255", "100.64.0.0", "100.100.100.200", "100.127.255.255",
		"127.0.0.1", "127.255.255.255", "169.254.0.0", "169.254.169.254", "169.254.170.2", "172.16.0.0",
		"172.31.255.255", "192.0.0.192", "192.0.2.1", "192.88.99.1", "192.168.0.0", "192.168.255.255",
		"198.18.0.0", "198.19.255.255", "198.51.100.1", "203.0.113.1", "224.0.0.1", "239.255.255.255",
		"240.0.0.1", "255.255.255.255", "168.63.129.16",
		"::", "::1", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "::127.0.0.1", "fe80::1", "fe80::1%eth0",
		"fec0::1", "fc00::1", "fd00:ec2::254", "ff02::1", "64:ff9b::7f00:1", "64:ff9b:1::1", "100::1",
		"2001::1", "2001:db8::1", "2002:7f00:1::1", "3fff::1", "5f00::1", "4000::1", "2606:4700::1111%eth0",
	} {
		if public(netip.MustParseAddr(a)) {
			t.Errorf("%s is not public", a)
		}
	}
	if public(netip.Addr{}) {
		t.Error("the zero value is not public")
	}
}

// FuzzParse proves that an accepted address never names a private one, and that
// nothing makes the parser stop.
func FuzzParse(f *testing.F) {
	for _, s := range []string{"https://example.com", "https://[::1]:1/", "https://127.0.0.1", "https://a@b.c", "https://%6c.d"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		u, err := parse(text)
		if err != nil {
			return
		}
		if a, err := netip.ParseAddr(u.Hostname()); err == nil && !public(a) {
			t.Errorf("%q leads to %s", text, a)
		}
		if u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			t.Errorf("%q gives %q", text, u)
		}
	})
}
