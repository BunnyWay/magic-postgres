package tlsconfig

import (
	"context"
	"crypto/x509"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// app is one container with a volume. A restart loses the run folder, and keeps
// the volume.
type app struct {
	t       testing.TB
	volume  string
	run     string
	clock   atomic.Int64
	config  Config
	manager *Manager
}

func newApp(t testing.TB) *app {
	a := &app{t: t, volume: t.TempDir()}
	a.set(now)
	a.config.Now = a.now
	return a
}

func (a *app) set(at time.Time)       { a.clock.Store(at.UnixNano()) }
func (a *app) now() time.Time         { return time.Unix(0, a.clock.Load()).UTC() }
func (a *app) wait(d time.Duration)   { a.set(a.now().Add(d)) }
func (a *app) stored(n string) string { return filepath.Join(a.volume, "tls", n) }

// start is a start of the container.
func (a *app) start() (State, error) {
	a.t.Helper()
	a.run = a.t.TempDir()
	c := a.config
	c.Store = open(a.t, filepath.Join(a.volume, "tls"))
	c.Active = open(a.t, filepath.Join(a.run, "tls"))
	var err error
	if a.manager, err = New(c); err != nil {
		a.t.Fatal(err)
	}
	return a.manager.Prepare()
}

func (a *app) mustStart() State {
	a.t.Helper()
	s, err := a.start()
	if err != nil {
		a.t.Fatal(err)
	}
	return s
}

// served is what Postgres would load now.
func (a *app) served() string {
	a.t.Helper()
	content, err := os.ReadFile(a.manager.State().File)
	if err != nil {
		a.t.Fatal(err)
	}
	m, err := decode(content)
	if m == nil {
		a.t.Fatal(err)
	}
	return m.Fingerprint()
}

func (a *app) refresh(want bool, problem Reason) State {
	a.t.Helper()
	s, changed, err := a.manager.Refresh(a.t.Context())
	if err != nil || changed != want || reason(s.Warning) != problem {
		a.t.Fatalf("changed is %v, the problem is %v, and the warning is %v", changed, err, s.Warning)
	}
	if a.served() != s.Fingerprint {
		a.t.Fatal("the file is not the one of the state")
	}
	return s
}

func withAuthority(t testing.TB) (*app, *authority) {
	a, ca := newApp(t), newAuthority(t)
	ca.clock = a.now
	n, err := NewNames("", addresses("9.9.9.9"))
	if err != nil {
		t.Fatal(err)
	}
	a.config.Names, a.config.Issuer, a.config.Roots = n, ca, ca.roots()
	return a, ca
}

func TestSelfSignedLife(t *testing.T) {
	a := newApp(t)
	first := a.mustStart()
	if first.Trust != TrustPinned || !first.New || first.Waiting || first.Warning != nil || a.served() != first.Fingerprint {
		t.Fatalf("the first start gives %+v", first)
	}
	// The copies of the clients must stay correct for as long as possible.
	a.wait(3000 * day)
	if s := a.mustStart(); s.Fingerprint != first.Fingerprint || s.New {
		t.Error("a restart changes the certificate")
	}
	a.refresh(false, "")

	a.wait(selfSignedLife - 3000*day - selfSignedRest + time.Second)
	if s := a.refresh(true, ""); s.Fingerprint == first.Fingerprint || s.Ends.Sub(a.now()) != selfSignedLife {
		t.Errorf("before the end, there is no new certificate: %+v", s)
	}
	a.manager.Confirm()
	if s := a.mustStart(); s.Fingerprint != a.served() || s.Fingerprint == first.Fingerprint {
		t.Error("the new certificate is not permanent")
	}
}

func TestSelfSignedFollowsTheNames(t *testing.T) {
	a := newApp(t)
	first := a.mustStart()
	a.config.Names = mustNames(t, "db.example.com", "9.9.9.9")
	second := a.mustStart()
	if second.Fingerprint == first.Fingerprint {
		t.Fatal("the certificate does not have the new names")
	}
	// A platform that does not tell the address one time must not break clients.
	a.config.Names = mustNames(t, "db.example.com")
	if s := a.mustStart(); s.Fingerprint != second.Fingerprint {
		t.Error("a missing name replaces the certificate")
	}
}

// TestUnsafeKeyIsReplaced shows that a key which others could read is not used
// again.
func TestUnsafeKeyIsReplaced(t *testing.T) {
	for name, change := range map[string]func(string) error{
		"all can read": func(p string) error { return os.Chmod(p, 0o644) },
		"damaged":      func(p string) error { return os.Truncate(p, 100) },
	} {
		a := newApp(t)
		first := a.mustStart()
		if err := change(a.stored(selfSignedFile)); err != nil {
			t.Fatal(err)
		}
		if s := a.mustStart(); s.Fingerprint == first.Fingerprint || !s.New || reason(s.Warning) != ReasonFile {
			t.Errorf("%s: the old key is still in use: %+v", name, s)
		}
	}
}

func TestProvidedPair(t *testing.T) {
	a, ca := newApp(t), newAuthority(t)
	own := a.mustStart()
	key := newKey(t)
	var err error
	if a.config.Provided, err = Parse(ca.sign(key.Public(), leaf("db.example.com")), keyPEM(t, key), now); err != nil {
		t.Fatal(err)
	}
	a.config.Roots = ca.roots()
	s := a.mustStart()
	if s.Trust != TrustPublic || s.Fingerprint != a.config.Provided.Fingerprint() || a.served() != s.Fingerprint {
		t.Fatalf("the pair of the customer is not in use: %+v", s)
	}
	if got := names(t, filepath.Join(a.volume, "tls")); len(got) != 1 || got[0] != selfSignedFile {
		t.Errorf("the key of the customer is on the volume: %v", got)
	}
	a.refresh(false, "")

	// The customer asked for this certificate, so no other replaces it. The
	// running database keeps it, but a new start does not open.
	a.wait(91 * day)
	if after, changed, err := a.manager.Refresh(t.Context()); reason(err) != ReasonExpired || changed || after.Fingerprint != s.Fingerprint {
		t.Errorf("the expired pair: %v, %v", changed, err)
	}
	if s, err := a.start(); reason(err) != ReasonExpired || s.Fingerprint != "" {
		t.Errorf("a start with the expired pair: %+v, %v", s, err)
	}

	// Without the settings, the clients with the old copy work again.
	a.config.Provided = nil
	if s := a.mustStart(); s.Fingerprint != own.Fingerprint {
		t.Error("the self-signed certificate is a new one")
	}
}

func TestAuthorityLife(t *testing.T) {
	a, ca := withAuthority(t)
	own := a.mustStart()
	if !own.Waiting || own.Trust != TrustPinned || ca.requests() != 0 {
		t.Fatalf("a start must not wait for the authority: %+v", own)
	}
	first := a.refresh(true, "")
	if first.Waiting || first.Trust != TrustPublic {
		t.Fatalf("the certificate of the authority is not in use: %+v", first)
	}
	a.manager.Confirm()
	a.refresh(false, "")

	// A restart does not ask again, because authorities have limits.
	if s := a.mustStart(); s.Fingerprint != first.Fingerprint || s.Waiting || ca.requests() != 1 {
		t.Fatalf("after a restart: %+v, and %d requests", s, ca.requests())
	}
	if want := now.Add(79 * time.Hour); !first.RenewAt.Equal(want) {
		t.Errorf("the renewal is at %v, want %v", first.RenewAt, want)
	}
	a.set(first.RenewAt.Add(-time.Second))
	a.refresh(false, "")
	a.set(first.RenewAt)
	second := a.refresh(true, "")
	if second.Fingerprint == first.Fingerprint || !second.Ends.After(first.Ends) || ca.requests() != 2 {
		t.Errorf("the renewal gives %+v", second)
	}
	// A client that has the root notices nothing.
	m := a.manager.state.material
	if m.Trust(ca.roots(), a.now()) != TrustPublic || !m.only(a.config.Names) {
		t.Error("the new certificate is wrong")
	}
}

func TestRenewalTime(t *testing.T) {
	for _, c := range []struct{ life, rest time.Duration }{
		{160 * time.Hour, 80 * time.Hour}, {10 * day, 5 * day}, {45 * day, 15 * day}, {90 * day, 30 * day},
	} {
		if got := renewAt(&x509.Certificate{NotBefore: now, NotAfter: now.Add(c.life)}); !got.Equal(now.Add(c.life - c.rest)) {
			t.Errorf("%v: at %v", c.life, got)
		}
	}
}

// TestRequest shows that the authority gets the names from the settings, and
// not the private key.
func TestRequest(t *testing.T) {
	a, ca := withAuthority(t)
	a.config.Names = mustNames(t, "db.example.com", "9.9.9.9")
	a.mustStart()
	a.refresh(true, "")
	csr, err := x509.ParseCertificateRequest(ca.last.CSR)
	if err != nil {
		t.Fatal(err)
	}
	if len(csr.DNSNames) != 1 || csr.DNSNames[0] != "db.example.com" || len(csr.IPAddresses) != 0 || ca.last.Names.Domain() != "db.example.com" {
		t.Errorf("the request is for %v and %v", csr.DNSNames, csr.IPAddresses)
	}
	m := a.manager.state.material
	if !same(csr.PublicKey, m.key.Public()) {
		t.Error("the certificate has a different key")
	}
	if own, err := a.manager.config.Store.load(selfSignedFile); err != nil || own.sameKey(m) {
		t.Errorf("both certificates have one key: %v", err)
	}
}

// TestFailedRenewal shows that the old certificate stays, also after its end and
// after a restart, until the authority gives the next one.
func TestFailedRenewal(t *testing.T) {
	a, ca := withAuthority(t)
	a.mustStart()
	good := a.refresh(true, "")
	a.manager.Confirm()
	ca.fail = errors.New("too many requests for 9.9.9.9")
	a.set(good.RenewAt)
	s := a.refresh(false, ReasonAuthority)
	if s.Fingerprint != good.Fingerprint || !errors.Is(s.Warning, ca.fail) || s.Waiting {
		t.Fatalf("after a failure: %+v", s)
	}
	if s := a.mustStart(); s.Fingerprint != good.Fingerprint {
		t.Error("a restart loses a certificate that is still valid")
	}
	a.set(good.Ends.Add(30 * day))
	for when, s := range map[string]State{"while it runs": a.refresh(false, ReasonAuthority), "at a start": a.mustStart()} {
		if _, err := s.Open(Everyone()); err != nil || s.Fingerprint != good.Fingerprint || s.Trust != TrustPublic || s.Waiting {
			t.Errorf("after the end, %s: %+v, %v", when, s, err)
		}
	}
	ca.fail = nil
	if s := a.refresh(true, ""); s.Trust != TrustPublic || s.Waiting {
		t.Errorf("the authority works again: %+v", s)
	}
}

// TestAnswerIsNotTrusted shows that a wrong answer never becomes active.
func TestAnswerIsNotTrusted(t *testing.T) {
	other := newAuthority(t)
	key := newKey(t)
	for name, c := range map[string]struct {
		issuer func(ca *authority) Issuer
		want   Reason
	}{
		"more names":  {changed(func(c *x509.Certificate) { c.DNSNames = []string{"bank.example.com"} }), ReasonOtherNames},
		"other name":  {changed(func(c *x509.Certificate) { c.IPAddresses = leaf("9.9.9.10").IPAddresses }), ReasonOtherNames},
		"more kinds":  {changed(func(c *x509.Certificate) { c.URIs = []*url.URL{{Scheme: "https", Host: "example.com"}} }), ReasonOtherNames},
		"expired":     {changed(func(c *x509.Certificate) { c.NotAfter = now.Add(-time.Second) }), ReasonExpired},
		"ends soon":   {changed(func(c *x509.Certificate) { c.NotBefore = now.Add(-100 * day) }), ReasonAuthority},
		"not yet":     {changed(func(c *x509.Certificate) { c.NotBefore = now.Add(time.Hour) }), ReasonNotYetValid},
		"for clients": {changed(func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} }), ReasonNotServer},
		"unknown":     {func(*authority) Issuer { return other }, ReasonUntrusted},
		"other key": {func(ca *authority) Issuer {
			return answer(func() ([]byte, error) { return ca.sign(key.Public(), leaf("9.9.9.9")), nil })
		}, ReasonMismatch},
		"with a key": {func(ca *authority) Issuer {
			return answer(func() ([]byte, error) {
				return append(ca.sign(key.Public(), leaf("9.9.9.9")), keyPEM(t, key)...), nil
			})
		}, ReasonKeyInside},
		"text":      {func(*authority) Issuer { return answer(func() ([]byte, error) { return []byte("<html>"), nil }) }, ReasonNotPEM},
		"nothing":   {func(*authority) Issuer { return answer(func() ([]byte, error) { return nil, nil }) }, ReasonAuthority},
		"too large": {func(*authority) Issuer { return answer(func() ([]byte, error) { return make([]byte, largest+1), nil }) }, ReasonAuthority},
	} {
		a, ca := withAuthority(t)
		a.config.Issuer = c.issuer(ca)
		own := a.mustStart()
		s, changed, err := a.manager.Refresh(t.Context())
		if err != nil || changed || reason(s.Warning) != c.want || s.Fingerprint != own.Fingerprint || a.served() != own.Fingerprint {
			t.Errorf("%s: changed is %v, the warning is %v, want %q, and %v", name, changed, s.Warning, c.want, err)
		}
		if _, err := os.Stat(a.stored(issuedFile)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the wrong answer is on the volume: %v", name, err)
		}
	}
}

