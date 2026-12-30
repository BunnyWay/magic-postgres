package tls

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"maps"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

const publicName = "1-1-1-1.sslip.io"

// issue returns a self-signed certificate for the name, or one of an authority.
func issue(t *testing.T, signed bool, host string) (root, certificate, key string) {
	root, sign := newAuthority(t)
	certificate, key = sign(signed, host, 159*time.Hour)
	return root, certificate, key
}

// newAuthority returns the certificate of an authority, and a function for the others.
func newAuthority(t *testing.T) (root string, sign func(signed bool, host string, life time.Duration) (certificate, key string)) {
	t.Helper()
	make := func(c, parent *x509.Certificate, signer *ecdsa.PrivateKey) ([]byte, *ecdsa.PrivateKey) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if signer == nil {
			parent, signer = c, k
		}
		der, err := x509.CreateCertificate(rand.Reader, c, parent, k.Public(), signer)
		if err != nil {
			t.Fatal(err)
		}
		return der, k
	}
	name := func(n int64, life time.Duration, c x509.Certificate) *x509.Certificate {
		c.SerialNumber, c.Subject = big.NewInt(n), pkix.Name{CommonName: "SIMULATED"}
		c.NotBefore, c.NotAfter = time.Now().Add(-min(life, time.Hour)), time.Now().Add(life)
		return &c
	}
	parent := name(1, 159*time.Hour, x509.Certificate{IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign})
	authority, signer := make(parent, nil, nil)
	return block("CERTIFICATE", authority), func(signed bool, host string, life time.Duration) (string, string) {
		leaf, by := name(2, life, x509.Certificate{ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}), signer
		if ip := net.ParseIP(host); ip != nil {
			leaf.IPAddresses = []net.IP{ip.To4()}
		} else {
			leaf.DNSNames = []string{host}
		}
		if !signed {
			by = nil
		}
		der, k := make(leaf, parent, by)
		private, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return block("CERTIFICATE", der), block("PRIVATE KEY", private)
	}
}

// acmeFake adds the automatic certificate, port 80, and new starts to fake.
type acmeFake struct {
	*fake
	t *testing.T
	// ready has the certificate of the authority, and its key. It arrives after some looks.
	ready [2]string
	// asks tells that the image asks the authority now. clock is the time in the container,
	// and started, asked and issued are such times. Zero is never.
	asks                          bool
	clock, started, asked, issued int
	looks                         int
	// listens is the answer on port 80. Empty is a closed port.
	listens string
	// atLook starts at the first look from outside while the image asks, or without port 80.
	atLook func()
	// source is the address of the client. door tells that port 80 is open in the container.
	source string
	door   bool
	// more has other lines of the log.
	more []string
	// production permits an app that asks the production directory of Let's Encrypt, and unlisted one
	// without ALLOWED_IPS.
	production, unlisted bool
}

// app is the app with the database, or nil.
func (f *acmeFake) app() *fakeApp { return f.find(database) }

// at is the text of a time in the container.
func at(n int) string {
	if n == 0 {
		return "never"
	}
	return fmt.Sprintf("%d.5", n)
}

// begin is a new start of Postgres.
func (f *acmeFake) begin(n int) { f.started, f.app().started = n, at(n) }

func (f *acmeFake) use(certificate, key string) {
	f.app().certificate, f.app().key = certificate, key
}

