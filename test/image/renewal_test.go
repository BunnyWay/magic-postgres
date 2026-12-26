package image

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/acme"
	"github.com/BunnyWay/magic-postgres/test/docker"
)

const (
	// The platform gives these addresses to the app of a test. Nobody connects to
	// them.
	firstAddress, secondAddress = "9.9.9.9", "8.8.8.8"

	trustFile = "/trust.pem"
	// notVerified is the error of a client that checks the server.
	notVerified = "certificate verify failed"
	// longestSpread is the random time before the first request.
	longestSpread = 30 * time.Second
	// shortLife is long enough for the steps between two renewals.
	shortLife, longLife = 40 * time.Second, 160 * time.Hour
)

// site is a database that gets its certificate from an authority.
type site struct {
	*internet
	authority *acme.Server
	// d is the container of now, and name is what a client writes as the host.
	d    *Database
	name string
	// lost makes the next checks fail after a look at port 80. seen tells that the
	// port was open.
	lost, seen atomic.Bool
}

func newSite(t *testing.T, life time.Duration) *site {
	t.Helper()
	docker.Need(t)
	s := &site{internet: newInternet(t)}
	var err error
	if s.authority, err = acme.Start(life, s.reach); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.authority.Close)
	s.allowed.Put("/tmp/root.crt", string(s.authority.Root), "postgres")
	return s
}

func (s *site) reach() (string, error) {
	address, err := s.d.AddressOf("80")
	if err == nil && s.lost.Load() {
		if r, err := http.Get("http://" + address); err == nil {
			r.Body.Close()
			s.seen.Store(true)
		}
		return "", errors.New("the address leads to nobody")
	}
	return address, err
}

// start runs the image as the platform does: with a public address that has both
// ports. The only other setting is the authority of the test. "more" replaces
// settings.
func (s *site) start(volume, address string, more ...string) {
	s.t.Helper()
	s.name = address
	s.d = Run(s.t, Options{Volume: volume, Ports: []string{"80"}, Files: map[string][]byte{trustFile: s.authority.Trust},
		Env: with(with(normal, "ALLOWED_IPS", s.list(), "SSL_CERT_FILE", trustFile, "ACME_DIRECTORY", s.authority.Directory,
			"BUNNYNET_MC_HOSTIP", "5.5.5.5", "BUNNYNET_MC_PUBLIC_ENDPOINTS", address+":5432,"+address+":80"), more...)})
	s.Join(s.d.Container, serverHost)
	waitForLog(s.t, s.d, "INFO MP201")
}

// verified connects with a full check of the name and of the authority.
func (s *site) verified(when string) {
	s.t.Helper()
	out, err := s.named(s.host(), "sslmode=verify-full&sslrootcert=/tmp/root.crt")
	works(s.t, when, out, err)
	out, err = from(s.other, s.d, s.host(), Password, "sslmode=require")
	fails(s.t, when+", from another computer", noRule, out, err)
}

func (s *site) named(host, options string) (string, error) {
	return from(s.allowed, s.d, s.name, Password, options+"&hostaddr="+url.QueryEscape(host))
}

// unverified shows who can connect while there is no valid certificate: the list
// with TLS, but not with a check of the server, and nobody else.
func (s *site) unverified(when string) {
	s.t.Helper()
	out, err := from(s.allowed, s.d, s.host(), Password, "sslmode=require")
	works(s.t, when, out, err)
	out, err = from(s.allowed, s.d, s.host(), Password, "sslmode=disable")
	fails(s.t, when+" without TLS", noTLS, out, err)
	out, err = s.named(s.host(), "sslmode=verify-full&sslrootcert=/tmp/root.crt")
	fails(s.t, when+" with a check of the server", notVerified, out, err)
	out, err = from(s.other, s.d, s.host(), Password, "sslmode=require")
	fails(s.t, when+" from another computer", noRule, out, err)
	if err := inPod(s.d, Password, "sslmode=require"); err != nil {
		s.t.Errorf("%s, in the pod: %v", when, err)
	}
}

// shown is the fingerprint of the certificate that a client outside gets.
func (s *site) shown() string {
	s.t.Helper()
	got, err := s.allowed.Exec("sh", "-c", `openssl s_client -starttls postgres -connect "$1" </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256`,
		"sh", net.JoinHostPort(s.host(), "5432"))
	if err != nil {
		s.t.Errorf("a client gets %q %v", got, err)
	}
	_, print, _ := strings.Cut(got, "=")
	return print
}