func changed(change func(*x509.Certificate)) func(*authority) Issuer {
	return func(ca *authority) Issuer { ca.change = change; return ca }
}

type answer func() ([]byte, error)

func (a answer) Issue(context.Context, Request) ([]byte, error) { return a() }

func TestStopDuringARequest(t *testing.T) {
	a, ca := withAuthority(t)
	own := a.mustStart()
	ca.wait = true
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	s, changed, err := a.manager.Refresh(ctx)
	if !errors.Is(err, context.Canceled) || reason(err) == ReasonAuthority || changed || s.Fingerprint != own.Fingerprint || a.served() != own.Fingerprint {
		t.Errorf("a stop gives %v, %v", changed, err)
	}
}

// TestRollback is for a Postgres that does not accept a new certificate.
func TestRollback(t *testing.T) {
	a, ca := withAuthority(t)
	own := a.mustStart()
	if err := a.manager.Rollback(); reason(err) != ReasonMissing {
		t.Errorf("there is nothing before the first one: %v", err)
	}
	a.refresh(true, "")
	if err := a.manager.Rollback(); err != nil {
		t.Fatal(err)
	}
	if s := a.manager.State(); s.Fingerprint != own.Fingerprint || a.served() != own.Fingerprint || !s.Waiting {
		t.Errorf("the old certificate is not back: %+v", s)
	}
	if s := a.mustStart(); s.Fingerprint != own.Fingerprint {
		t.Error("a restart uses the refused certificate")
	}

	good := a.refresh(true, "")
	a.manager.Confirm()
	if err := a.manager.Rollback(); reason(err) != ReasonMissing {
		t.Errorf("after the confirmation: %v", err)
	}
	a.set(good.RenewAt)
	if s := a.refresh(true, ""); s.Fingerprint == good.Fingerprint {
		t.Fatal("no renewal")
	}
	if err := a.manager.Rollback(); err != nil {
		t.Fatal(err)
	}
	if s := a.mustStart(); s.Fingerprint != good.Fingerprint || s.Trust != TrustPublic {
		t.Errorf("a restart after the return: %+v", s)
	}

	// Two renewals without an answer from Postgres go back to the last good one.
	ca.lifetime = 100 * time.Hour
	a.refresh(true, "")
	a.wait(60 * time.Hour)
	a.refresh(true, "")
	if err := a.manager.Rollback(); err != nil || a.served() != good.Fingerprint {
		t.Errorf("the last good one is not back: %v", err)
	}
}