// start is a new start of the container with the settings of the app.
func (f *acmeFake) start() {
	a := f.app()
	if directory := a.env()["ACME_DIRECTORY"]; !f.production && strings.Contains(a.ports, "80\u219280") && (directory == "" || strings.HasPrefix(directory, "https://acme-v02.")) {
		f.t.Error("the app starts with the production directory")
	}
	f.clock++
	f.begin(f.clock)
	f.asks = f.issued == 0 && strings.Contains(a.ports, "80\u219280") && a.env()["ACME_DIRECTORY"] != noDirectory
	list, listed := a.env()["ALLOWED_IPS"]
	if !listed && !f.unlisted {
		f.t.Error("the app starts without a list, so it is open to everybody")
	}
	if list == "" && f.Fault != "closed by default" {
		list = everybody
	}
	if a.allow = list; f.Fault == "closed before" && f.asks {
		a.allow = ""
	}
	if w, ok := a.Containers[webContainer]; ok {
		if a.env()["TLS_AUTO_CERTIFICATE"] != "off" || list != first || w.Image != webImage || !slices.Equal(w.Command, webCommand(a.Name)) || len(w.Endpoints) != 0 {
			f.t.Error("wrong web app or database settings")
		}
		f.door, f.listens = true, a.Name
		f.more = append(f.more, "[magic] INFO MP615: SIMULATED", "[magic] - See MP612: SIMULATED")
		switch f.Fault {
		case "silent log":
			f.more = nil
		case "request":
			f.more = append(f.more, "[magic] INFO MP611: SIMULATED")
		case "renewal":
			f.more = append(f.more, "[magic] INFO MP608: SIMULATED")
		case "MP612":
			f.more = append(f.more, "[magic] WARNING MP612: SIMULATED")
		case "lost port":
			if f.clock == 4 {
				f.listens = ""
			}
		}
		if a.certificate != "" {
			return
		}
	}
	if f.issued == 0 {
		name := "localhost" // As the image without port 80.
		if f.asks {
			name = cmp.Or(a.env()["TLS_DOMAIN"], public)
		}
		_, certificate, key := issue(f.t, false, name)
		f.use(certificate, key)
	}
	if f.Fault == "asks without port 80" && !strings.Contains(a.ports, "80\u219280") {
		f.asked = f.clock
	}
}

// arrive is the certificate of the authority.
func (f *acmeFake) arrive() {
	f.use(f.ready[0], f.ready[1])
	f.clock += 2
	f.asked, f.issued, f.asks = f.clock, f.clock, false
	if f.Fault == "closed before" {
		f.app().allow = f.app().env()["ALLOWED_IPS"]
	}
	switch f.Fault {
	case "Postgres stops":
		f.clock++
		f.begin(f.clock)
	case "Postgres stops before the file":
		f.begin(f.clock - 1)
	case "port 80 stays open":
		f.listens = "open"
	}
}

// logged is the answer of the platform for the log, from the newest line.
func logged(address string, lines []string) []object {
	u, _ := url.Parse(address)
	list := []object{}
	for i, l := range lines {
		if strings.Contains(l, u.Query().Get("search")) {
			list = append(list, object{"logId": strconv.Itoa(i), "timestamp": "2026-12-25T10:00:00Z", "message": object{"log": l}})
		}
	}
	limit, _ := strconv.Atoi(u.Query().Get("limit"))
	offset, _ := strconv.Atoi(u.Query().Get("offset"))
	offset = min(offset, len(list))
	return list[offset:min(offset+limit, len(list))]
}

// deployed starts the container of the database after each change.
func (f *acmeFake) deployed(dir string, app, before *standin.App) {
	var previous fakeApp
	if a := f.inApp[app.ID]; a != nil {
		previous = *a
	}
	f.fake.deployed(dir, app, before)
	a, env := f.inApp[app.ID], app.Containers[database].Env
	switch {
	case before == nil:
		if directory := env["ACME_DIRECTORY"]; strings.Contains(a.ports, "80\u219280") && directory != noDirectory && !f.production {
			f.t.Errorf("the app starts at once with the directory %q", directory)
		}
	case maps.Equal(env, before.Containers[database].Env): // A restart.
		if f.start(); f.Fault == "new request" {
			f.asked++
		}
		return
	default:
		if f.Fault == "other address" {
			a.Endpoints = []object{maps.Clone(a.Endpoints[0])}
			a.Endpoints[0]["host"] = second + ":5432"
		}
		// The address leads to the old container for some time. Two looks and two logins come there.
		previous.App, previous.old = before, true
		f.before, f.late = &previous, 6
	}
	f.start()
}