// noDoor shows that nothing listens on port 80.
func (s *site) noDoor(when string) {
	s.t.Helper()
	if _, err := s.allowed.Exec("bash", "-c", `exec 3<>"/dev/tcp/$0/80"`, s.host()); err == nil {
		s.t.Errorf("%s: port 80 is open", when)
	}
}

// quiet shows that no secret and no address of the authority is in the log.
func (s *site) quiet() {
	s.t.Helper()
	log := s.d.Logs()
	for _, text := range []string{s.authority.Directory, "PRIVATE KEY", "acme-challenge", Password} {
		if strings.Contains(log, text) {
			s.t.Errorf("%q is in the log", text)
		}
	}
}

// TestCertificateOfAnAuthority follows one database: the self-signed certificate,
// the first one of the authority, a renewal, the end of the last one, and a
// restart after it. The list can connect all the time, and nobody else.
func TestCertificateOfAnAuthority(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := newSite(t, shortLife)
	release := s.authority.Hold()
	s.start(docker.Volume(t), firstAddress)
	d := s.d
	contains(t, waitForLog(t, d, "INFO MP611"), "- TLS: self-signed", "INFO MP605", "clients refuse the connection until a new certificate arrives")
	s.unverified("before the certificate")
	s.noDoor("before the certificate")
	for _, wrong := range []string{"BEGIN CERTIFICATE", "INFO MP608", "WARNING MP103", "WARNING MP606"} {
		if strings.Contains(d.Logs(), wrong) {
			t.Errorf("the log has %q before the certificate", wrong)
		}
	}
	started := d.Query("select pg_postmaster_start_time()::text")
	session, err := pgx.Connect(t.Context(), d.Inside()+"?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(t.Context())

	release()
	waitFor(t, d, "INFO MP608", 1, longestSpread+20*time.Second)
	log := d.Logs()
	contains(t, log, "sslmode=verify-full", "sslrootcert=system")
	first := loggedFingerprint(t, log)
	s.verified("first")
	s.noDoor("after the certificate")
	if s.authority.Orders() != 1 || s.authority.Checks() == 0 {
		t.Errorf("%d orders, %d checks", s.authority.Orders(), s.authority.Checks())
	}

	waitFor(t, d, "INFO MP608", 2, shortLife)
	second := loggedFingerprint(t, d.Logs())
	if second == first {
		t.Error("the renewal has the same certificate")
	}
	s.verified("second")
	s.noDoor("after the renewal")
	if got := s.shown(); got != second {
		t.Errorf("a client gets %s", got)
	}
	noKey(t, d)
	data := d.Query("show data_directory")
	if out, err := d.ExecRoot("sh", "-c", `stat -c '%a %U:%G' "$1" && stat -c '%a %U:%G' "$1"/account-*`, "sh", data+".acme"); err != nil || out != "700 root:root\n600 root:root" {
		t.Errorf("the permissions of the account are %q %v", out, err)
	}

	s.authority.Down(true)
	waitFor(t, d, "WARNING MP612", 1, shortLife)
	for end := time.Now().Add(shortLife); ; time.Sleep(time.Second) {
		if _, err := s.named(s.host(), "sslmode=verify-full&sslrootcert=/tmp/root.crt"); err != nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the certificate does not end")
		}
	}
	s.unverified("after the end")
	s.noDoor("after the end")
	if n := strings.Count(d.Logs(), "WARNING MP612"); n != 1 {
		t.Errorf("%d failures in the log", n)
	}

	var one int
	if err := session.QueryRow(t.Context(), "select 1").Scan(&one); err != nil {
		t.Errorf("a connection did not survive: %v", err)
	}
	if got := d.Query("select pg_postmaster_start_time()::text"); got != started {
		t.Error("Postgres started again")
	}

	d.Stop()
	d.Restart()
	waitFor(t, d, "INFO MP605", 2, time.Minute)
	contains(t, d.Logs(), "- The certificate of the authority ended at ")
	s.unverified("after a restart")
	if got := s.shown(); got != second {
		t.Errorf("after a restart, a client gets %s", got)
	}
	if strings.Contains(d.Logs(), "MP606") {
		t.Error("the image closed the access")
	}
	s.quiet()
	StandardCheck(t, d, nil)
}

