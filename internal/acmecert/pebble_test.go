package acmecert

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
	"github.com/letsencrypt/pebble/v2/ca"
	"github.com/letsencrypt/pebble/v2/db"
	"github.com/letsencrypt/pebble/v2/va"
	"github.com/letsencrypt/pebble/v2/wfe"
	"github.com/miekg/dns"
)

const (
	testDomain = "db.example.com"
	anyPort    = "127.0.0.1:0"
	secret     = "SECRET"
)

// pebble is the test authority of Let's Encrypt, in this process. It listens
// only on the loopback address, and finds testDomain there too.
type pebble struct {
	*httptest.Server
	directory string
	// door is the port that the authority checks. It is open from the start.
	door net.Listener
	// issuers are the roots of its certificates, and not of its own server.
	issuers *x509.CertPool

	mu    sync.Mutex
	calls []string
	// accounts has the address of the account in each answer.
	accounts []string
	// front can answer instead of Pebble, and edit changes an answer of it.
	front func(http.ResponseWriter, *http.Request) bool
	edit  func(path string, answer map[string]any)
}

// TestMain sets up Pebble. It has no other way than the environment.
func TestMain(m *testing.M) {
	// If not, it refuses a random part of the good requests, and the tests count
	// the requests.
	os.Setenv("PEBBLE_WFE_NONCEREJECT", "0")
	os.Setenv("PEBBLE_VA_NOSLEEP", "1")
	os.Exit(m.Run())
}

// newPebble starts an authority that checks names on the port of "door". "busy"
// is the Retry-After of an order in progress, in seconds.
func newPebble(t testing.TB, door string, busy int) *pebble {
	t.Helper()
	var l net.Listener
	if door == anyPort {
		l = ownPort(t)
	} else {
		var err error
		l, err = net.Listen("tcp", door)
		check(t, err)
	}
	t.Cleanup(func() { l.Close() })
	quiet := log.New(io.Discard, "", 0)
	store := db.NewMemoryStore()
	authority := ca.New(quiet, store, "", "ecdsa", 0, 1, map[string]ca.Profile{
		"classic": {Description: "90 days", ValidityPeriod: 90 * 24 * 3600}, "shortlived": {Description: "6 days", ValidityPeriod: uint64(life / time.Second)}})
	front := wfe.New(quiet, store, va.New(quiet, l.Addr().(*net.TCPAddr).Port, 1, true, resolver(t), store), authority, nil, true, false, 0, busy)
	p := &pebble{door: l, issuers: x509.NewCertPool()}
	p.issuers.AddCert(authority.GetRootCert(0).Cert)
	p.Server = httptest.NewTLSServer(p.wrap(front.Handler()))
	p.Config.ErrorLog = quiet
	// The library keeps each directory for 12 hours, and a later server can get
	// the same port. So each one has its own address.
	p.directory = p.URL + "/" + rand.Text() + wfe.DirectoryPath
	t.Cleanup(p.Close)
	return p
}

// ownPort opens a port that a test can close and open again. The usual free ports
// are not safe for this: a different test, or Docker, can get the port in between.
// By default, they start at 32768 on Linux, and at 49152 on macOS. This port is below. The next
// port stays open until the end of the test, and keeps other runs of ownPort away.
func ownPort(t testing.TB) net.Listener {
	t.Helper()
	for range 100 {
		port := 20000 + 2*mathrand.IntN(5000)
		guard, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port+1))
		if err != nil {
			continue
		}
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			guard.Close()
			continue
		}
		t.Cleanup(func() { guard.Close() })
		return l
	}
	t.Fatal("there is no free port between 20000 and 30000")
	return nil
}