// logs has the lines of the image, and those of a test.
func (f *acmeFake) logs(_ *standin.App, path string) (string, int) {
	lines := append([]string{"[magic] - The reason: SIMULATED."}, f.more...)
	if !strings.Contains(f.app().ports, "80\u219280") && f.Fault != "silent log" {
		lines = append(lines, "[magic] WARNING MP614: SIMULATED", "[magic] - Add port 80 to the Anycast endpoint. SIMULATED")
	}
	if f.Fault == "no renewal" { // Postgres has the last line of the second page.
		lines = append(append(lines, slices.Repeat([]string{"LOG:  SIMULATED"}, 1500)...), "LOG:  could not load the certificate of "+first)
	}
	return standin.Text(object{"items": logged(path, lines)})
}

func (f *acmeFake) console(app *standin.App, _, script string) (string, int) {
	a, out := f.inApp[app.ID], ""
	if m := regexp.MustCompile(`GET /([0-9a-f]+) .*\\r\\n\\r\\n([0-9a-f]+)\\n`).FindStringSubmatch(script); m != nil {
		f.listens = m[2]
		if f.Fault == "port 80 of a different app" {
			f.listens = "different"
		}
		f.Mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		f.Mu.Lock()
		f.listens, out = "", "served=3\n"
	} else if _, n, ok := strings.Cut(script, "echo written="); ok {
		out = "written=" + n[:1] + "\n"
	} else {
		door := "closed"
		if f.Fault == "port 80 stays open in the container" && f.issued > 0 || f.door {
			door = "open"
		}
		out = "system_id=" + system + "\nfingerprint=" + a.print() + "\nstarted=" + at(f.started) + "\nport80=" + door +
			"\nasked=" + at(f.asked) + "\nissued=" + at(f.issued) + "\n"
		list := rules(a.allow)
		if a.allow == "" { // Only the containers of the app, as access.Pod.
			list = map[string]string{"rule_1": "host_127.0.0.1_255.255.255.255_scram-sha-256"}
		}
		for k, v := range list {
			out += k + "=" + v + "\n"
		}
	}
	return begin + "\n" + out + "@tls exit=0\n", 0
}

func (f *acmeFake) dial(ctx context.Context, network, address string) (net.Conn, error) {
	f.Mu.Lock()
	refused := &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
	if address == public+":80" {
		defer f.Mu.Unlock()
		if f.listens == "" || f.app() == nil {
			return nil, refused
		}
		client, server := net.Pipe()
		challenge := f.Fault == "challenge listener"
		go func(text string) {
			request := make([]byte, 256)
			n, _ := server.Read(request)
			if challenge && strings.HasPrefix(string(request[:n]), "GET /.well-known/acme-challenge/") {
				text = "challenge"
			}
			server.Write([]byte("HTTP/1.0 200 OK\r\n\r\n" + text))
			server.Close()
		}(f.listens)
		return client, nil
	}
	if f.app() == nil { // The app is gone.
		f.Mu.Unlock()
		return f.fake.dial(first)(ctx, network, address)
	}
	if f.late == 0 && (f.asks || f.app().ports == onlyPorts || f.app().env()["TLS_AUTO_CERTIFICATE"] == "off") {
		if f.looks++; f.looks == 1 && f.atLook != nil {
			f.atLook()
		}
		if f.asks && f.looks == 12 && f.Fault != "no certificate" {
			f.arrive()
		}
	}
	open, source := f.app().allow != "" || f.late > 0, f.source
	f.Mu.Unlock()
	if !open {
		return nil, refused
	}
	return f.fake.dial(source)(ctx, network, address)
}

// newACME has the certificate that arrives later, because its authority must be known.
func newACME(t *testing.T, c Case, fault string) (*acmeFake, *Driver) {
	f := &acmeFake{fake: newFake(), t: t, source: first}
	f.Deployed, f.Console, f.Logs = f.deployed, f.console, f.logs
	f.Fault, f.production, f.unlisted = fault, c == Production || c == Long, c == Production
	name := public
	if c == Domain {
		name = publicName
	}
	if fault == "other name" {
		name = second
	}
	authority, certificate, key := issue(t, true, name)
	f.ready = [2]string{certificate, key}
	d := driver(f.fake)
	d.Dial, d.Case, d.roots = f.dial, c, []byte(authority)
	if c == Production {
		helper(t, f.fake, d, second, nil)
	}
	// A slow computer must not break a run, so only a fault that ends with a limit has a
	// short one. The first certificate has 15 of these minutes.
	d.Time.Poll, d.Time.Ready, d.Time.Gone, d.oneMinute = 20*time.Millisecond, 20*time.Second, 20*time.Second, time.Second
	switch fault {
	case "no certificate", "other name":
		d.oneMinute = 100 * time.Millisecond
	case "port 80 of a different app", "port 80 stays open", "port 80 stays open in the container", "silent log":
		d.Time.Ready = 3 * time.Second
	}
	switch c {
	case Web:
		d.oneMinute = 40 * time.Millisecond
	case Renewal:
		withAuthority(t, f, d)
	case Long:
		withWait(t, f, d)
	}
	return f, d
}