// TestPauseSurvivesACrash shows that a container that starts again and again
// does not ask the authority each time. Then the platform gives a new address.
func TestPauseSurvivesACrash(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := newSite(t, longLife)
	s.lost.Store(true)
	volume := docker.Volume(t)
	s.start(volume, firstAddress)
	waitFor(t, s.d, "WARNING MP612", 1, longestSpread+20*time.Second)
	contains(t, s.d.Logs(), "cannot connect to port 80 of the app. Public port 80 must lead to port 80 of this container.")
	s.noDoor("after a failed request")
	if !s.seen.Load() || s.authority.Checks() != 1 {
		t.Errorf("port 80 was open: %v, %d checks", s.seen.Load(), s.authority.Checks())
	}
	s.lost.Store(false)
	calls := s.authority.Calls()
	s.d.Kill()
	s.d.Restart()
	waitFor(t, s.d, "INFO MP611", 2, 30*time.Second)
	time.Sleep(longestSpread + 3*time.Second)
	if now := s.authority.Calls(); now != calls {
		t.Errorf("%d new requests after the crash", now-calls)
	}
	s.unverified("after the crash")
	s.quiet()
	s.d.Stop()

	// The authority counts for each address, so a new one has no pause.
	s.start(volume, secondAddress)
	waitFor(t, s.d, "INFO MP608", 1, longestSpread+20*time.Second)
	s.verified("with the new address")
	s.d.Stop()

	// The certificate and the account are on the volume.
	orders := s.authority.Orders()
	s.start(volume, secondAddress)
	waitFor(t, s.d, "INFO MP605", 1, 20*time.Second)
	s.verified("after a restart")
	if s.authority.Orders() != orders || s.authority.Accounts() != 1 {
		t.Errorf("%d new orders, %d accounts", s.authority.Orders()-orders, s.authority.Accounts())
	}
}

// TestCertificateWithoutTheList has no ALLOWED_IPS: first with no other setting,
// then with a domain. The certificate arrives, and nobody
// outside can connect.
func TestCertificateWithoutTheList(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := newSite(t, longLife)
	volume := docker.Volume(t)
	for host, more := range map[string][]string{
		firstAddress:     nil,
		"db.example.com": {"TLS_DOMAIN", "db.example.com"},
	} {
		s.start(volume, firstAddress, append(more, "ALLOWED_IPS", "")...)
		contains(t, s.d.Logs(), "- TLS: only inside the app")
		waitFor(t, s.d, "INFO MP608", 1, longestSpread+20*time.Second)
		contains(t, s.d.Logs(), "ALLOWED_IPS is not set")
		s.closed(s.d)
		s.noDoor("after the certificate")
		s.d.Put("/tmp/root.crt", string(s.authority.Root), "postgres")
		out, err := from(s.d.Container, s.d, host, Password, "hostaddr=127.0.0.1&sslmode=verify-full&sslrootcert=/tmp/root.crt")
		works(t, "in the pod, "+host, out, err)
		if err := inPod(s.d, Password, "sslmode=disable"); err != nil {
			t.Errorf("in the pod without TLS: %v", err)
		}
		s.quiet()
		s.d.Stop()
	}
}

// TestNoVolumeForTheCertificate shows that nothing asks an authority if the
// answer cannot stay. The access is the same as without an authority.
func TestNoVolumeForTheCertificate(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := newSite(t, longLife)
	s.start("", firstAddress)
	log := waitForLog(t, s.d, "INFO MP605")
	contains(t, log, "WARNING MP614", "the volume cannot keep the certificate", "- TLS: self-signed")
	s.unverified("without a volume")
	s.noDoor("without a volume")
	time.Sleep(longestSpread + 3*time.Second)
	s.unverified("later")
	if s.authority.Calls() != 0 || strings.Contains(s.d.Logs(), "MP606") {
		t.Error("somebody asked the authority, or closed the access")
	}
}

