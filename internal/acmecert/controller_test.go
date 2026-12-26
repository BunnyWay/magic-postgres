package acmecert

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
	"github.com/mholt/acmez/v3/acme"
)

const day = 24 * time.Hour

// The real Postgres must fit.
var _ Server = (*server.Running)(nil)

// postgres loads the file only after a signal, as the real one does.
type postgres struct {
	t    testing.TB
	file string

	mu     sync.Mutex
	served *x509.Certificate
	// refuse stops each load. shown has all certificates that a client saw.
	refuse bool
	shown  []*x509.Certificate
}

func (p *postgres) Reload() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refuse {
		return nil
	}
	p.served = onDisk(p.t, p.file)
	p.shown = append(p.shown, p.served)
	return nil
}

func (p *postgres) Certificate(context.Context) (*x509.Certificate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.served, nil
}

func (p *postgres) set(refuse bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refuse = refuse
}

func onDisk(t testing.TB, file string) *x509.Certificate {
	content, err := os.ReadFile(file)
	if err != nil {
		t.Error(err)
		return nil
	}
	b, _ := pem.Decode(content)
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Error(err)
	}
	return c
}

// app is one database with its certificates, over several starts.
type app struct {
	t             *testing.T
	authority     *authority
	store, active *tlsconfig.Folder
	jitter        func(time.Duration) time.Duration
	// plan is nil without a place on the volume.
	plan *Plan

	manager  *tlsconfig.Manager
	postgres *postgres
	stop     func()

	mu         sync.Mutex
	open       bool
	closeFails int
	closes     int
	events     []Event
}

func (a *app) Open(s tlsconfig.State) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c, _ := a.postgres.Certificate(a.t.Context()); tlsconfig.Fingerprint(c) != s.Fingerprint {
		a.t.Error("the access opened before Postgres used the certificate")
	}
	a.open = true
	return nil
}

func (a *app) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closes++; a.closeFails > 0 {
		a.closeFails--
		return errors.New("no answer")
	}
	a.open = false
	return nil
}

func (a *app) isOpen() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.open
}

func (a *app) count(k Kind) (n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range a.events {
		if e.Kind == k {
			n++
		}
	}
	return n
}

func (a *app) lastErr(k Kind) (err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range a.events {
		if e.Kind == k {
			err = e.Err
		}
	}
	return err
}

func newApp(t *testing.T) *app {
	t.Helper()
	a := &app{t: t, authority: newAuthority(t), jitter: func(most time.Duration) time.Duration { return most / 2 }}
	folder := t.TempDir()
	for name, f := range map[string]**tlsconfig.Folder{"store": &a.store, "active": &a.active} {
		var err error
		if *f, err = tlsconfig.OpenFolder(filepath.Join(folder, name), "", tlsconfig.NoGroup); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { (*f).Close() })
	}
	return a
}