func (p *pebble) wrap(real http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, wfe.DirectoryPath) {
			r.URL.Path = wfe.DirectoryPath
		}
		p.mu.Lock()
		p.calls = append(p.calls, r.URL.Path)
		front, edit := p.front, p.edit
		p.mu.Unlock()
		if front != nil && front(w, r) {
			return
		}
		got := httptest.NewRecorder()
		real.ServeHTTP(got, r)
		body := got.Body.Bytes()
		var answer map[string]any
		if edit != nil && json.Unmarshal(body, &answer) == nil {
			edit(r.URL.Path, answer)
			body, _ = json.Marshal(answer)
		}
		if r.URL.Path == "/sign-me-up" && got.Code < 300 {
			p.mu.Lock()
			p.accounts = append(p.accounts, got.Header().Get("Location"))
			p.mu.Unlock()
		}
		for k, v := range got.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(got.Code)
		_, _ = w.Write(body)
	})
}

// count tells how many requests had this in their path.
func (p *pebble) count(part string) (n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.calls {
		if strings.Contains(c, part) {
			n++
		}
	}
	return n
}

// roots are for the server of the authority.
func (p *pebble) roots() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(p.Certificate())
	return pool
}

// resolver is a DNS server that knows only testDomain, on the loopback address.
func resolver(t testing.TB) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	s := &dns.Server{Listener: l, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(q)
		if q.Question[0].Name == testDomain+"." && q.Question[0].Qtype == dns.TypeA {
			m.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET}, A: net.IPv4(127, 0, 0, 1)}}
		}
		_ = w.WriteMsg(m)
	})}
	go func() { _ = s.ActivateAndServe() }()
	t.Cleanup(func() { l.Close() })
	return l.Addr().String()
}

