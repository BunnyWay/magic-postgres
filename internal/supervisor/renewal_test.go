package supervisor

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/access"
	"github.com/BunnyWay/magic-postgres/internal/acmecert"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

const (
	client = "198.51.100.7/32"
	// leak is in each error of the authority, and must be nowhere else.
	leak        = "TEXT-OF-THE-AUTHORITY"
	certainLife = 160 * time.Hour
)

// signer is an authority without a check of the names.
type signer struct {
	key  *ecdsa.PrivateKey
	root *x509.Certificate

	mu    sync.Mutex
	down  bool
	asked int
}

func newSigner(t *testing.T) *signer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{Subject: pkix.Name{CommonName: "root"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(9000 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	if c, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	return &signer{key: key, root: c}
}

func (s *signer) set(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

func (s *signer) Obtain(_ context.Context, o acmecert.Order, _ *acmecert.Challenge) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asked++; s.down {
		return nil, errors.New(leak)
	}
	csr, err := x509.ParseCertificateRequest(o.CSR)
	if err != nil {
		return nil, err
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{DNSNames: csr.DNSNames, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(certainLife),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, s.root, csr.PublicKey, s.key)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), err
}

// running is a Postgres that loads its file only after a signal.
type running struct {
	t    *testing.T
	file string
	done chan struct{}

	mu    sync.Mutex
	shown *x509.Certificate
}

func (r *running) Done() <-chan struct{} { return r.done }

func (r *running) Reload() error {
	content, err := os.ReadFile(r.file)
	if err != nil {
		return err
	}
	b, _ := pem.Decode(content)
	c, err := x509.ParseCertificate(b.Bytes)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shown = c
	return err
}

func (r *running) Certificate(context.Context) (*x509.Certificate, error) {
	select {
	case <-r.done:
		return nil, errors.New("Postgres is not there")
	default:
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.shown, nil
}

// journal is a log that a test can read while the image writes.
type journal struct {
	mu   sync.Mutex
	text strings.Builder
}

func (j *journal) Write(b []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.text.Write(b)
}

func (j *journal) String() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.text.String()
}

// take returns the log, and empties it.
func (j *journal) take() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	defer j.text.Reset()
	return j.text.String()
}

// place is one volume with an app that starts more than once.
type place struct {
	t      *testing.T
	folder string
	signer *signer
	log    journal
	hook   *double

	database *running
	renewal  *renewal
	stop     func()
}

func newPlace(t *testing.T) *place {
	return &place{t: t, folder: t.TempDir(), signer: newSigner(t), hook: new(double), stop: func() {}}
}

func (p *place) start() {
	p.t.Helper()
	fatal := func(err error) {
		p.t.Helper()
		if err != nil {
			p.t.Fatal(err)
		}
	}
	data := filepath.Join(p.folder, "data")
	account, err := acmecert.OpenAccount(data+".acme", data)
	fatal(err)
	store, err := tlsconfig.OpenFolder(data+".tls", data, tlsconfig.NoGroup)
	fatal(err)
	active, err := tlsconfig.OpenFolder(filepath.Join(p.folder, "active"), data, tlsconfig.NoGroup)
	fatal(err)
	names, err := tlsconfig.NewNames("db.example.com", nil)
	fatal(err)
	endpoint, err := acmecert.NewEndpoint(names, true, netip.MustParseAddrPort("127.0.0.1:1"))
	fatal(err)
	roots := x509.NewCertPool()
	roots.AddCert(p.signer.root)
	issuer, err := acmecert.NewIssuer(acmecert.Config{Authority: p.signer, Endpoint: endpoint, Roots: roots})
	fatal(err)
	manager, err := tlsconfig.New(tlsconfig.Config{Store: store, Active: active, Names: names, Issuer: issuer, Roots: roots})
	fatal(err)
	state, err := manager.Prepare()
	fatal(err)
	s := &supervisor{log: &p.log}
	s.operations.hook = p.hook
	p.database = &running{t: p.t, file: state.File, done: make(chan struct{})}
	fatal(p.database.Reload())
	p.renewal = &renewal{manager: manager, say: s.say, plan: acmecert.NewPlan(account, "https://authority.example.com/", endpoint, "")}
	p.stop = p.renewal.run(p.database)
}

func (p *place) sleep(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// codes lists the messages in the log, and empties it.
func (p *place) codes() (all []string) {
	log := p.log.take()
	for _, line := range strings.Split(log, "\n") {
		if f := strings.Fields(line); len(f) > 2 && strings.HasPrefix(f[2], "MP") {
			all = append(all, strings.TrimSuffix(f[2], ":"))
		}
	}
	if strings.Contains(log, leak) || strings.Contains(log, "authority.example.com") {
		p.t.Errorf("a text of the authority, or its address, is in:\n%s", log)
	}
	return all
}

func (p *place) said(when string, want ...string) {
	p.t.Helper()
	if got := p.codes(); !slices.Equal(got, want) {
		p.t.Errorf("%s: the messages are %v, want %v", when, got, want)
	}
}

func at(t *testing.T, test func(*testing.T, *place)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		p := newPlace(t)
		defer func() { p.stop() }()
		test(t, p)
	})
}

// shows wants Postgres to use exactly this certificate.
func (p *place) shows(when string, want tlsconfig.State) {
	p.t.Helper()
	if c, _ := p.database.Certificate(p.t.Context()); tlsconfig.Fingerprint(c) != want.Fingerprint {
		p.t.Errorf("%s: Postgres shows a different certificate", when)
	}
}