// start does what the supervisor will do.
func (a *app) start() {
	a.t.Helper()
	n := names(a.t, "", "9.9.9.9")
	issuer := newIssuer(a.t, a.authority, n)
	var err error
	if a.manager, err = tlsconfig.New(tlsconfig.Config{Store: a.store, Active: a.active, Names: n, Issuer: issuer, Roots: a.authority.roots()}); err != nil {
		a.t.Fatal(err)
	}
	s, err := a.manager.Prepare()
	if err != nil {
		a.t.Fatal(err)
	}
	a.postgres = &postgres{t: a.t, file: s.File, served: onDisk(a.t, s.File)}
	report := func(e Event) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.events = append(a.events, e)
	}
	c, err := NewController(Parts{Manager: a.manager, Server: a.postgres, Access: a, Report: report, Jitter: a.jitter, Plan: a.plan})
	if err != nil {
		a.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(a.t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	a.stop = func() {
		cancel()
		<-done
	}
}

func (a *app) sleep(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func (a *app) trusted() bool { return a.manager.State().Trust == tlsconfig.TrustPublic }

// firstCertificate starts the app, and waits for its certificate.
func (a *app) firstCertificate() tlsconfig.State {
	a.t.Helper()
	a.start()
	a.sleep(time.Minute)
	if !a.trusted() || !a.isOpen() || len(a.authority.requests()) != 1 {
		a.t.Fatalf("no certificate: %+v, open %v, %d requests", a.manager.State(), a.isOpen(), len(a.authority.requests()))
	}
	return a.manager.State()
}

// neverDowngraded checks each certificate that a client saw after a trusted one.
func (a *app) neverDowngraded() {
	a.t.Helper()
	a.postgres.mu.Lock()
	defer a.postgres.mu.Unlock()
	trusted := false
	for _, c := range a.postgres.shown {
		public := c.CheckSignatureFrom(a.authority.mid) == nil
		if trusted && !public {
			a.t.Error("Postgres used the self-signed certificate after a trusted one")
		}
		trusted = trusted || public
	}
}

// paced checks the limits of the authority.
func (a *app) paced(most int, in time.Duration) {
	a.t.Helper()
	all := a.authority.requests()
	for i := range all {
		n := 0
		for _, at := range all[i:] {
			if at.Sub(all[i]) < in {
				n++
			}
		}
		if n > most {
			a.t.Errorf("%d requests in %v", n, in)
			return
		}
	}
}

func bubble(t *testing.T, test func(*testing.T, *app)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t)
		a.stop = func() {}
		defer func() { a.stop() }()
		test(t, a)
	})
}

func TestRenewals(t *testing.T) {
	for name, jitter := range map[string]func(time.Duration) time.Duration{
		"none": func(time.Duration) time.Duration { return 0 }, "most": func(most time.Duration) time.Duration { return most },
		"wrong": func(most time.Duration) time.Duration { return 100 * most }, "negative": func(time.Duration) time.Duration { return -time.Hour }, "random": nil,
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T, a *app) {
				a.jitter = jitter
				a.firstCertificate()
				for range 60 * 24 {
					before := a.manager.State()
					a.sleep(time.Hour)
					now := a.manager.State()
					if !a.trusted() || !a.isOpen() || time.Now().After(now.Ends) {
						t.Fatalf("there is no access with %+v", now)
					}
					if now.Fingerprint != before.Fingerprint && time.Now().Before(before.RenewAt) {
						t.Fatal("the renewal is too early")
					}
					if late := time.Since(now.RenewAt); late > 9*time.Hour {
						t.Fatalf("the renewal is %v late", late)
					}
				}
				if n := len(a.authority.requests()); n < 17 || n > 19 {
					t.Errorf("%d requests in 60 days", n)
				}
				if a.count(Failed)+a.count(Closed) != 0 || a.count(Renewed) != len(a.authority.requests()) {
					t.Errorf("the events are %v", a.events)
				}
				a.neverDowngraded()
			})
		})
	}
}

// TestAuthorityDown shows the complete outage: retries with a limit, the old
// certificate until its end, then no access, and never a self-signed one.
func TestAuthorityDown(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		first := a.firstCertificate()
		a.authority.set(func() { a.authority.fail = func() error { return errors.New("down") } })
		a.sleep(time.Until(first.Ends) - time.Minute)
		if !a.isOpen() || a.manager.State().Fingerprint != first.Fingerprint {
			t.Fatal("the old certificate is not in use until its end")
		}
		if n := a.count(Failed); n < 5 || n > 25 {
			t.Errorf("%d tries", n)
		}
		a.sleep(time.Minute + 2*time.Second)
		if a.isOpen() {
			t.Fatal("there is access with an expired certificate")
		}
		wants(t, a.lastErr(Closed), tlsconfig.ReasonExpired)
		a.sleep(10 * day)
		if a.isOpen() || a.count(Closed) != 1 {
			t.Errorf("open %v, %d reports of the end", a.isOpen(), a.count(Closed))
		}
		if tlsconfig.Fingerprint(onDisk(t, first.File)) != first.Fingerprint {
			t.Error("a different certificate is in the file")
		}
		a.paced(4, time.Hour)
		a.paced(9, day)
		a.authority.set(func() { a.authority.fail = nil })
		a.sleep(longestRetry * 2)
		if !a.isOpen() || !a.trusted() {
			t.Error("the access does not come back")
		}
		a.neverDowngraded()
	})
}

