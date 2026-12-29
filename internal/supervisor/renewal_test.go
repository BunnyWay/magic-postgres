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

	"github.com/BunnyWay/magic-postgres/internal/acmecert"
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

const (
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
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{DNSNames: csr.DNSNames, IPAddresses: csr.IPAddresses, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(certainLife),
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
	// address replaces the domain. blocked is a problem on this side.
	address string
	blocked bool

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
	domain, addresses := "db.example.com", []netip.Addr(nil)
	if p.address != "" {
		domain, addresses = "", []netip.Addr{netip.MustParseAddr(p.address)}
	}
	names, err := tlsconfig.NewNames(domain, addresses)
	fatal(err)
	endpoint, err := acmecert.NewEndpoint(names, true, netip.MustParseAddrPort("127.0.0.1:1"))
	fatal(err)
	roots := x509.NewCertPool()
	roots.AddCert(p.signer.root)
	var issuer tlsconfig.Issuer
	issuer, err = acmecert.NewIssuer(acmecert.Config{Authority: p.signer, Endpoint: endpoint, Roots: roots})
	fatal(err)
	if p.blocked {
		issuer = nobody{}
	}
	manager, err := tlsconfig.New(tlsconfig.Config{Store: store, Active: active, Names: names, Issuer: issuer, Roots: roots})
	fatal(err)
	state, err := manager.Prepare()
	fatal(err)
	s := &supervisor{log: &p.log}
	s.operations.hook = p.hook
	p.database = &running{t: p.t, file: state.File, done: make(chan struct{})}
	fatal(p.database.Reload())
	p.renewal = &renewal{manager: manager, say: s.say, plan: acmecert.NewPlan(account, "https://authority.example.com/", endpoint)}
	if p.blocked {
		p.renewal.plan = nil
	}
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

		// The pauses have a random part. Directly after a request, the next one is
		// hours away, so a message after the restart is an error.
		for until := time.Now().Add(8 * time.Hour); p.log.String() == "" && time.Now().Before(until); {
			p.sleep(time.Minute)
		}
		p.only("before the restart", "MP612")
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

// app is a supervisor directly before the start of Postgres, with a folder that
// can stand for a volume.
func app(t *testing.T, log *bytes.Buffer, environ ...string) *supervisor {
	t.Helper()
	values, problems, warnings := settings.Load(environ)
	if len(problems)+len(warnings) > 0 {
		t.Fatal(problems, warnings)
	}
	folder := t.TempDir()
	return &supervisor{log: log, values: values, volume: folder, data: filepath.Join(folder, "docker")}
}

const (
	anycast = "BUNNYNET_MC_PUBLIC_ENDPOINTS=9.9.9.9:5432,9.9.9.9:80"
	node    = "BUNNYNET_MC_HOSTIP=5.5.5.5"
	allowed = "ALLOWED_IPS=198.51.100.7"
)

// TestAutomatic shows which start asks an authority, and what the others say. No
// part here connects to an authority.
func TestAutomatic(t *testing.T) {
	const pair = "=-----BEGIN -----END "
	for name, c := range map[string]struct {
		environ []string
		change  func(*supervisor)
		// names are empty if there is no plan for an authority.
		names string
		says  string
	}{
		"address":                     {environ: []string{node, anycast, allowed}, names: "9.9.9.9"},
		"no list":                     {environ: []string{node, anycast}, names: "9.9.9.9"},
		"domain":                      {environ: []string{node, anycast, allowed, "TLS_DOMAIN=db.example.com"}, names: "db.example.com"},
		"no port 80":                  {environ: []string{node, "BUNNYNET_MC_PUBLIC_ENDPOINTS=9.9.9.9:5432", allowed}, says: "MP614"},
		"no port 80, domain":          {environ: []string{node, "BUNNYNET_MC_PUBLIC_ENDPOINTS=9.9.9.9:5432", "TLS_DOMAIN=db.example.com"}, says: "MP614"},
		"computer":                    {environ: []string{node, "BUNNYNET_MC_PUBLIC_ENDPOINTS=5.5.5.5:5432,5.5.5.5:80", allowed}},
		"only port 80":                {environ: []string{node, "BUNNYNET_MC_PUBLIC_ENDPOINTS=9.9.9.9:80", allowed}},
		"web app":                     {environ: []string{node, "BUNNYNET_MC_PUBLIC_ENDPOINTS=9.9.9.9:80,9.9.9.9:443", allowed}},
		"other port of Postgres":      {environ: []string{node, "BUNNYNET_MC_PUBLIC_ENDPOINTS=9.9.9.9:6432,9.9.9.9:80", allowed}},
		"web app, domain":             {environ: []string{node, "BUNNYNET_MC_PUBLIC_ENDPOINTS=9.9.9.9:80,9.9.9.9:443", "TLS_DOMAIN=db.example.com"}, says: "MP103"},
		"no variable":                 {environ: []string{allowed}},
		"private domain":              {environ: []string{node, anycast, allowed, "TLS_DOMAIN=db.local"}, says: "Set TLS_DOMAIN to a domain name"},
		"private domain, no variable": {environ: []string{"TLS_DOMAIN=db.local", allowed}, says: "MP103"},
		"domain, no variable":         {environ: []string{"TLS_DOMAIN=db.example.com"}, says: "MP103"},
		"own certificate, no port":    {environ: []string{"TLS_CERTIFICATE" + pair, "TLS_KEY" + pair}, says: "MP609"},
		"no volume":                   {environ: []string{node, anycast, allowed}, change: func(s *supervisor) { s.volume = "" }, says: "MP614"},
		"volume at PGDATA":            {environ: []string{node, anycast, allowed}, change: func(s *supervisor) { s.volume = s.data }, says: "MP614"},
		"unsafe folder": {environ: []string{node, anycast, allowed}, says: "MP614", change: func(s *supervisor) {
			if err := errors.Join(os.Mkdir(s.data+".acme", 0o700), os.Chmod(s.data+".acme", 0o777)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			s := app(t, &log, c.environ...)
			if c.change != nil {
				c.change(s)
			}
			if s.values.IsSet(settings.TLSCertificate) {
				s.secure(c.environ)
			} else {
				s.automatic(c.environ)
			}
			var names string
			if w := s.outside.renewal; w != nil && w.plan != nil {
				names = w.names.Domain()
				for _, a := range w.names.Addresses() {
					names += a.String()
				}
			}
			if names != c.names {
				t.Errorf("the names are %q", names)
			}
			if text := log.String(); (c.says == "") != (text == "") || !strings.Contains(text, c.says) {
				t.Errorf("the log is:\n%s", text)
			}
			if w := s.outside.renewal; c.says == "MP614" && w != nil && w.run(nil) == nil {
				t.Error("there is no end")
			}
			if (strings.HasPrefix(name, "no port 80") || name == "private domain") && s.outside.renewal != nil {
				t.Error("the certificate of an authority stays in use")
			}
		})
	}
}

func TestAutomaticCertificatesOff(t *testing.T) {
	const pair = "=-----BEGIN -----END "
	for name, extra := range map[string][]string{
		"address":              nil,
		"domain and directory": {"TLS_DOMAIN=db.example.com", "ACME_DIRECTORY=https://authority.example.com/directory"},
		"own certificate":      {"TLS_CERTIFICATE" + pair, "TLS_KEY" + pair, "ACME_DIRECTORY=https://authority.example.com/directory"},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			env := append([]string{node, anycast, "TLS_AUTO_CERTIFICATE=off"}, extra...)
			s := app(t, &log, env...)
			s.automatic(env)
			if s.outside.renewal != nil || !s.values.Outside() {
				t.Error("the image plans a renewal or closes access")
			}
			if _, err := os.Stat(s.data + ".acme"); !os.IsNotExist(err) {
				t.Errorf("the account folder must stay absent: %v", err)
			}
			if text := log.String(); strings.Count(text, "INFO MP615") != 1 || !strings.Contains(text, "TLS_DOMAIN") || !strings.Contains(text, "ACME_DIRECTORY") {
				t.Errorf("the log is:\n%s", text)
			}
		})
	}
}

func TestAutomaticCertificatesOffKeepsRetryTime(t *testing.T) {
	at(t, func(t *testing.T, p *place) {
		p.signer.set(true)
		p.start()
		p.sleep(time.Minute)
		p.said("first failure", "MP611", "MP612")
		p.stop()

		var log bytes.Buffer
		env := []string{node, anycast, "TLS_AUTO_CERTIFICATE=off", "TLS_DOMAIN=db.example.com", "ACME_DIRECTORY=https://authority.example.com/"}
		s := app(t, &log, env...)
		s.volume, s.data = p.folder, filepath.Join(p.folder, "data")
		s.automatic(env)

		p.signer.set(false)
		p.start()
		p.sleep(time.Minute)
		p.said("before the retry", "MP611")
		p.sleep(time.Hour)
		p.said("after the retry", "MP608")
	})
}

// TestProblemHere shows that a problem on this side keeps the last certificate of
// the authority in use, and asks nobody.
func TestProblemHere(t *testing.T) {
	at(t, func(t *testing.T, p *place) {
		p.start()
		p.sleep(time.Minute)
		good := p.renewal.manager.State()
		if good.Waiting {
			t.Fatal("there is no certificate")
		}
		p.stop()
		p.blocked = true
		p.start()
		p.sleep(2 * certainLife)
		p.shows("with a problem here", good)
		tells := strings.Join((&outside{manager: p.renewal.manager, renewal: p.renewal}).instructions(), " ")
		if !strings.Contains(tells, "until you correct the problem in MP614") || strings.Contains(tells, "until a new certificate arrives") {
			t.Errorf("after the end, the instructions are %q", tells)
		}
		if p.signer.asked != 1 {
			t.Errorf("%d requests", p.signer.asked)
		}
	})
}

// TestInstructionsAfterAProblemHere shows that clients can check the self-signed
// certificate if no other one is on its way.
func TestInstructionsAfterAProblemHere(t *testing.T) {
	at(t, func(t *testing.T, p *place) {
		p.blocked = true
		p.start()
		tells := strings.Join((&outside{manager: p.renewal.manager, renewal: p.renewal}).instructions(), "\n")
		for _, want := range []string{"`sslmode=verify-ca` and `sslrootcert=server.crt`", "BEGIN CERTIFICATE", p.renewal.manager.State().Fingerprint} {
			if !strings.Contains(tells, want) {
				t.Errorf("%q is not in the instructions:\n%s", want, tells)
			}
		}
		if strings.Contains(tells, "arrives") {
			t.Errorf("the customer waits for nothing:\n%s", tells)
		}
	})
}

// TestNewAddress has a different public address after a restart.
func TestNewAddress(t *testing.T) {
	at(t, func(t *testing.T, p *place) {
		for i, address := range []string{"9.9.9.9", "8.8.8.8"} {
			p.address = address
			p.start()
			p.sleep(time.Minute)
			c, _ := p.database.Certificate(t.Context())
			if len(c.IPAddresses) != 1 || c.IPAddresses[0].String() != address || p.signer.asked != i+1 {
				t.Errorf("%s: the certificate is for %v, after %d requests", address, c.IPAddresses, p.signer.asked)
			}
			p.stop()
		}
	})
}