// TestACME does each case, and then breaks one fact at a time. In each run, nothing stays.
func TestACME(t *testing.T) {
	const both = "5432\u21925432, 80\u219280"
	start := map[string]string{"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD", "BACKUPS": "off", "ALLOWED_IPS": first}
	open := map[string]string{"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD", "BACKUPS": "off"}
	staging := map[string]string{"ACME_DIRECTORY": "https://acme-staging-v02.api.letsencrypt.org/directory", "SSL_CERT_DIR": rootsDir}
	maps.Copy(staging, start)
	domain := map[string]string{"TLS_DOMAIN": publicName}
	maps.Copy(domain, staging)
	renewal := map[string]string{"ACME_DIRECTORY": "https://" + issuerIP + ":14000/dir", "SSL_CERT_DIR": rootsDir}
	maps.Copy(renewal, start)
	for _, x := range []struct {
		is    Case
		steps int
		env   map[string]string
		ports string
		// faults have the text of the error.
		faults map[string]string
	}{
		{Staging, 8, staging, both, map[string]string{
			"other address":                       "different ID or address",
			"port 80 of a different app":          "did not see",
			"closed before":                       "no client logged in before",
			"no certificate":                      "no certificate of the authority",
			"other name":                          "no certificate of the authority",
			"Postgres stops":                      "started after the certificate",
			"Postgres stops before the file":      "started again after the login",
			"port 80 stays open":                  "no closed port 80",
			"port 80 stays open in the container": "port 80 is open in the container",
			"new request":                         "a new request",
		}},
		{Domain, 7, domain, both, map[string]string{
			"no certificate":     "no certificate of the authority",
			"Postgres stops":     "started after the certificate",
			"port 80 stays open": "no closed port 80",
		}},
		{Production, 9, open, both, map[string]string{
			"closed by default":       "THE IMAGE IS CLOSED BY DEFAULT",
			"no certificate":          "no certificate of the authority",
			"port 80 stays open":      "no closed port 80",
			"plain works":             "the outcome is asks-password, and not denied-no-tls",
			"any password":            "the outcome is unknown, and not wrong-password",
			"only the first computer": "the default of the image refuses the second computer",
		}},
		{NoPort80, 6, start, onlyPorts, map[string]string{
			"asks without port 80": "asked an authority without port 80",
			"silent log":           "the log does not have",
		}},
		{Renewal, 11, renewal, both, map[string]string{
			"no certificate":                 "no certificate of the authority in 2.4s", // 24 minutes, after the pause of the image.
			"no plan files":                  "plans.txt is not complete",
			"no way to the authority":        "no way from the database",
			"no renewal":                     "no new certificate of the authority",
			"Postgres stops for the renewal": "from before the renewal ended",
			"no alert":                       "no alert",
			"only an old alert":              "no alert",
			"alert of an own certificate":    "no alert",
			"self-signed after the restart":  "does not use the certificate",
			"no request after the return":    "no new certificate of the authority",
		}},
		{Long, 9, start, both, map[string]string{
			"no certificate":        "no certificate of the authority",
			"never renews":          "did not renew the certificate before",
			"same certificate":      "Postgres shows the same certificate as before the wait",
			"late renewal":          "only after the limit",
			"earlier certificate":   "does not start later",
			"refused":               "verify-full refuses the new certificate",
			"new start":             "Postgres started again for the renewal",
			"new start in the wait": "Postgres started again during the wait",
			"port 80 outside":       "no closed port 80",
			"port 80 inside":        "port 80 is open in the container",
			"new address":           "The public address of this computer is not the one",
		}},
	} {
		for _, fault := range append([]string{""}, slices.Sorted(maps.Keys(x.faults))...) {
			t.Run(string(x.is)+"/"+fault, func(t *testing.T) {
				t.Parallel()
				f, d := newACME(t, x.is, fault)
				s, err := d.Run(t.Context(), root(t), spec(t))
				if fault == "" && (err != nil || s.Result != Pass || s.Case != x.is || len(s.Passed) != x.steps) ||
					fault != "" && (err == nil || !strings.Contains(err.Error(), x.faults[fault]) || s.Result != Fail) {
					t.Fatalf("%+v %v", s, err)
				}
				if s.Cleanup != "complete" || s.Endpoint != endRemoved {
					t.Errorf("cleanup %q, endpoint %q", s.Cleanup, s.Endpoint)
				}
				clean(t, f.fake, d)
				gone(t, d, s)
				if fault == "no way to the authority" && f.asked > 0 {
					t.Error("the run asked the authority without a way to it")
				}
				if fault != "" {
					if x.is == Long {
						for _, name := range []string{"plans.txt", "image-log.json"} {
							if _, err := os.Stat(filepath.Join(d.Dir, "evidence", name)); err != nil {
								t.Error(err)
							}
						}
					}
					if fault == "port 80 of a different app" && f.asked > 0 {
						t.Error("the run asked the authority without a proof of port 80")
					}
					return
				}
				if want := map[bool]string{true: "proven"}[x.is == Production]; s.Default != want {
					t.Errorf("the default access is %q", s.Default)
				}
				if x.is == Renewal {
					if hook := f.open.env()["WEBHOOK_URL"]; hook != "https://"+issuerIP+":14001/"+hookSecret {
						t.Errorf("the webhook is %q", hook)
					}
					if strings.Contains(strings.Join(f.Calls, "\n"), hookSecret) {
						t.Error("a command has the path of the webhook")
					}
					delete(f.open.env(), "WEBHOOK_URL")
				}
				want := maps.Clone(x.env) // The account gives the value of the secret to the container.
				want["POSTGRES_PASSWORD"] = f.open.Secrets["SECRET_POSTGRES_PASSWORD"]
				if !maps.Equal(f.open.env(), want) || want["POSTGRES_PASSWORD"] == "" || f.open.ports != x.ports {
					t.Errorf("the app has %v and %s", slices.Sorted(maps.Keys(f.open.env())), f.open.ports)
				}
				times := 0
				for _, p := range s.Passed {
					if p.Facts[firstCertificate] != "" {
						times++
					}
				}
				if want := map[bool]int{true: 0, false: 1}[x.is == NoPort80]; times != want || (f.issued > 0) != (want == 1) {
					t.Errorf("%d steps have the time to the first certificate", times)
				}
			})
		}
	}
}