// TestNoCertificateYet shows that the self-signed certificate stays in use only
// while there never was a trusted one.
func TestNoCertificateYet(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		a.authority.fail = func() error { return errors.New("down") }
		a.start()
		a.sleep(day)
		if !a.isOpen() || a.manager.State().Trust != tlsconfig.TrustPinned || !a.manager.State().Waiting {
			t.Errorf("open %v, %+v", a.isOpen(), a.manager.State())
		}
		a.paced(4, time.Hour)
		a.authority.set(func() { a.authority.fail = nil })
		a.sleep(longestRetry * 2)
		if !a.isOpen() || !a.trusted() {
			t.Error("there is no trusted certificate")
		}
	})
}

// TestWrongAnswers shows that a wrong certificate never replaces a good one,
// also after the end of the good one. The first case is one that only the
// manager finds.
func TestWrongAnswers(t *testing.T) {
	for name, spoil := range map[string]func(*authority){
		"weak key": func(a *authority) { a.weaken() },
		"names": func(a *authority) {
			a.set(func() { a.change = func(c *x509.Certificate) { c.IPAddresses = forIP("8.8.8.8").IPAddresses } })
		},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T, a *app) {
				first := a.firstCertificate()
				spoil(a.authority)
				a.sleep(time.Until(first.Ends) - time.Minute)
				if !a.isOpen() || a.manager.State().Fingerprint != first.Fingerprint {
					t.Fatal("the old certificate is not in use")
				}
				a.sleep(20 * day)
				if a.isOpen() {
					t.Error("there is access without a trusted certificate")
				}
				if c, _ := a.postgres.Certificate(t.Context()); tlsconfig.Fingerprint(c) != first.Fingerprint {
					t.Error("Postgres uses a different certificate")
				}
				a.paced(5, 7*day)
				a.neverDowngraded()
			})
		})
	}
}

// TestDowngradeRecovers shows that the worst case also has an end.
func TestDowngradeRecovers(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		first := a.firstCertificate()
		key, mid := a.authority.key, a.authority.mid
		a.authority.weaken()
		a.sleep(time.Until(first.Ends) + 5*day)
		if a.isOpen() {
			t.Fatal("there is access")
		}
		a.authority.set(func() { a.authority.key, a.authority.mid = key, mid })
		a.sleep(spentRetry * 2)
		if !a.isOpen() || !a.trusted() {
			t.Error("the access does not come back")
		}
		a.neverDowngraded()
	})
}

func TestPostgresRefuses(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		first := a.firstCertificate()
		a.postgres.set(true)
		a.sleep(time.Until(first.RenewAt) + 12*time.Hour)
		if n := len(a.authority.requests()); n != 2 {
			t.Fatalf("%d requests", n)
		}
		wants(t, a.lastErr(Failed), ReasonServed)
		if !a.isOpen() || a.manager.State().Fingerprint != first.Fingerprint || tlsconfig.Fingerprint(onDisk(t, first.File)) != first.Fingerprint {
			t.Error("the old certificate is not back")
		}
		a.sleep(spentRetry - 12*time.Hour)
		if n := len(a.authority.requests()); n != 2 {
			t.Errorf("%d requests, so the limit for equal certificates is in danger", n)
		}
		a.postgres.set(false)
		a.sleep(day)
		if a.manager.State().Fingerprint == first.Fingerprint || !a.isOpen() || !a.trusted() {
			t.Error("there is no new certificate")
		}
	})
}

// TestNoWayBack has a refusal by Postgres after the end of the old certificate.
// Then there is no access, and the new certificate gets more tries without a
// new request.
func TestNoWayBack(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		first := a.firstCertificate()
		a.authority.set(func() { a.authority.fail = func() error { return errors.New("down") } })
		a.sleep(time.Until(first.Ends) + time.Hour)
		a.postgres.set(true)
		a.authority.set(func() { a.authority.fail = nil })
		a.sleep(longestRetry * 2)
		asked := len(a.authority.requests())
		if a.isOpen() || a.manager.State().Fingerprint == first.Fingerprint {
			t.Fatalf("open %v with %+v", a.isOpen(), a.manager.State())
		}
		a.postgres.set(false)
		a.sleep(5 * time.Minute)
		if !a.isOpen() || !a.trusted() || len(a.authority.requests()) != asked {
			t.Errorf("open %v, %d new requests", a.isOpen(), len(a.authority.requests())-asked)
		}
	})
}