// TestNoPort80 removes port 80 after the first certificate. Postgres then uses the
// self-signed one, and a client can check it with the steps in the log. With port
// 80 again, the certificate on the volume is back.
func TestNoPort80(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := newSite(t, longLife)
	volume := docker.Volume(t)
	s.start(volume, firstAddress)
	waitFor(t, s.d, "INFO MP608", 1, longestSpread+20*time.Second)
	stored, calls := s.shown(), s.authority.Calls()
	s.d.Stop()

	only := []string{"BUNNYNET_MC_PUBLIC_ENDPOINTS", firstAddress + ":5432"}
	s.start(volume, firstAddress, only...)
	log := waitForLog(t, s.d, "INFO MP605")
	contains(t, log, "WARNING MP614", "Add port 80 to the Anycast endpoint", "- TLS: self-signed", "`sslmode=verify-ca` and `sslrootcert=server.crt`")
	if strings.Contains(log, "certificate arrives") || strings.Contains(log, "MP611") {
		t.Errorf("the customer waits for nothing:\n%s", log)
	}
	if _, err := s.d.ExecRoot("test", "-s", s.d.Query("show data_directory")+".tls/issued.pem"); err != nil {
		t.Errorf("the volume has no certificate of the authority: %v", err)
	}
	if got := s.shown(); got == stored || got != loggedFingerprint(t, log) {
		t.Errorf("a client gets %s", got)
	}
	s.allowed.Put("/tmp/server.crt", loggedCertificate(log), "postgres")
	out, err := s.named(s.host(), "sslmode=verify-ca&sslrootcert=/tmp/server.crt")
	works(t, "with a copy of the certificate", out, err)
	s.unverified("without port 80")
	s.noDoor("without port 80")
	s.d.Stop()

	// The app in the pod can need TLS, also without the list.
	s.start(volume, firstAddress, append(only, "ALLOWED_IPS", "")...)
	contains(t, s.d.Logs(), "WARNING MP614", "- TLS: only inside the app")
	s.closed(s.d)
	if err := inPod(s.d, Password, "sslmode=require"); err != nil {
		t.Errorf("in the pod: %v", err)
	}
	s.d.Stop()

	s.start(volume, firstAddress)
	waitForLog(t, s.d, "INFO MP605")
	s.verified("with port 80 again")
	if got := s.shown(); got != stored || s.authority.Calls() != calls {
		t.Errorf("a client gets %s, after %d new requests", got, s.authority.Calls()-calls)
	}
}

// TestWebAppInTheSamePod has a web app with the public ports 80 and 443. The image
// leaves port 80 of the pod to it, and asks nobody. The access is the same as
// without a public address: with the list, and without it.
func TestWebAppInTheSamePod(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	for name, list := range map[string]bool{"with the list": true, "without the list": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			webApp(t, list)
		})
	}
}

func webApp(t *testing.T, list bool) {
	s := newSite(t, longLife)
	access := func(when string) {
		t.Helper()
		if list {
			contains(t, waitForLog(t, s.d, "INFO MP605"), "- TLS: self-signed")
			s.unverified(when)
			return
		}
		contains(t, s.d.Logs(), "- TLS: none")
		s.closed(s.d)
		if err := inPod(s.d, Password, "sslmode=disable"); err != nil {
			t.Errorf("%s, in the pod: %v", when, err)
		}
	}
	for _, endpoints := range []string{"", firstAddress + ":80," + firstAddress + ":443"} {
		more := []string{"BUNNYNET_MC_PUBLIC_ENDPOINTS", endpoints}
		if !list {
			more = append(more, "ALLOWED_IPS", "")
		}
		if s.d != nil {
			s.d.Stop()
		}
		s.start(docker.Volume(t), firstAddress, more...)
		access("with the endpoints " + strconv.Quote(endpoints))
	}
	// It ends with 0 as soon as something listens on port 80 of the pod.
	const watch = `for i in $(seq "$0"); do
		cat /proc/net/tcp /proc/net/tcp6 | grep -Eq ': [0-9A-F]+:0050 [0-9A-F]+:0000 0A ' && exit 0
		sleep 0.1
	done; exit 3`
	tenths := strconv.Itoa(int((longestSpread + 3*time.Second) / (100 * time.Millisecond)))
	if out, err := s.d.Exec("sh", "-c", watch, tenths); err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Errorf("the image took port 80, or the look at it failed: %q %v", out, err)
	}
	if s.authority.Calls() != 0 {
		t.Error("somebody asked the authority")
	}
	if _, err := s.d.ExecRoot("sh", "-c", `perl -MIO::Socket::INET -e '
		my $s = IO::Socket::INET->new(LocalPort => 80, Listen => 5) or die $!;
		while (my $c = $s->accept) { print $c "web app\n"; close $c }' >/dev/null 2>&1 &`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.d.Exec("sh", "-c", watch, "50"); err != nil {
		t.Errorf("the web app cannot open port 80: %v", err)
	}
	if out, err := s.allowed.Exec("bash", "-c", `exec 3<>"/dev/tcp/$0/80"; cat <&3`, s.host()); err != nil || out != "web app" {
		t.Errorf("port 80 answers %q %v", out, err)
	}
	access("with a web app")
}