// only wants no other message than this one, and at least one. It returns the
// log.
func (p *place) only(when, code string) string {
	p.t.Helper()
	log := p.log.String()
	if got := p.codes(); len(got) == 0 || slices.ContainsFunc(got, func(c string) bool { return c != code }) {
		p.t.Errorf("%s: the messages are %v", when, got)
	}
	return log
}

// TestOutageOfTheAuthority follows an app from its first start over two outages.
// Postgres keeps its certificate, and each failure is an alert.
func TestOutageOfTheAuthority(t *testing.T) {
	at(t, func(t *testing.T, p *place) {
		p.signer.set(true)
		p.start()
		own := p.renewal.manager.State()
		p.sleep(5 * time.Minute)
		p.shows("without a certificate", own)
		if !own.Waiting || !strings.Contains(p.log.String(), "self-signed") {
			t.Error("the log does not tell which certificate is in use")
		}
		p.said("without a certificate", "MP611", "MP612")
		p.signer.set(false)
		p.sleep(time.Hour)
		first := p.renewal.manager.State()
		p.shows("the first certificate", first)
		if log := p.log.String(); first.Waiting || !strings.Contains(log, "sslmode=verify-full") {
			t.Errorf("the first certificate gives:\n%s", log)
		}
		p.said("the first certificate", "MP608")

		p.sleep(time.Until(first.RenewAt) + 9*time.Hour)
		second := p.renewal.manager.State()
		if second.Fingerprint == first.Fingerprint {
			t.Fatal("there is no renewal")
		}
		p.shows("the renewal", second)
		p.said("the renewal", "MP608")
		if got := p.hook.names(); !slices.Equal(got, []string{"certificate_failed", "certificate_new", "certificate_new"}) {
			t.Errorf("the events are %v", got)
		}

		p.signer.set(true)
		p.sleep(time.Until(second.Ends) - time.Minute)
		if log := p.only("the outage", "MP612"); strings.Contains(log, "ended at") {
			t.Error("the log says too early that the certificate ended")
		}
		alerts := len(p.hook.names())
		p.sleep(24 * time.Hour)
		p.shows("after the end", second)
		if log := p.only("after the end", "MP612"); !strings.Contains(log, "ended at "+second.Ends.UTC().Format(time.RFC3339)) {
			t.Errorf("the log does not have the end:\n%s", log)
		}
		if got := p.hook.names()[alerts:]; len(got) == 0 || slices.ContainsFunc(got, func(n string) bool { return n != "certificate_failed" }) {
			t.Errorf("the events after the end are %v", got)
		}

		p.stop()
		p.start()
		p.sleep(time.Minute)
		p.shows("after a restart", second)
		p.said("after a restart")
		if got := (&outside{manager: p.renewal.manager, renewal: p.renewal}).instructions(); !strings.Contains(strings.Join(got, " "), "refuse the connection until a new certificate") {
			t.Errorf("the instructions after the end are %q", got)
		}
		p.signer.set(false)
		p.sleep(9 * time.Hour)
		third := p.renewal.manager.State()
		if third.Fingerprint == second.Fingerprint {
			t.Error("there is no new certificate after the outage")
		}
		p.shows("the return", third)
		p.said("the return", "MP608")
		for _, e := range p.hook.sent {
			if strings.Contains(e.Line(), leak) || len(e.Facts) > 0 {
				t.Errorf("the webhook gets %+v", e)
			}
		}
	})
}

// TestEndOfPostgres shows that the end of the database is not a problem with
// the certificate.
func TestEndOfPostgres(t *testing.T) {
	at(t, func(t *testing.T, p *place) {
		p.start()
		p.sleep(time.Minute)
		p.said("the start", "MP611", "MP608")
		close(p.database.done)
		p.sleep(2 * certainLife)
		p.said("the end")
		if p.signer.asked != 1 {
			t.Errorf("%d requests", p.signer.asked)
		}
	})
}

// TestACMENeedsThePlace shows that nothing happens if the answer cannot stay,
// or without a list of clients.
func TestACMENeedsThePlace(t *testing.T) {
	environ := []string{"ACME_DIRECTORY=https://authority.example.com/", "ACME_ACCEPT_TERMS=yes", "ACME_LISTEN=0.0.0.0:80", "TLS_DOMAIN=db.example.com"}
	const data = "/var/lib/postgresql/19/docker"
	values, problems, _ := settings.Load(append(environ, "ALLOWED_IPS="+client))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	for _, volume := range []string{"", data} {
		s := &supervisor{values: values, data: data, volume: volume}
		var p *tlsconfig.Problem
		if err := s.automatic(); !errors.As(err, &p) || p.Reason != reasonVolume || s.outside.renewal != nil {
			t.Errorf("%q: %v", volume, err)
		}
	}
	var log bytes.Buffer
	s := &supervisor{log: &log, data: data, volume: "/var/lib/postgresql"}
	s.values, _, _ = settings.Load(environ)
	s.secure(environ)
	if s.outside.renewal != nil || s.server != nil || s.outside.rules != access.Pod || !strings.Contains(log.String(), message.CertificateUnused.Code) {
		t.Errorf("%+v\n%s", s.outside, log.String())
	}
}