func TestLater(t *testing.T) {
	for name, c := range map[string]struct{ after, from, to time.Duration }{
		"longer":  {20 * time.Hour, 20 * time.Hour, 26 * time.Hour},
		"shorter": {time.Second, firstRetry, 20 * time.Minute},
		"endless": {1000 * day, longestLater, longestLater * 5 / 4},
		"wrong":   {-time.Hour, firstRetry, 20 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T, a *app) {
				a.authority.fail = func() error { return errors.Join(errors.New("limit"), &Later{After: c.after}) }
				a.start()
				a.sleep(4 * day)
				all := a.authority.requests()
				if len(all) < 2 {
					t.Fatal("there is no second request")
				}
				if wait := all[1].Sub(all[0]); wait < c.from || wait > c.to {
					t.Errorf("the pause is %v", wait)
				}
			})
		})
	}
}

// noRoute is the error of the bridge if the authority cannot connect.
func noRoute() error {
	return (&wire{}).explain(acme.Problem{Type: acme.ProblemTypeConnection, Status: 400})
}

// TestNoRoute shows that only the first pause can be short, and only if the
// authority could not connect.
func TestNoRoute(t *testing.T) {
	refused := func(kind string) func() error {
		return func() error { return (&wire{}).explain(acme.Problem{Type: kind, Status: 400}) }
	}
	for name, c := range map[string]struct {
		first func() error
		short bool
	}{
		"no route":     {noRoute, true},
		"other server": {refused(acme.ProblemTypeIncorrectResponse), false},
		"no address":   {refused(acme.ProblemTypeDNS), false},
		"limit":        {refused(acme.ProblemTypeRateLimited), false},
		"down":         {func() error { return errors.New("down") }, false},
		"no route, and a longer pause": {func() error {
			return (&wire{wait: time.Hour}).explain(acme.Problem{Type: acme.ProblemTypeConnection})
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T, a *app) {
				a.authority.fail = c.first
				a.start()
				a.sleep(time.Minute)
				a.authority.set(func() { a.authority.fail = noRoute })
				a.sleep(day)
				all := a.authority.requests()
				for i := range all[1:] {
					wait := all[i+1].Sub(all[i])
					if i == 0 && c.short {
						if wait < time.Minute || wait > 2*time.Minute {
							t.Errorf("the first pause is %v", wait)
						}
					} else if wait < firstRetry {
						t.Errorf("pause %d is %v", i+1, wait)
					}
				}
				if len(all) < 4 {
					t.Errorf("%d requests in one day", len(all))
				}
				a.paced(5, time.Hour)
			})
		})
	}
}

// TestShortPauseAgain shows that a success ends the long pauses.
func TestShortPauseAgain(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		down := func() { a.authority.fail = func() error { return errors.New("down") } }
		down()
		a.start()
		a.sleep(2 * day)
		a.authority.set(func() { a.authority.fail = nil })
		a.sleep(longestRetry * 2)
		if !a.trusted() {
			t.Fatal("there is no certificate")
		}
		before := len(a.authority.requests())
		a.authority.set(down)
		a.sleep(time.Until(a.manager.State().Ends) - time.Minute)
		all := a.authority.requests()[before:]
		if len(all) < 2 {
			t.Fatal("there is no second try")
		}
		if wait := all[1].Sub(all[0]); wait > 2*firstRetry {
			t.Errorf("the first pause is %v", wait)
		}
	})
}