// TestPrivateDomain has a domain that no authority accepts. Postgres starts, on a
// local computer and on the platform, and the list can connect.
func TestPrivateDomain(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := newSite(t, longLife)
	for _, c := range []struct{ endpoints, says string }{
		{"", "WARNING MP103"},
		{firstAddress + ":5432," + firstAddress + ":80", "the domain exists only in a private network"},
	} {
		s.start(docker.Volume(t), firstAddress, "TLS_DOMAIN", "db.local", "BUNNYNET_MC_PUBLIC_ENDPOINTS", c.endpoints)
		contains(t, waitForLog(t, s.d, "INFO MP605"), c.says, "- TLS: self-signed", "`sslmode=verify-ca`")
		s.unverified(c.says)
		s.noDoor(c.says)
		s.d.Stop()
	}
	if s.authority.Calls() != 0 {
		t.Error("somebody asked the authority")
	}
}

// TestOwnCertificateFirst has a certificate of the customer, and all that the
// automatic one needs: also an older one of the authority on the volume.
func TestOwnCertificateFirst(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	for _, before := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty volume", true: "after an automatic certificate"}[before], func(t *testing.T) {
			t.Parallel()
			s := newSite(t, longLife)
			volume := docker.Volume(t)
			if before {
				s.start(volume, firstAddress)
				waitFor(t, s.d, "INFO MP608", 1, longestSpread+20*time.Second)
				s.d.Stop()
			}
			a := newAuthority(t)
			own := a.valid(s.internet)
			s.allowed.Put("/tmp/ca.crt", a.pem, "postgres")
			// ACME_DIRECTORY is not possible together with a certificate. A request
			// would go to the production directory, and give MP612 here.
			s.start(volume, firstAddress, "ACME_DIRECTORY", "", "TLS_CERTIFICATE", own.pem, "TLS_KEY", own.key)
			contains(t, waitForLog(t, s.d, "INFO MP605"), "- TLS: own authority", own.fingerprint())
			for _, when := range []string{"at the start", "after the time of the first request"} {
				s.shows(s.d, own)
				out, err := from(s.allowed, s.d, s.host(), Password, "sslmode=verify-full&sslrootcert=/tmp/ca.crt")
				works(t, when, out, err)
				s.noDoor(when)
				if when == "at the start" {
					time.Sleep(longestSpread + 3*time.Second)
				}
			}
			for _, wrong := range []string{"MP608", "MP611", "MP612", "MP614"} {
				if strings.Contains(s.d.Logs(), wrong) {
					t.Errorf("the log has %s", wrong)
				}
			}
			if !before {
				if _, err := s.d.ExecRoot("test", "!", "-e", s.d.Query("show data_directory")+".acme"); err != nil {
					t.Errorf("the image made an account for an authority: %v", err)
				}
			}
		})
	}
}

// TestNoRealAuthority has no setting at all for the certificate. The image then
// asks Let's Encrypt, but no container of a test can reach it.
func TestNoRealAuthority(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := newSite(t, longLife)
	s.start(docker.Volume(t), firstAddress, "ACME_DIRECTORY", "", "SSL_CERT_FILE", "")
	waitFor(t, s.d, "WARNING MP612", 1, longestSpread+20*time.Second)
	contains(t, s.d.Logs(), "there is no safe connection to it")
	for _, name := range []string{"acme-v02.api.letsencrypt.org", "acme-staging-v02.api.letsencrypt.org"} {
		if out, err := s.d.Exec("sh", "-c", `getent ahosts "$0" | cut -d' ' -f1 | sort -u`, name); err != nil || out != "127.0.0.1" {
			t.Errorf("%s leads to %q %v", name, out, err)
		}
	}
	s.unverified("without an authority")
}