// TestACMEStop ends the run at different moments. The cleanup must always finish.
func TestACMEStop(t *testing.T) {
	for _, is := range slices.Sorted(maps.Keys(notProvenACME)) {
		if is == Long { // Its app stays: TestLongContinues.
			continue
		}
		moments := []string{"bunny apps deploy", "first look", "bunny apps console"}
		if is == Renewal {
			moments = append(moments, "# Deploy the app with its endpoint", "# Start the authority", "# The certificate renews", "# The authority stops", "# The authority comes back")
		}
		for _, at := range moments {
			t.Run(string(is)+"/"+at, func(t *testing.T) {
				t.Parallel()
				f, d := newACME(t, is, "")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if at == "first look" {
					f.atLook = cancel
				}
				d.Log = func(line string) {
					if strings.HasPrefix(line, at) {
						cancel()
					}
				}
				s, err := d.Run(ctx, root(t), spec(t))
				if err == nil || ctx.Err() == nil || s.Result != Fail || s.Cleanup != "complete" {
					t.Fatalf("%+v %v", s, err)
				}
				clean(t, f.fake, d)
				gone(t, d, s)
			})
		}
	}
}

// TestDefaultPartial shows that only a login from a different public address proves that everybody
// can connect.
func TestDefaultPartial(t *testing.T) {
	for name, x := range map[string]struct {
		source  string
		change  func(*witness.Answer)
		minutes int
		missing string
	}{
		"no second computer": {second, nil, 0, "a second computer"},
		"the same address":   {first, nil, 10, "the address of the first one"},
		"private address":    {"10.0.0.1", nil, 10, "no proof of a login"},
		"no login":           {second, func(a *witness.Answer) { a.Login, a.Client = WrongPassword, "" }, 10, "no proof of a login"},
		"not reachable":      {second, func(a *witness.Answer) { a.Encrypted = Unreachable }, 10, "no proof of a login"},
		"other request":      {second, func(a *witness.Answer) { a.Nonce = "x" }, 10, "not for this request"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, d := newACME(t, Production, "")
			helper(t, f.fake, d, x.source, x.change)
			c := spec(t)
			c.Witness = x.minutes
			s, err := d.Run(t.Context(), root(t), c)
			if err != nil || s.Result != Partial || s.Default != "not-proven" || len(s.Passed) != 8 || !strings.Contains(strings.Join(s.Missing, "\n"), x.missing) {
				t.Fatalf("%+v %v", s, err)
			}
			clean(t, f.fake, d)
			gone(t, d, s)
		})
	}
	// The second computer has only this proof against a server that accepts it without TLS.
	d, now := &Driver{spec: Spec{Allow: first}}, time.Now()
	a := witness.Answer{At: now, Encrypted: AsksPassword, Plain: AsksPassword, Login: LoggedIn, Seen: witness.SeenPublic}
	if err := d.judgeDefault(a, witness.Request{}, now, now); !isFatal(err) {
		t.Error(err)
	}
}

