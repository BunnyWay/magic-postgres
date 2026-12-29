package image

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
)

// The web server binds port 80 before the first start. It keeps the socket
// while the supervisor stops PostgreSQL and starts it again.
const sharedPort = `
perl -MIO::Socket::INET -e '
	my $s = IO::Socket::INET->new(LocalPort => 80, Listen => 5) or die $!;
	open(my $ready, ">", "/tmp/ready") or die $!;
	while (my $c = $s->accept) {
		while (<$c>) { last if /^\r?$/ }
		print $c "HTTP/1.0 200 OK\r\n\r\nweb app";
		close $c;
	}' &
until test -e /tmp/ready; do kill -0 $!; sleep 0.1; done
magic-postgres postgres &
echo $! >/tmp/supervisor
wait "$!"
exec magic-postgres postgres`

func TestWebServerKeepsPort80(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	for _, source := range []string{"self-signed", "supplied"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			s := newSite(t, longLife)
			o := s.options(docker.Volume(t), firstAddress, "TLS_AUTO_CERTIFICATE", "off", "ALLOWED_IPS", "")
			o.Entrypoint, o.Args = "tini", []string{"--", "bash", "-ec", sharedPort}
			var own certificate
			if source == "supplied" {
				a := newAuthority(t)
				own = a.valid(s.internet)
				s.allowed.Put("/tmp/ca.crt", a.pem, "postgres")
				o.Env["TLS_CERTIFICATE_FILE"], o.Env["TLS_KEY_FILE"] = "/cert", "/key"
				o.Files["/cert"], o.Files["/key"] = []byte(own.pem), []byte(own.key)
			}
			s.run(o)
			d := s.d
			for start := 1; start <= 2; start++ {
				if start == 2 {
					root(t, d, `kill -TERM "$(cat /tmp/supervisor)"`)
				}
				waitFor(t, d, "INFO MP605", start, time.Minute)
				s.checkWeb()
				log := d.Logs()
				if strings.Count(log, "INFO MP615") != start {
					t.Fatal("each start must report that automatic certificates are off")
				}
				s.everybody(d)
				if source == "supplied" {
					s.shows(d, own)
					out, err := from(s.allowed, d, s.host(), Password, "sslmode=verify-full&sslrootcert=/tmp/ca.crt")
					works(t, source, out, err)
				} else {
					contains(t, log, "- TLS: self-signed")
					s.allowed.Put("/tmp/server.crt", loggedCertificate(log), "postgres")
					out, err := from(s.allowed, d, s.host(), Password, "sslmode=verify-ca&sslrootcert=/tmp/server.crt")
					works(t, source, out, err)
				}
				time.Sleep(longestSpread + 3*time.Second)
				s.checkWeb()
				root(t, d, `test ! -e "$PGDATA.acme"`)
				if s.authority.Calls() != 0 || strings.Contains(d.Logs(), "MP612") {
					t.Fatal("the image attempts issuance")
				}
			}
			s.quiet()
			StandardCheck(t, d, nil)
		})
	}
}

func (s *site) checkWeb() {
	s.t.Helper()
	address, err := s.d.AddressOf("80")
	if err != nil {
		s.t.Fatal(err)
	}
	r, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + address)
	if err != nil {
		s.t.Fatal(err)
	}
	defer r.Body.Close()
	if body, err := io.ReadAll(r.Body); err != nil || r.StatusCode != http.StatusOK || string(body) != "web app" {
		s.t.Fatalf("port 80 gives %s, %q, %v", r.Status, body, err)
	}
}

// TestCertificateAfterAnUpdate starts with a certificate and data from v2.
// The first start with the new image can keep issuance on or turn it off.
func TestCertificateAfterAnUpdate(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	for _, mode := range []string{"default", "off"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			s := newSite(t, 2*shortLife)
			volume := docker.Volume(t)
			o := s.options(volume, firstAddress)
			o.Image = "bunnyway/magic-postgres:19.0-v2"
			s.run(o)
			s.d.Query("create table kept as select 7 as n")
			waitFor(t, s.d, "INFO MP608", 1, longestSpread+20*time.Second)
			first := s.shown()
			s.verified("before the update")
			s.d.Stop()

			start := func(more ...string) {
				t.Helper()
				s.start(volume, firstAddress, more...)
				if s.d.Query("select n from kept") != "7" {
					t.Fatal("the update loses data")
				}
			}
			if mode == "off" {
				calls := s.authority.Calls()
				start("TLS_AUTO_CERTIFICATE", "off")
				log := waitForLog(t, s.d, "INFO MP605")
				contains(t, log, "INFO MP615", "- TLS: self-signed")
				if got := s.shown(); got == first || got != loggedFingerprint(t, log) {
					t.Fatalf("the client gets %s", got)
				}
				s.unverified("with automatic certificates off")
				s.d.Stop()
				if s.authority.Calls() != calls || strings.Contains(s.d.Logs(), "MP612") {
					t.Fatal("the image attempts issuance")
				}
			}
			start()
			if got := s.shown(); got != first {
				t.Fatalf("the certificate changes before renewal to %s", got)
			}
			s.verified("with the stored certificate")
			waitFor(t, s.d, "INFO MP608", 1, 2*shortLife)
			s.verified("after renewal")
			if s.shown() == first || s.authority.Accounts() != 1 {
				t.Error("the certificate stays or the account changes")
			}
			StandardCheck(t, s.d, nil)
		})
	}
}
