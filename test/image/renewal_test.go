package image

import (
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/acme"
	"github.com/BunnyWay/magic-postgres/test/docker"
)

const (
	publicName = "db.example.com"
	trustFile  = "/trust.pem"
	// notVerified is the error of a client that checks the server.
	notVerified = "certificate verify failed"
	// longestSpread is the random time before the first request.
	longestSpread = 30 * time.Second
)

// site is a database that gets its certificate from an authority.
type site struct {
	*internet
	authority *acme.Server
	// d is the container of now.
	d *Database
}

func newSite(t *testing.T) *site {
	t.Helper()
	docker.Need(t)
	s := &site{internet: newInternet(t)}
	var err error
	if s.authority, err = acme.Start(publicName, func() (string, error) { return s.d.AddressOf("80") }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.authority.Close)
	s.allowed.Put("/tmp/root.crt", string(s.authority.Root), "postgres")
	return s
}

// start runs the image with all settings that the certificate needs.
func (s *site) start(volume, profile string) {
	s.t.Helper()
	s.d = Run(s.t, Options{Volume: volume, Ports: []string{"80"}, Files: map[string][]byte{trustFile: s.authority.Trust},
		Env: with(normal, "ALLOWED_IPS", s.list(), "TLS_DOMAIN", publicName, "SSL_CERT_FILE", trustFile,
			"ACME_DIRECTORY", s.authority.Directory, "ACME_ACCEPT_TERMS", "yes", "ACME_LISTEN", "0.0.0.0:80", "ACME_PROFILE", profile)})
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
	return from(s.allowed, s.d, publicName, Password, options+"&hostaddr="+url.QueryEscape(host))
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
	s := newSite(t)
	release := s.authority.Hold()
	s.start(docker.Volume(t), acme.Short)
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

	waitFor(t, d, "INFO MP608", 2, acme.ShortLife)
	second := loggedFingerprint(t, d.Logs())
	if second == first {
		t.Error("the renewal has the same certificate")
	}
	s.verified("second")
	if got := s.shown(); got != second {
		t.Errorf("a client gets %s", got)
	}
	noKey(t, d)
	data := d.Query("show data_directory")
	if out, err := d.ExecRoot("sh", "-c", `stat -c '%a %U:%G' "$1" && stat -c '%a %U:%G' "$1"/account-*`, "sh", data+".acme"); err != nil || out != "700 root:root\n600 root:root" {
		t.Errorf("the permissions of the account are %q %v", out, err)
	}

	s.authority.Down(true)
	waitFor(t, d, "WARNING MP612", 1, acme.ShortLife)
	for end := time.Now().Add(acme.ShortLife); ; time.Sleep(time.Second) {
		if _, err := s.named(s.host(), "sslmode=verify-full&sslrootcert=/tmp/root.crt"); err != nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the certificate does not end")
		}
	}
	s.unverified("after the end")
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
// does not ask the authority each time.
func TestPauseSurvivesACrash(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := newSite(t)
	s.authority.Down(true)
	volume := docker.Volume(t)
	s.start(volume, acme.Short)
	waitFor(t, s.d, "WARNING MP612", 1, longestSpread+20*time.Second)
	calls := s.authority.Calls()
	if calls == 0 {
		t.Fatal("nobody asked the authority")
	}
	s.authority.Down(false)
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

	// The administrator corrected a setting, so the pause is over.
	s.start(volume, acme.Long)
	waitFor(t, s.d, "INFO MP608", 1, longestSpread+20*time.Second)
	s.verified("after the correction")
	s.d.Stop()

	// The certificate and the account are on the volume.
	orders := s.authority.Orders()
	s.start(volume, acme.Long)
	waitFor(t, s.d, "INFO MP605", 1, 20*time.Second)
	s.verified("after a restart")
	if s.authority.Orders() != orders || s.authority.Accounts() != 1 {
		t.Errorf("%d new orders, %d accounts", s.authority.Orders()-orders, s.authority.Accounts())
	}
}

// TestNoVolumeForTheCertificate shows that nothing asks an authority if the
// answer cannot stay.
func TestNoVolumeForTheCertificate(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := newSite(t)
	s.start("", acme.Long)
	contains(t, waitForLog(t, s.d, "WARNING MP606"), "the volume cannot keep the certificate")
	s.closed(s.d)
	s.noDoor("without a volume")
	time.Sleep(longestSpread + 3*time.Second)
	if s.authority.Calls() != 0 {
		t.Error("somebody asked the authority")
	}
}