func TestCloseTriesAgain(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		first := a.firstCertificate()
		a.authority.set(func() { a.authority.fail = func() error { return errors.New("down") } })
		a.mu.Lock()
		a.closeFails = 3
		a.mu.Unlock()
		a.sleep(time.Until(first.Ends) + 2*time.Minute)
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.open || a.closes != 4 {
			t.Errorf("open %v after %d tries", a.open, a.closes)
		}
	})
}

func TestRestart(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		first := a.firstCertificate()
		a.stop()
		a.start()
		a.sleep(time.Until(first.RenewAt) - time.Minute)
		if len(a.authority.requests()) != 1 || a.manager.State().Fingerprint != first.Fingerprint || !a.isOpen() {
			t.Error("the restart does not use the certificate on the volume")
		}
		a.sleep(9 * time.Hour)
		if len(a.authority.requests()) != 2 {
			t.Error("there is no renewal after a restart")
		}
	})
}

// TestVolumeFull shows that a volume problem causes no new request.
func TestVolumeFull(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		a.start()
		a.store.Close()
		a.sleep(time.Minute)
		if !a.trusted() || !a.isOpen() || a.count(NotStored) != 1 {
			t.Fatalf("got %+v, %v", a.manager.State(), a.events)
		}
		a.sleep(2 * day)
		if len(a.authority.requests()) != 1 || a.count(NotStored) != 1 || !a.isOpen() {
			t.Errorf("%d requests, %d reports", len(a.authority.requests()), a.count(NotStored))
		}
	})
}

// TestVolumeFullInOutage shows that the looks for the volume are not failures of
// the authority.
func TestVolumeFullInOutage(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		a.start()
		a.store.Close()
		a.sleep(time.Minute)
		a.authority.set(func() { a.authority.fail = func() error { return errors.New("down") } })
		a.sleep(time.Until(a.manager.State().Ends) - time.Minute)
		if failed, asked := a.count(Failed), len(a.authority.requests())-1; failed != asked || asked < 5 {
			t.Errorf("%d reports for %d requests", failed, asked)
		}
	})
}

func TestStopDuringRequest(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		release := make(chan struct{})
		a.authority.instead = func(context.Context, Order, *Challenge) ([]byte, error) { <-release; return nil, nil }
		a.start()
		a.sleep(time.Minute)
		if len(a.authority.requests()) != 1 {
			t.Error("there is no request")
		}
		start := time.Now()
		a.stop()
		if time.Since(start) != 0 {
			t.Error("the stop waits for the library")
		}
		close(release)
	})
}

func TestNewController(t *testing.T) {
	a := newApp(t)
	n := names(t, "", "9.9.9.9")
	config := tlsconfig.Config{Store: a.store, Active: a.active, Names: n}
	manager := func(c tlsconfig.Config, start bool) *tlsconfig.Manager {
		m, err := tlsconfig.New(c)
		if err != nil {
			t.Fatal(err)
		}
		if start {
			if _, err := m.Prepare(); err != nil {
				t.Fatal(err)
			}
		}
		return m
	}
	provided := config
	key := newKey(t)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	chain, err := a.authority.sign(signed(t, forIP("9.9.9.9"), key))
	if err != nil {
		t.Fatal(err)
	}
	if provided.Provided, err = tlsconfig.Parse(chain, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), time.Now()); err != nil {
		t.Fatal(err)
	}
	good := config
	good.Issuer = newIssuer(t, a.authority, n)
	for name, p := range map[string]Parts{
		"no manager":           {Server: &postgres{}, Access: a},
		"no server":            {Manager: manager(good, true), Access: a},
		"no access":            {Manager: manager(good, true), Server: &postgres{}},
		"no start":             {Manager: manager(good, false), Server: &postgres{}, Access: a},
		"no issuer":            {Manager: manager(config, true), Server: &postgres{}, Access: a},
		"pair of the customer": {Manager: manager(provided, true), Server: &postgres{}, Access: a},
	} {
		if _, err := NewController(p); err == nil {
			t.Errorf("%s: no problem", name)
		} else {
			wants(t, err, tlsconfig.ReasonSetup)
		}
	}
	if _, err := NewController(Parts{Manager: manager(good, true), Server: &postgres{}, Access: a}); err != nil {
		t.Error(err)
	}
}