// TestStagingFirst gives the evidence of a real run with staging to production. Without this
// proof, production starts nothing.
func TestStagingFirst(t *testing.T) {
	good := spec(t)
	_, d := newACME(t, Staging, "")
	if _, err := d.Run(t.Context(), root(t), good); err != nil {
		t.Fatal(err)
	}
	good.Staging = filepath.Join(d.Dir, ACMEResultFile)
	if err := good.staged(simulated); err != nil {
		t.Error(err)
	}
	none := good
	none.Staging = ""
	for want, s := range map[string]Spec{
		"needs the result": none,
		"stay apart":       staged(t, good, func(c *Summary) { c.Class = base.ClassPlatform }),
		"did not pass":     staged(t, good, func(c *Summary) { c.Result = Fail }),
		"staging did not":  staged(t, good, func(c *Summary) { c.Case = Domain }),
		"complete cleanup": staged(t, good, func(c *Summary) { c.Ledger.Closed = false }),
		"different image":  staged(t, good, func(c *Summary) { c.Image += "0" }),
		"image, registry":  staged(t, good, func(c *Summary) { c.Ledger.Config.Registry = "1" }),
	} {
		f, d := newACME(t, Production, "")
		if _, err := d.Run(t.Context(), root(t), s); err == nil || !strings.Contains(err.Error(), want) || len(f.Calls) > 0 {
			t.Errorf("%s: %v and %q", want, err, f.Calls)
		}
	}
}

// TestWitnessKey shows that production starts nothing if it cannot seal the password.
func TestWitnessKey(t *testing.T) {
	for _, key := range []string{"", "x", witnessKey[2:]} {
		f, d := newACME(t, Production, "")
		s := spec(t)
		s.WitnessKey = key
		if _, err := d.Run(t.Context(), root(t), s); err == nil || !strings.Contains(err.Error(), "witness_key") || len(f.Calls) > 0 {
			t.Errorf("%q: %v and %q", key, err, f.Calls)
		}
	}
}

func TestUnknownCase(t *testing.T) {
	f, d := newACME(t, "other", "")
	if _, err := d.Run(t.Context(), root(t), spec(t)); err == nil || len(f.Calls) > 0 {
		t.Errorf("got %v and %q", err, f.Calls)
	}
}
