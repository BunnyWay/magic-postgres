package acmecert

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

var (
	token  = strings.Repeat("t", 43)
	answer = token + "." + strings.Repeat("k", 43)
	port   = netip.MustParseAddrPort("0.0.0.0:8080")
)

func names(t testing.TB, domain string, addresses ...string) tlsconfig.Names {
	t.Helper()
	var all []netip.Addr
	for _, a := range addresses {
		all = append(all, netip.MustParseAddr(a))
	}
	n, err := tlsconfig.NewNames(domain, all)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func endpoint(t testing.TB, n tlsconfig.Names) Endpoint {
	t.Helper()
	e, err := NewEndpoint(n, true, port)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func wants(t testing.TB, err error, r tlsconfig.Reason) {
	t.Helper()
	var p *tlsconfig.Problem
	if !errors.As(err, &p) || p.Reason != r {
		t.Errorf("got %v, not %q", err, r)
	}
}

// doors counts the listeners, which are only in memory.
type doors struct {
	mu           sync.Mutex
	opened, open int
	at           netip.AddrPort
	last         *door
	fail         error
}

type door struct {
	from  *doors
	calls chan net.Conn
	once  sync.Once
	shut  chan struct{}
}

func (d *doors) listen(_ context.Context, at netip.AddrPort) (net.Listener, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail != nil {
		return nil, d.fail
	}
	d.opened, d.open, d.at = d.opened+1, d.open+1, at
	d.last = &door{from: d, calls: make(chan net.Conn), shut: make(chan struct{})}
	return d.last, nil
}

func (d *doors) count() (opened, open int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.opened, d.open
}

func (d *door) Accept() (net.Conn, error) {
	select {
	case c := <-d.calls:
		return c, nil
	case <-d.shut:
		return nil, net.ErrClosed
	}
}

func (d *door) Close() error {
	d.once.Do(func() {
		close(d.shut)
		d.from.mu.Lock()
		d.from.open--
		d.from.mu.Unlock()
	})
	return nil
}

func (d *door) Addr() net.Addr { return &net.TCPAddr{} }

// fetch does what an authority does: it asks the app for the answer.
func (d *doors) fetch(ctx context.Context, host, token string) (string, error) {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		d.mu.Lock()
		to := d.last
		d.mu.Unlock()
		if to == nil {
			return nil, errors.New("the port is closed")
		}
		ours, theirs := net.Pipe()
		select {
		case to.calls <- theirs:
			return ours, nil
		case <-to.shut:
			return nil, errors.New("the port is closed")
		}
	}
	client := &http.Client{Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true}}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/.well-known/acme-challenge/"+token, nil)
	if err != nil {
		return "", err
	}
	got, err := client.Do(r)
	if err != nil {
		return "", err
	}
	defer got.Body.Close()
	body, err := io.ReadAll(got.Body)
	if got.StatusCode != http.StatusOK {
		return "", errors.New(got.Status)
	}
	return string(body), err
}

func TestEndpoint(t *testing.T) {
	for name, c := range map[string]struct {
		names  tlsconfig.Names
		port80 bool
		listen netip.AddrPort
		want   tlsconfig.Reason
	}{
		"address":         {names(t, "", "9.9.9.9"), true, port, ""},
		"domain":          {names(t, "db.bunny.net"), true, port, ""},
		"no names":        {tlsconfig.Names{}, true, port, tlsconfig.ReasonNoPublicName},
		"private address": {names(t, "", "10.0.0.1"), true, port, tlsconfig.ReasonNoPublicName},
		"private domain":  {names(t, "db.internal"), true, port, tlsconfig.ReasonNoPublicName},
		"closed port 80":  {names(t, "", "9.9.9.9"), false, port, tlsconfig.ReasonPort},
		"no listener":     {names(t, "", "9.9.9.9"), true, netip.AddrPort{}, ReasonEndpoint},
		"random port":     {names(t, "", "9.9.9.9"), true, netip.MustParseAddrPort("0.0.0.0:0"), ReasonEndpoint},
	} {
		t.Run(name, func(t *testing.T) {
			e, err := NewEndpoint(c.names, c.port80, c.listen)
			if c.want != "" {
				wants(t, err, c.want)
				if e.listen.IsValid() {
					t.Error("a refused endpoint has an address")
				}
			} else if err != nil || e.listen != c.listen {
				t.Errorf("got %v, %v", e.listen, err)
			}
		})
	}
}

// TestDomainOnly shows that an address next to a domain is not an identity,
// because the authority checks only the domain.
func TestDomainOnly(t *testing.T) {
	c := newChallenge(endpoint(t, names(t, "db.bunny.net", "9.9.9.9")), (&doors{}).listen)
	defer c.close()
	wants(t, c.Present(t.Context(), "9.9.9.9", token, answer), ReasonChallenge)
}

func TestPresentRefuses(t *testing.T) {
	for name, c := range map[string]struct{ name, token, answer string }{
		"other address":  {"8.8.8.8", token, answer},
		"other domain":   {"bunny.net", token, answer},
		"no name":        {"", token, answer},
		"path":           {"9.9.9.9", "../" + token, "../" + answer},
		"short token":    {"9.9.9.9", "abc", "abc." + strings.Repeat("k", 43)},
		"line":           {"9.9.9.9", token + "\n", token + "\n." + strings.Repeat("k", 43)},
		"other token":    {"9.9.9.9", token, "x" + answer},
		"other content":  {"9.9.9.9", token, token + ".<script>alert(1)</script>"},
		"longer content": {"9.9.9.9", token, answer + "k"},
	} {
		t.Run(name, func(t *testing.T) {
			var d doors
			ch := newChallenge(endpoint(t, names(t, "", "9.9.9.9")), d.listen)
			defer ch.close()
			wants(t, ch.Present(t.Context(), c.name, c.token, c.answer), ReasonChallenge)
			if opened, _ := d.count(); opened != 0 {
				t.Error("the port was open")
			}
		})
	}
}