func TestRollbackNeverUsesAnExpiredPair(t *testing.T) {
	a, ca := newApp(t), newAuthority(t)
	pair := func(life time.Duration) *Material {
		key, c := newKey(t), leaf("db.example.com")
		c.NotAfter = now.Add(life)
		m, err := Parse(ca.sign(key.Public(), c), keyPEM(t, key), now)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	a.config.Provided = pair(time.Hour)
	a.mustStart()
	if err := a.manager.Provide(pair(day)); err != nil {
		t.Fatal(err)
	}
	next := a.refresh(true, "")
	a.wait(2 * time.Hour)
	if err := a.manager.Rollback(); reason(err) != ReasonExpired || a.served() != next.Fingerprint {
		t.Errorf("the return says %v", err)
	}
}

// TestFullVolume shows that a certificate works without its place on the
// volume, and that the authority does not have to make it again.
func TestFullVolume(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can always write")
	}
	a, ca := withAuthority(t)
	a.mustStart()
	folder := filepath.Join(a.volume, "tls")
	if err := os.Chmod(folder, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(folder, 0o700)
	first := a.refresh(true, ReasonStorage)
	a.refresh(false, ReasonStorage)
	if ca.requests() != 1 {
		t.Errorf("%d requests", ca.requests())
	}
	if err := os.Chmod(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	a.refresh(false, "")
	if s := a.mustStart(); s.Fingerprint != first.Fingerprint || ca.requests() != 1 {
		t.Error("the certificate is not on the volume later")
	}
}

func TestFailedPublicationKeepsTheOldPair(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can always write")
	}
	a, ca := withAuthority(t)
	own := a.mustStart()
	folder := filepath.Join(a.run, "tls")
	if err := os.Chmod(folder, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(folder, 0o700)
	s, changed, err := a.manager.Refresh(t.Context())
	if reason(err) != ReasonStorage || changed || s.Fingerprint != own.Fingerprint || a.served() != own.Fingerprint {
		t.Errorf("the publication: %+v, %v, %v", s, changed, err)
	}
	if err := os.Chmod(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if s := a.refresh(true, ""); s.Trust != TrustPublic || ca.requests() != 1 {
		t.Errorf("the next try gives %+v after %d requests", s, ca.requests())
	}
}

func TestSetup(t *testing.T) {
	store, active := open(t, filepath.Join(t.TempDir(), "a")), open(t, filepath.Join(t.TempDir(), "b"))
	ca := newAuthority(t)
	for name, c := range map[string]struct {
		config Config
		want   Reason
	}{
		"nothing":                 {Config{}, ReasonSetup},
		"no active folder":        {Config{Store: store}, ReasonSetup},
		"authority, no name":      {Config{Store: store, Active: active, Issuer: ca}, ReasonNoPublicName},
		"authority, private name": {Config{Store: store, Active: active, Issuer: ca, Names: mustNames(t, "", "10.0.0.1")}, ReasonNoPublicName},
		"complete":                {Config{Store: store, Active: active}, ""},
	} {
		if _, err := New(c.config); reason(err) != c.want {
			t.Errorf("%s: %v", name, err)
		}
	}
	m, err := New(Config{Store: store, Active: active})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Refresh(t.Context()); reason(err) != ReasonSetup {
		t.Errorf("a refresh before the start: %v", err)
	}
}

// TestManyAtTheSameTime is for the race detector. It also shows that waiting
// callers do not ask the authority again.
func TestManyAtTheSameTime(t *testing.T) {
	a, ca := withAuthority(t)
	a.mustStart()
	var all sync.WaitGroup
	var changes atomic.Int64
	for range 8 {
		all.Go(func() {
			_, changed, err := a.manager.Refresh(t.Context())
			if err != nil {
				t.Error(err)
			}
			if changed {
				changes.Add(1)
			}
		})
		all.Go(func() {
			for range 50 {
				if s := a.manager.State(); s.Fingerprint == "" || s.Instructions() == nil {
					t.Error("the state is empty")
				}
			}
		})
	}
	all.Wait()
	if ca.requests() != 1 || changes.Load() != 1 {
		t.Errorf("%d requests, and %d changes", ca.requests(), changes.Load())
	}
}

// TestStateDuringARequest shows that a slow authority does not block a status.
func TestStateDuringARequest(t *testing.T) {
	a, ca := withAuthority(t)
	own := a.mustStart()
	ca.wait = true
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = a.manager.Refresh(ctx)
	}()
	for ca.requests() == 0 {
		time.Sleep(time.Millisecond)
	}
	if a.manager.State().Fingerprint != own.Fingerprint {
		t.Error("no state during a request")
	}
	// A second caller can stop too, while the first one works.
	short, stop := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer stop()
	if _, _, err := a.manager.Refresh(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the second caller gets %v", err)
	}
	cancel()
	<-done
}