// bridge connects to the authority. It cannot connect to a different computer.
func (p *pebble) bridge(t testing.TB, a *Account) *ACME {
	t.Helper()
	bridge, err := NewACME(ACMEConfig{Directory: p.directory, Account: a, Roots: p.roots()})
	check(t, err)
	bridge.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		if to, err := netip.ParseAddrPort(address); err != nil || !to.Addr().IsLoopback() {
			t.Errorf("a connection to %s", address)
			return nil, net.ErrClosed
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	return bridge
}

// issuer opens the port itself. Nobody else takes it in the meantime: see ownPort.
func (p *pebble) issuer(t testing.TB, n tlsconfig.Names, a Authority) *Issuer {
	t.Helper()
	p.door.Close()
	e, err := NewEndpoint(n, true, p.endpoint())
	check(t, err)
	i, err := NewIssuer(Config{Authority: a, Endpoint: e, Profile: "shortlived", Roots: p.issuers})
	check(t, err)
	return i
}

func (p *pebble) endpoint() netip.AddrPort { return p.door.Addr().(*net.TCPAddr).AddrPort() }

// issue gets one certificate, and checks its names and its life.
func issue(t testing.TB, i *Issuer, n tlsconfig.Names) {
	t.Helper()
	r := &x509.CertificateRequest{}
	if n.Domain() != "" {
		r.DNSNames = []string{n.Domain()}
	}
	for _, ip := range n.Addresses() {
		r.IPAddresses = append(r.IPAddresses, ip.AsSlice())
	}
	chain, err := i.Issue(permitted().in(t.Context()), tlsconfig.Request{Names: n, CSR: csr(t, r)})
	if err != nil {
		t.Fatalf("%v: %v", n, err)
	}
	all, err := parse(chain)
	check(t, err)
	if !only(n, all[0].DNSNames, all[0].IPAddresses) {
		t.Errorf("the names are %v, %v", all[0].DNSNames, all[0].IPAddresses)
	}
	if got := all[0].NotAfter.Sub(all[0].NotBefore).Round(time.Minute); got != life {
		t.Errorf("the life is %v, so the profile is wrong", got)
	}
}

func TestPebbleDomain(t *testing.T) {
	n, p := names(t, testDomain), newPebble(t, anyPort, 0)
	a, folder := newAccount(t)
	issue(t, p.issuer(t, n, p.bridge(t, a)), n)
	// The next one is after a restart, with the same account.
	issue(t, p.issuer(t, n, p.bridge(t, a)), n)
	if len(p.accounts) != 2 || p.accounts[0] != p.accounts[1] {
		t.Errorf("the accounts are %v", p.accounts)
	}
	if p.count("/order-plz") != 2 {
		t.Errorf("the calls are %v", p.calls)
	}
	onlyFile(t, folder)
	if _, err := net.DialTimeout("tcp", p.endpoint().String(), time.Second); err == nil {
		t.Error("the port stays open")
	}
}

// TestPebbleController has all parts, except a real Postgres.
func TestPebbleController(t *testing.T) {
	t.Parallel()
	n, p := names(t, testDomain), newPebble(t, anyPort, 0)
	account, _ := newAccount(t)
	a := newApp(t)
	// A real authority gives certificates that began one hour ago. Pebble does
	// not, so this clock is ahead.
	now := func() time.Time { return time.Now().Add(time.Minute) }
	m, err := tlsconfig.New(tlsconfig.Config{Now: now, Store: a.store, Active: a.active, Names: n, Issuer: p.issuer(t, n, p.bridge(t, account)), Roots: p.issuers})
	check(t, err)
	s, err := m.Prepare()
	check(t, err)
	a.manager, a.postgres = m, &postgres{t: t, file: s.File, served: onDisk(t, s.File)}
	events := make(chan Event, 100)
	c, err := NewController(Parts{Manager: m, Server: a.postgres, Report: func(e Event) { events <- e }, Jitter: func(time.Duration) time.Duration { return 0 }})
	check(t, err)
	ctx, stop := context.WithTimeout(t.Context(), time.Minute)
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	defer func() { stop(); <-done }()
	for {
		select {
		case e := <-events:
			if e.Kind == Failed {
				t.Fatalf("got %v: %v", e.Err, errors.Unwrap(e.Err))
			}
			if e.Kind != Renewed {
				continue
			}
			if e.State.Trust != tlsconfig.TrustPublic || e.State.Waiting {
				t.Errorf("got %+v", e.State)
			}
			return
		case <-ctx.Done():
			t.Fatal("there is no certificate")
		}
	}
}

// addresses are public. The test puts them on the loopback interface of a
// container without a network.
var addresses = []string{"9.9.9.9", "8.8.8.8"}

func onThisComputer(t testing.TB, address string) bool {
	t.Helper()
	all, err := net.InterfaceAddrs()
	check(t, err)
	return slices.ContainsFunc(all, func(a net.Addr) bool {
		p, err := netip.ParsePrefix(a.String())
		return err == nil && p.Addr() == netip.MustParseAddr(address)
	})
}

// TestPebbleAddresses gets certificates for real public addresses. It works
// only where these addresses are local, so it never uses the internet.
func TestPebbleAddresses(t *testing.T) {
	for _, a := range addresses {
		if !onThisComputer(t, a) {
			t.Skipf("%s is not an address of this computer. TestPebbleContainer runs this test.", a)
		}
	}
	p := newPebble(t, "0.0.0.0:80", 0)
	account, _ := newAccount(t)
	for _, some := range [][]string{addresses[:1], addresses} {
		n := names(t, "", some...)
		issue(t, p.issuer(t, n, p.bridge(t, account)), n)
	}
}

func TestPebbleContainer(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	folder := t.TempDir()
	build := exec.Command("go", "test", "-c", "-o", filepath.Join(folder, "acmecert.test"), ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	commands := "set -e; ip link set lo up; ip addr add 9.9.9.9/32 dev lo; ip addr add 8.8.8.8/32 dev lo; exec /test/acmecert.test -test.v -test.run '^TestPebbleAddresses$'"
	out, err := exec.Command("docker", "run", "--rm", "--label", "magic-postgres-test", "--network", "none", "--cap-add", "NET_ADMIN",
		"-v", folder+":/test:ro", "alpine:3", "sh", "-c", commands).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestPebbleAddresses") {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)
}

// direct is one order without the guard, so that a test sees what the bridge
// itself does.
func direct(t testing.TB, ctx context.Context, p *pebble, edit func(*Order)) ([]byte, error) {
	t.Helper()
	n := names(t, testDomain)
	a, _ := newAccount(t)
	e, err := NewEndpoint(n, true, p.endpoint())
	check(t, err)
	o := Order{Names: n, CSR: csr(t, &x509.CertificateRequest{DNSNames: []string{testDomain}}), Profile: "shortlived"}
	if edit != nil {
		edit(&o)
	}
	c := newChallenge(e, func(context.Context, netip.AddrPort) (net.Listener, error) { return p.door, nil })
	defer c.close()
	return p.bridge(t, a).Obtain(ctx, o, c)
}

func refuse(w http.ResponseWriter, status int, kind, retry string) {
	w.Header().Set("Content-Type", "application/problem+json")
	if retry != "" {
		w.Header().Set("Retry-After", retry)
	}
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"type":"urn:ietf:params:acme:error:%s","detail":%q,"status":%d}`, kind, secret, status)
}

// at answers the requests to one path.
func at(path string, answer func(http.ResponseWriter)) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != path {
			return false
		}
		answer(w)
		return true
	}
}

// TestRetryAfter shows that the time of the authority gets to the controller,
// and that the bridge does not ask again before it.
func TestRetryAfter(t *testing.T) {
	for name, c := range map[string]struct {
		path     string
		status   int
		retry    string
		from, to time.Duration
	}{
		"limit":          {"/order-plz", 429, "7200", 2 * time.Hour, 2 * time.Hour},
		"limit by date":  {"/order-plz", 429, time.Now().Add(3 * time.Hour).UTC().Format(http.TimeFormat), 170 * time.Minute, 3 * time.Hour},
		"account limit":  {"/sign-me-up", 429, "600", 10 * time.Minute, 10 * time.Minute},
		"out of service": {"/dir", 503, "900", 15 * time.Minute, 15 * time.Minute},
		"overloaded":     {"/order-plz", 503, "60", time.Minute, time.Minute},
		"endless":        {"/order-plz", 429, "18446744073709551615", longestLater, 1 << 62},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPebble(t, anyPort, 0)
			p.front = at(c.path, func(w http.ResponseWriter) { refuse(w, c.status, "rateLimited", c.retry) })
			_, err := direct(t, t.Context(), p, nil)
			wants(t, err, tlsconfig.ReasonAuthority)
			later := later(t, err)
			if later < c.from || later > c.to {
				t.Errorf("the pause is %v", later)
			}
			if n := p.count(c.path); n != 1 {
				t.Errorf("%d requests", n)
			}
			quiet(t, err)
		})
	}
}

func later(t testing.TB, err error) time.Duration {
	t.Helper()
	for e := err; e != nil; {
		if l, ok := e.(*Later); ok {
			return l.After
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			break
		}
		e = u.Unwrap()
	}
	return 0
}

// quiet checks all texts in an error, and not only the first one.
func quiet(t testing.TB, err error) {
	t.Helper()
	for e := err; e != nil; {
		for _, text := range []string{e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e)} {
			if strings.Contains(text, secret) || strings.Contains(text, "127.0.0.1") {
				t.Errorf("a text of the authority is in %q", text)
			}
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			return
		}
		e = u.Unwrap()
	}
}

func TestNoUsefulRetryAfter(t *testing.T) {
	t.Parallel()
	for _, retry := range []string{"", "-5", "soon", "Mon, 02 Jan 2006 15:04:05 GMT"} {
		p := newPebble(t, anyPort, 0)
		p.front = at("/order-plz", func(w http.ResponseWriter) { refuse(w, 429, "rateLimited", retry) })
		_, err := direct(t, t.Context(), p, nil)
		wants(t, err, tlsconfig.ReasonAuthority)
		if d := later(t, err); d != 0 {
			t.Errorf("%q: the pause is %v", retry, d)
		}
	}
}

// TestReasonStays shows that the guard keeps the reason of the bridge.
func TestReasonStays(t *testing.T) {
	t.Parallel()
	n, p := names(t, testDomain), newPebble(t, anyPort, 0)
	p.front = at("/order-plz", func(w http.ResponseWriter) { refuse(w, 429, "rateLimited", "7200") })
	a, _ := newAccount(t)
	_, err := p.issuer(t, n, p.bridge(t, a)).Issue(permitted().in(t.Context()), tlsconfig.Request{Names: n, CSR: csr(t, &x509.CertificateRequest{DNSNames: []string{testDomain}})})
	wants(t, err, tlsconfig.ReasonAuthority)
	if d := later(t, err); d != 2*time.Hour || !strings.Contains(err.Error(), "too many requests") {
		t.Errorf("got %v, and a pause of %v", err, d)
	}
	quiet(t, err)
}

// TestSlowOrder has an order that needs longer than the request can be.
func TestSlowOrder(t *testing.T) {
	t.Parallel()
	p := newPebble(t, anyPort, 3600)
	start := time.Now()
	_, err := direct(t, t.Context(), p, nil)
	wants(t, err, tlsconfig.ReasonAuthority)
	if d := later(t, err); d < 59*time.Minute || d > time.Hour {
		t.Errorf("the pause is %v: %v", d, err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("it took %v", took)
	}
}

func TestCancel(t *testing.T) {
	for _, path := range []string{"/dir", "/nonce-plz", "/sign-me-up", "/order-plz"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			p := newPebble(t, anyPort, 0)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			p.front = func(_ http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != path {
					return false
				}
				_, _ = io.Copy(io.Discard, r.Body)
				stop()
				<-r.Context().Done()
				return true
			}
			start := time.Now()
			_, err := direct(t, ctx, p, nil)
			if err != context.Canceled || time.Since(start) > 10*time.Second {
				t.Errorf("got %v after %v", err, time.Since(start))
			}
		})
	}
}

// TestRefusals has authorities that do something else than the image permits.
func TestRefusals(t *testing.T) {
	type rule struct {
		front func(http.ResponseWriter, *http.Request) bool
		edit  func(string, map[string]any)
		order func(*Order)
		want  tlsconfig.Reason
		// text is a part of the problem.
		text   string
		orders int
	}
	directory := func(edit func(map[string]any)) func(string, map[string]any) {
		return func(path string, answer map[string]any) {
			if path == "/dir" {
				edit(answer)
			}
		}
	}
	authorization := func(edit func(map[string]any)) func(string, map[string]any) {
		return func(path string, answer map[string]any) {
			if strings.HasPrefix(path, "/authZ/") {
				edit(answer)
			}
		}
	}
	for name, c := range map[string]rule{
		"unknown profile": {order: func(o *Order) { o.Profile = "other" }, want: tlsconfig.ReasonAuthority, text: "profile"},
		"no profiles": {edit: directory(func(d map[string]any) { delete(d["meta"].(map[string]any), "profiles") }),
			want: tlsconfig.ReasonAuthority, text: "profile"},
		"other host":  {edit: directory(func(d map[string]any) { d["newAccount"] = "https://127.0.0.2:1/" + secret }), want: tlsconfig.ReasonAuthority, text: "address"},
		"plain HTTP":  {edit: directory(func(d map[string]any) { d["newNonce"] = "http://127.0.0.1:1/" + secret }), want: tlsconfig.ReasonAuthority, text: "address"},
		"redirect":    {front: at("/dir", func(w http.ResponseWriter) { w.Header().Set("Location", "/other"); w.WriteHeader(302) }), want: tlsconfig.ReasonAuthority},
		"endless":     {front: at("/dir", func(w http.ResponseWriter) { _, _ = w.Write(make([]byte, 2*largest)) }), want: tlsconfig.ReasonAuthority},
		"no JSON":     {front: at("/dir", func(w http.ResponseWriter) { w.WriteHeader(400); _, _ = w.Write([]byte(secret)) }), want: tlsconfig.ReasonAuthority},
		"new terms":   {front: at("/sign-me-up", func(w http.ResponseWriter) { refuse(w, 403, "userActionRequired", "") }), want: tlsconfig.ReasonAuthority, text: "terms"},
		"CAA":         {front: at("/order-plz", func(w http.ResponseWriter) { refuse(w, 403, "caa", "") }), want: tlsconfig.ReasonAuthority, text: "CAA", orders: 1},
		"other error": {front: at("/order-plz", func(w http.ResponseWriter) { refuse(w, 400, secret+" x", "") }), want: tlsconfig.ReasonAuthority, orders: 1},
		"account not in use": {edit: func(path string, answer map[string]any) {
			if path == "/sign-me-up" {
				answer["status"] = "deactivated"
			}
		}, want: tlsconfig.ReasonAuthority, text: "account"},
		"other check": {edit: authorization(func(a map[string]any) {
			a["challenges"] = slices.DeleteFunc(a["challenges"].([]any), func(c any) bool { return c.(map[string]any)["type"] == "http-01" })
		}), want: tlsconfig.ReasonAuthority, orders: 1},
		"other name": {edit: authorization(func(a map[string]any) { a["identifier"].(map[string]any)["value"] = "example.com" }),
			want: ReasonChallenge, orders: 1},
		"other type": {edit: authorization(func(a map[string]any) { a["identifier"].(map[string]any)["type"] = "ip" }),
			want: ReasonChallenge, orders: 1},
		"wildcard":  {edit: authorization(func(a map[string]any) { a["wildcard"] = true }), want: ReasonChallenge, orders: 1},
		"other CSR": {order: func(o *Order) { o.CSR = csr(t, forIP("9.9.9.9")) }, want: ReasonRequest},
		"more in the CSR": {order: func(o *Order) {
			o.CSR = csr(t, &x509.CertificateRequest{DNSNames: []string{testDomain, "example.com"}})
		}, want: ReasonRequest},
		"no CSR": {order: func(o *Order) { o.CSR = nil }, want: ReasonRequest},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPebble(t, anyPort, 0)
			p.front, p.edit = c.front, c.edit
			chain, err := direct(t, t.Context(), p, c.order)
			if chain != nil || err == nil {
				t.Fatalf("got %d bytes, %v", len(chain), err)
			}
			wants(t, err, c.want)
			if !strings.Contains(err.Error(), c.text) {
				t.Errorf("%q does not contain %q", err, c.text)
			}
			quiet(t, err)
			if n := p.count("/order-plz"); n != c.orders {
				t.Errorf("%d orders", n)
			}
			if n := p.count("/chalZ/"); n != 0 {
				t.Errorf("%d checks", n)
			}
		})
	}
}

// TestWrongAnswerOnPort has a port that a different server uses.
func TestWrongAnswerOnPort(t *testing.T) {
	t.Parallel()
	p := newPebble(t, anyPort, 0)
	go func(l net.Listener) { _ = http.Serve(l, http.NotFoundHandler()) }(p.door)
	var err error
	p.door, err = net.Listen("tcp", anyPort)
	check(t, err)
	defer p.door.Close()
	_, err = direct(t, t.Context(), p, nil)
	wants(t, err, tlsconfig.ReasonAuthority)
	if err != nil && !strings.Contains(err.Error(), "port 80") {
		t.Errorf("got %v", err)
	}
	if unreachable(err) {
		t.Error("the authority could connect")
	}
	quiet(t, err)
	if n := p.count("/order-plz"); n != 1 {
		t.Errorf("%d orders for one try", n)
	}
}

// TestNoWayToPort has an authority that cannot connect. The pace needs exactly
// this reason.
func TestNoWayToPort(t *testing.T) {
	t.Parallel()
	p := newPebble(t, anyPort, 0)
	// The port stays taken, so that no other test can answer on it.
	go func(l net.Listener) {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}(p.door)
	var err error
	p.door, err = net.Listen("tcp", anyPort)
	check(t, err)
	defer p.door.Close()
	_, err = direct(t, t.Context(), p, nil)
	if !unreachable(err) {
		t.Errorf("got %v", err)
	}
	// Each order is one failed check for the limit of the authority.
	if n := p.count("/order-plz"); n != 1 {
		t.Errorf("%d orders for one try", n)
	}
}

// TestUnknownAuthority shows that the image does not talk to a server that no
// root in its list signed.
func TestUnknownAuthority(t *testing.T) {
	t.Parallel()
	p := newPebble(t, anyPort, 0)
	a, _ := newAccount(t)
	for name, pool := range map[string]*x509.CertPool{"system": nil, "other": newAuthority(t).roots()} {
		bridge := p.bridge(t, a)
		bridge.config.Roots = pool
		n := names(t, testDomain)
		_, err := bridge.Obtain(t.Context(), Order{Names: n, CSR: csr(t, &x509.CertificateRequest{DNSNames: []string{testDomain}})}, nil)
		if err == nil {
			t.Fatalf("%s: no problem", name)
		}
		wants(t, err, tlsconfig.ReasonAuthority)
		if !strings.Contains(err.Error(), "connection") {
			t.Errorf("%s: %v", name, err)
		}
		quiet(t, err)
	}
	if len(p.calls) != 0 {
		t.Errorf("the calls are %v", p.calls)
	}
}

// TestBadNonce has an authority that refuses a fifth of the nonces. This is normal,
// and must not end the order.
func TestBadNonce(t *testing.T) {
	t.Setenv("PEBBLE_WFE_NONCEREJECT", "20")
	n, p := names(t, testDomain), newPebble(t, anyPort, 0)
	a, _ := newAccount(t)
	issue(t, p.issuer(t, n, p.bridge(t, a)), n)
}

// TestKeyFirst shows that the authority gets no account that a restart loses.
func TestKeyFirst(t *testing.T) {
	p := newPebble(t, anyPort, 0)
	a, _ := newAccount(t)
	a.Close()
	_, err := p.bridge(t, a).Obtain(t.Context(), Order{Names: names(t, testDomain), CSR: csr(t, &x509.CertificateRequest{DNSNames: []string{testDomain}})}, nil)
	wants(t, err, ReasonAccount)
	if len(p.calls) != 0 {
		t.Errorf("the calls are %v", p.calls)
	}
}

func TestNewACME(t *testing.T) {
	a, _ := newAccount(t)
	good := ACMEConfig{Directory: someDirectory, Account: a}
	if _, err := NewACME(good); err != nil {
		t.Error(err)
	}
	for name, c := range map[string]struct {
		edit func(*ACMEConfig)
		want tlsconfig.Reason
	}{
		"nothing":     {func(c *ACMEConfig) { *c = ACMEConfig{} }, tlsconfig.ReasonSetup},
		"no account":  {func(c *ACMEConfig) { c.Account = nil }, tlsconfig.ReasonSetup},
		"no address":  {func(c *ACMEConfig) { c.Directory = "" }, ReasonDirectory},
		"plain HTTP":  {func(c *ACMEConfig) { c.Directory = "http://127.0.0.1/" + secret }, ReasonDirectory},
		"password":    {func(c *ACMEConfig) { c.Directory = "https://a:" + secret + "@127.0.0.1/" }, ReasonDirectory},
		"query":       {func(c *ACMEConfig) { c.Directory = "https://127.0.0.1/?key=" + secret }, ReasonDirectory},
		"not an URL":  {func(c *ACMEConfig) { c.Directory = "https://127.0.0.1/%zz" + secret }, ReasonDirectory},
		"no computer": {func(c *ACMEConfig) { c.Directory = "https:///" + secret }, ReasonDirectory},
	} {
		config := good
		c.edit(&config)
		_, err := NewACME(config)
		if err == nil {
			t.Errorf("%s: no problem", name)
			continue
		}
		wants(t, err, c.want)
		quiet(t, err)
	}
}