func TestZeroEndpoint(t *testing.T) {
	var d doors
	c := newChallenge(Endpoint{}, d.listen)
	defer c.close()
	if c.Present(t.Context(), "", token, answer) == nil || c.Present(t.Context(), "9.9.9.9", token, answer) == nil {
		t.Error("an endpoint without a value accepts a check")
	}
	if opened, _ := d.count(); opened != 0 {
		t.Error("the port was open")
	}
}

func TestAnswers(t *testing.T) {
	c := newChallenge(endpoint(t, names(t, "", "9.9.9.9", "2620:fe::fe")), (&doors{}).listen)
	defer c.close()
	six := strings.Repeat("6", 43)
	for name, token := range map[string]string{"9.9.9.9": token, "2620:fe::fe": six} {
		if err := c.Present(t.Context(), name, token, token+"."+strings.Repeat("k", 43)); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/.well-known/acme-challenge/"
	for name, q := range map[string]struct {
		method, host, path string
		want               int
	}{
		"good":             {"GET", "9.9.9.9", path + token, 200},
		"good with port":   {"GET", "9.9.9.9:80", path + token, 200},
		"good six":         {"GET", "[2620:fe::fe]", path + six, 200},
		"good six, port":   {"GET", "[2620:fe:0::fe]:80", path + six, 200},
		"token of another": {"GET", "9.9.9.9", path + six, 404},
		"other host":       {"GET", "8.8.8.8", path + token, 404},
		"no host":          {"GET", "", path + token, 404},
		"other token":      {"GET", "9.9.9.9", path + strings.Repeat("x", 43), 404},
		"folder":           {"GET", "9.9.9.9", path, 404},
		"root":             {"GET", "9.9.9.9", "/", 404},
		"longer path":      {"GET", "9.9.9.9", path + token + "/x", 404},
		"encoded path":     {"GET", "9.9.9.9", "/.well-known/acme-challenge%2F" + token, 404},
		"other method":     {"POST", "9.9.9.9", path + token, 404},
	} {
		t.Run(name, func(t *testing.T) {
			r, w := httptest.NewRequest(q.method, q.path, nil), httptest.NewRecorder()
			r.Host = q.host
			c.ServeHTTP(w, r)
			if w.Code != q.want {
				t.Fatalf("got %d, not %d", w.Code, q.want)
			}
			if good := strings.Contains(w.Body.String(), "."+strings.Repeat("k", 43)); good != (q.want == 200) {
				t.Errorf("the body is %q", w.Body)
			}
		})
	}
	c.CleanUp(token)
	r, w := httptest.NewRequest("GET", path+token, nil), httptest.NewRecorder()
	r.Host = "9.9.9.9"
	if c.ServeHTTP(w, r); w.Code != 404 {
		t.Error("the answer stays after the end of the check")
	}
}

// TestPortOpensOnlyForCheck shows that the port is open only from the first
// answer until the end of the order.
func TestPortOpensOnlyForCheck(t *testing.T) {
	var d doors
	c := newChallenge(endpoint(t, names(t, "db.bunny.net")), d.listen)
	if opened, _ := d.count(); opened != 0 {
		t.Fatal("the port is open without a check")
	}
	for range 2 {
		if err := c.Present(t.Context(), "DB.bunny.net", token, answer); err != nil {
			t.Fatal(err)
		}
	}
	if opened, open := d.count(); opened != 1 || open != 1 || d.at != port {
		t.Fatalf("opened %d, open %d, at %v", opened, open, d.at)
	}
	if got, err := d.fetch(t.Context(), "db.bunny.net", token); err != nil || got != answer {
		t.Errorf("got %q, %v", got, err)
	}
	c.close()
	c.close()
	if _, open := d.count(); open != 0 {
		t.Error("the port stays open")
	}
	if c.Present(t.Context(), "db.bunny.net", token, answer) == nil {
		t.Error("a check opens the port after the end of the order")
	}
	if opened, _ := d.count(); opened != 1 {
		t.Error("the port opened again")
	}
}

func TestPortInUse(t *testing.T) {
	d := doors{fail: errors.New("in use")}
	c := newChallenge(endpoint(t, names(t, "db.bunny.net")), d.listen)
	defer c.close()
	wants(t, c.Present(t.Context(), "db.bunny.net", token, answer), ReasonBusyPort)
}

// TestRealPort uses a real port, but only on the loopback.
func TestRealPort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	at := l.Addr().(*net.TCPAddr).AddrPort()
	l.Close()
	e, err := NewEndpoint(names(t, "db.bunny.net"), true, at)
	if err != nil {
		t.Fatal(err)
	}
	c := newChallenge(e, listenTCP)
	defer c.close()
	get := func() (int, error) {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+at.String()+challengePath+token, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = "db.bunny.net"
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		got, err := client.Do(r)
		if err != nil {
			return 0, err
		}
		got.Body.Close()
		return got.StatusCode, nil
	}
	if _, err := get(); err == nil {
		t.Fatal("the port is open before the check")
	}
	if err := c.Present(t.Context(), "db.bunny.net", token, answer); err != nil {
		t.Fatal(err)
	}
	if code, err := get(); code != http.StatusOK {
		t.Errorf("got %d, %v", code, err)
	}
	c.close()
	if _, err := get(); err == nil {
		t.Error("the port is open after the order")
	}
}
