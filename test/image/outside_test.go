package image

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/docker"
)

// Computers in the network of a test.
const (
	serverHost  = 2
	allowedHost = 10
	otherHost   = 11
)

// internet is a network with a database, an allowed client, and another client.
type internet struct {
	*docker.Network
	t              *testing.T
	allowed, other *docker.Container
	// server is the number of the database in the network.
	server int
}

func newInternet(t *testing.T) *internet {
	t.Helper()
	image, _ := build(t)
	n := docker.NewNetwork(t)
	return &internet{Network: n, t: t, allowed: n.Client(image, allowedHost), other: n.Client(image, otherHost), server: serverHost}
}

// list is the setting for the allowed client.
func (n *internet) list() string { return n.Four(allowedHost) }

// host is the address of the database.
func (n *internet) host() string { return n.Four(n.server) }

// from connects with the real client of Postgres. The answer has its error.
func from(c *docker.Container, d *Database, host, password, options string) (string, error) {
	u := url.URL{Scheme: "postgres", User: url.User(d.User), Host: net.JoinHostPort(host, "5432"), Path: "/" + d.Name,
		RawQuery: "connect_timeout=5&" + options}
	if password != "" {
		u.User = url.UserPassword(d.User, password)
	}
	return c.Exec("psql", "-w", "-Atc", "select 'ssl ' || ssl || ' ' || version from pg_stat_ssl where pid = pg_backend_pid()", u.String())
}

func works(t *testing.T, what string, out string, err error) {
	t.Helper()
	if err != nil || !strings.HasPrefix(out, "ssl true TLSv1.") {
		t.Errorf("%s: %q %v", what, out, err)
	}
}

func fails(t *testing.T, what, want string, out string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: %q %v, want %q", what, out, err, want)
	}
}

// Errors of the client.
const (
	noRule      = "no pg_hba.conf entry"
	noTLS       = "no encryption"
	badPassword = "password authentication failed"
	noListener  = "Connection refused"
)

// closed shows that no other computer reaches Postgres at all.
func (n *internet) closed(d *Database) {
	n.t.Helper()
	for _, mode := range []string{"sslmode=disable", "sslmode=require"} {
		out, err := from(n.allowed, d, n.host(), d.Password, mode)
		fails(n.t, mode, noListener, out, err)
	}
	if got := d.Query("show listen_addresses"); got != "localhost" {
		n.t.Errorf("Postgres listens on %q", got)
	}
}

// inPod connects as a second container of the app. For Postgres, a proxy of the
// platform could look the same.
func inPod(d *Database, password, options string) error {
	u, err := url.Parse(d.Inside())
	if err != nil {
		return err
	}
	u.User, u.RawQuery = url.UserPassword(d.User, password), options
	return try(u.String())
}

// certificate is a pair for the tests, with the authority that signed it.
type certificate struct{ pem, key string }

type authority struct {
	t    *testing.T
	key  crypto.Signer
	cert *x509.Certificate
	pem  string
}

func block(kind string, der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
}

func newAuthority(t *testing.T) *authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test authority"},
		NotBefore: time.Now().Add(-240 * time.Hour), NotAfter: time.Now().Add(240 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &authority{t: t, key: key, cert: cert, pem: block("CERTIFICATE", der)}
}

// sign makes a certificate for the server in the network.
func (a *authority) sign(n *internet, begin, end time.Time) certificate {
	a.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		a.t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{Subject: pkix.Name{CommonName: "db"}, NotBefore: begin, NotAfter: end,
		IPAddresses: []net.IP{net.ParseIP(n.Four(serverHost))},
		KeyUsage:    x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, a.cert, key.Public(), a.key)
	if err != nil {
		a.t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		a.t.Fatal(err)
	}
	return certificate{block("CERTIFICATE", der), block("PRIVATE KEY", private)}
}

func (a *authority) valid(n *internet) certificate {
	a.t.Helper()
	return a.sign(n, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
}

func (c certificate) fingerprint() string {
	b, _ := pem.Decode([]byte(c.pem))
	return strings.ReplaceAll(fmt.Sprintf("% X", sha256.Sum256(b.Bytes)), " ", ":")
}

// body is one line inside a PEM text, which no log changes.
func body(text string) string { return strings.Split(text, "\n")[1] }

var fingerprintText = regexp.MustCompile(`SHA-256 fingerprint is ([0-9A-F:]{95})`)

func loggedFingerprint(t *testing.T, log string) string {
	t.Helper()
	found := fingerprintText.FindAllStringSubmatch(log, -1)
	if found == nil {
		t.Fatalf("no fingerprint in:\n%s", log)
	}
	return found[len(found)-1][1]
}

// noKey shows that a key is only where Postgres needs it.
func noKey(t *testing.T, d *Database, keys ...string) {
	t.Helper()
	log := d.Logs()
	if strings.Contains(log, "PRIVATE KEY") {
		t.Error("a private key is in the log")
	}
	d.Query("create table if not exists seen (line text)")
	d.Query("copy seen from program 'env'")
	env := d.Query("select string_agg(line, ' ') from seen")
	data := d.Query("show data_directory")
	// Everything in this folder goes into a backup.
	if out, err := d.ExecRoot("grep", "-rlF", "PRIVATE KEY-----", data); err == nil {
		t.Errorf("a private key is in the database folder: %s", out)
	}
	for _, key := range keys {
		if strings.Contains(log, body(key)) || strings.Contains(env, body(key)) {
			t.Error("the key is in the log, or in the environment of Postgres")
		}
		if out, err := d.ExecRoot("grep", "-rlF", body(key), data); err == nil {
			t.Errorf("the key is in the database folder: %s", out)
		}
	}
	const file = "/run/magic-postgres/tls/server.pem"
	if out, err := d.ExecRoot("stat", "-c", "%a %U:%G", file, "/run/magic-postgres/tls", data+".tls"); err != nil || out != "640 root:postgres\n750 root:postgres\n700 root:root" {
		t.Errorf("the permissions are %q %v", out, err)
	}
}

// TestOutsideNeedsTLSAndPassword opens the database for one computer. It tries
// each way around TLS, the password, and the list.
func TestOutsideNeedsTLSAndPassword(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	d := Start(t, Options{
		Volume: docker.Volume(t),
		Env: with(normal, "ALLOWED_IPS", n.list(), "POSTGRES_HOST_AUTH_METHOD", "trust",
			"POSTGRES_CONFIG", "ssl = off\nssl_sni = on\nssl_cert_file = '/x'\nhba_file = '/open'\nlisten_addresses = 'localhost'"),
		Files: map[string][]byte{"/open": []byte("host all all all trust\n")},
		Args:  []string{"postgres", "-c", "ssl=off", "-c", "hba_file=/open"},
	})
	n.Join(d.Container, serverHost)
	log := waitForLog(t, d, "INFO MP605")
	contains(t, log, "INFO MP201", "- TLS: self-signed", "?sslmode=require", "BEGIN CERTIFICATE", "- Only computers in ALLOWED_IPS can connect")
	if strings.Contains(log, n.Four(allowedHost)) || strings.Contains(log, "MP103") {
		t.Error("the log has the list, or says that it has no effect")
	}

	try := func(when string) {
		t.Helper()
		out, err := from(n.allowed, d, n.host(), Password, "sslmode=require")
		works(t, when+"with TLS", out, err)
		out, err = replication(n.allowed, n.host(), d.User, Password, "require", identify)
		fails(t, when+"replication as administrator", noRule, out, err)
		out, err = from(n.allowed, d, n.host(), Password, "sslmode=disable")
		fails(t, when+"without TLS", noTLS, out, err)
		out, err = from(n.allowed, d, n.host(), "wrong", "sslmode=require")
		fails(t, when+"with a wrong password", badPassword, out, err)
		out, err = from(n.allowed, d, n.host(), "", "sslmode=require")
		fails(t, when+"without a password", "no password supplied", out, err)
		for _, mode := range []string{"sslmode=require", "sslmode=disable"} {
			out, err = from(n.other, d, n.host(), Password, mode)
			fails(t, when+"from another computer, "+mode, noRule, out, err)
		}
		// Here, the other computer comes through a proxy, and looks like the pod.
		if err := inPod(d, Password, "sslmode=require"); err != nil {
			t.Errorf("%sin the pod with TLS: %v", when, err)
		}
		if err := inPod(d, Password, "sslmode=disable"); err == nil || !strings.Contains(err.Error(), noTLS) {
			t.Errorf("%sin the pod without TLS: %v", when, err)
		}
		if err := inPod(d, "wrong", "sslmode=require"); err == nil || !strings.Contains(err.Error(), badPassword) {
			t.Errorf("%sin the pod with a wrong password: %v", when, err)
		}
		for _, host := range []string{"127.0.0.1", "::1"} {
			out, err := from(d.Container, d, host, Password, "sslmode=require")
			works(t, when+host+" with TLS", out, err)
			out, err = from(d.Container, d, host, Password, "sslmode=disable")
			fails(t, when+host+" without TLS", noTLS, out, err)
		}
	}
	try("")
	if out, err := d.Exec("psql", "-Atc", "select 'console'"); err != nil || out != "console" {
		t.Errorf("the console does not work: %q %v", out, err)
	}

	// The administrator cannot turn the protection off by accident.
	d.Query("alter system set ssl = off")
	d.Query("alter system set ssl_sni = on")
	d.Query("select pg_reload_conf()")
	waitForLog(t, d, "received SIGHUP")
	time.Sleep(time.Second)
	try("after a change, ")
	d.Query("alter system reset all")

	// The client follows the instructions in the log.
	n.allowed.Put("/tmp/server.crt", loggedCertificate(log), "postgres")
	n.allowed.Put("/tmp/wrong.crt", newAuthority(t).pem, "postgres")
	out, err := from(n.allowed, d, n.Four(serverHost), Password, "sslmode=verify-ca&sslrootcert=/tmp/server.crt")
	works(t, "with a copy of the certificate", out, err)
	out, err = from(n.allowed, d, n.Four(serverHost), Password, "sslmode=verify-ca&sslrootcert=/tmp/wrong.crt")
	fails(t, "with a copy of a different certificate", "certificate verify failed", out, err)

	noKey(t, d)
	StandardCheck(t, d, nil)
}

// loggedCertificate is the copy that MP605 gives to the customer.
func loggedCertificate(log string) string {
	var pem []string
	for _, line := range strings.Split(log[strings.Index(log, "MP605"):], "\n") {
		line = strings.TrimPrefix(line, "[magic] - ")
		if len(pem) > 0 || strings.HasPrefix(line, "-----BEGIN CERTIFICATE") {
			pem = append(pem, line)
		}
		if strings.HasPrefix(line, "-----END") {
			break
		}
	}
	return strings.Join(pem, "\n") + "\n"
}

// public has the variables of the platform for an app with public ports, for
// example ":5432". Without port 80, nobody asks an authority.
func public(env map[string]string, ports ...string) map[string]string {
	var all []string
	for _, p := range ports {
		all = append(all, firstAddress+p)
	}
	return with(env, "BUNNYNET_MC_HOSTIP", "5.5.5.5", "BUNNYNET_MC_PUBLIC_ENDPOINTS", strings.Join(all, ","))
}

// everybody shows that each computer connects with TLS and the password, and only so.
func (n *internet) everybody(d *Database) {
	n.t.Helper()
	for name, client := range map[string]*docker.Container{"first": n.allowed, "second": n.other} {
		out, err := from(client, d, n.host(), d.Password, "sslmode=require")
		works(n.t, name+" computer with TLS", out, err)
		out, err = from(client, d, n.host(), d.Password, "sslmode=disable")
		fails(n.t, name+" computer without TLS", noTLS, out, err)
		out, err = from(client, d, n.host(), "wrong", "sslmode=require")
		fails(n.t, name+" computer with a wrong password", badPassword, out, err)
	}
	if err := inPod(d, d.Password, "sslmode=require"); err != nil {
		n.t.Errorf("in the pod with TLS: %v", err)
	}
	if err := inPod(d, d.Password, "sslmode=disable"); err == nil || !strings.Contains(err.Error(), noTLS) {
		n.t.Errorf("in the pod without TLS: %v", err)
	}
}

const openToAll = "- ALLOWED_IPS is 0.0.0.0/0, so everybody with the password can connect from outside."

// TestPublicPortOpens has no setting at all, only a public port for Postgres.
func TestPublicPortOpens(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	d := Start(t, Options{Volume: docker.Volume(t), Env: public(map[string]string{}, ":5432")})
	n.Join(d.Container, serverHost)
	contains(t, waitForLog(t, d, "INFO MP605"), "- TLS: self-signed", openToAll, "- To restrict it, set ALLOWED_IPS",
		":"+d.Password+"@localhost:5432/postgres?sslmode=require")
	n.everybody(d)
	StandardCheck(t, d, nil)
}

// TestPublicPortWithAList reads the list from a file. ENV of the image has the
// default at the same time.
func TestPublicPortWithAList(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	d := Start(t, Options{Volume: docker.Volume(t), Env: public(with(normal, "ALLOWED_IPS_FILE", "/list"), ":5432"),
		Files: map[string][]byte{"/list": []byte(n.list() + "\n")}})
	n.Join(d.Container, serverHost)
	log := waitForLog(t, d, "INFO MP605")
	contains(t, log, "- Only computers in ALLOWED_IPS can connect")
	if strings.Contains(log, openToAll) {
		t.Error("the log says that everybody can connect")
	}
	out, err := from(n.allowed, d, n.host(), Password, "sslmode=require")
	works(t, "on the list", out, err)
	out, err = from(n.other, d, n.host(), Password, "sslmode=require")
	fails(t, "not on the list", noRule, out, err)
}

// TestOutsideNeedsAPublicPort shows that the default opens nothing without public
// port 5432, also with a certificate, or if the customer writes the same value.
func TestOutsideNeedsAPublicPort(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	pair := newAuthority(t).valid(n)
	for i, c := range []struct {
		name string
		env  map[string]string
		says string
	}{
		{"own certificate", with(normal, "TLS_CERTIFICATE", pair.pem, "TLS_KEY", pair.key), "WARNING MP609"},
		{"other public port", public(with(normal, "ALLOWED_IPS", "0.0.0.0/0"), ":6432"), "- TLS: none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := Start(t, Options{Volume: docker.Volume(t), Env: c.env})
			n := &internet{Network: n.Network, t: t, allowed: n.allowed, other: n.other, server: 20 + i}
			n.Join(d.Container, n.server)
			log := waitForLog(t, d, "INFO MP201")
			contains(t, log, c.says, "- TLS: none", "The app has no public port 5432, and ALLOWED_IPS has its default.")
			if strings.Contains(log, "MP605") || strings.Contains(log, body(pair.key)) {
				t.Errorf("the database is open, or the key is in the log:\n%s", log)
			}
			n.closed(d)
			if err := inPod(d, Password, "sslmode=disable"); err != nil {
				t.Errorf("in the pod: %v", err)
			}
			if err := inPod(d, Password, "sslmode=require"); err == nil || !strings.Contains(err.Error(), "server refused TLS") {
				t.Errorf("in the pod with TLS: %v", err)
			}
		})
	}
}

// firstVersion is the first public version of the image. Its ALLOWED_IPS was empty.
const firstVersion = "bunnyway/magic-postgres:19.0-v1.rc1"

// TestAccessAfterAnUpdate has a volume of the first version, without settings. The
// app works as before, until it has a public port.
func TestAccessAfterAnUpdate(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	volume := docker.Volume(t)
	old := Start(t, Options{Image: firstVersion, Volume: volume, Env: public(map[string]string{}, ":5432")})
	n.Join(old.Container, serverHost)
	old.Query("create table kept as select 7 as n")
	n.closed(old)
	old.Stop()

	start := func(server int, env map[string]string) *Database {
		t.Helper()
		d := Run(t, Options{Volume: volume, Env: env})
		d.Password = old.Password
		d.Wait()
		n.server = server
		n.Join(d.Container, server)
		if got := d.Query("select n from kept"); got != "7" {
			t.Errorf("the table has %q", got)
		}
		return d
	}
	d := start(serverHost+1, map[string]string{})
	n.closed(d)
	if err := inPod(d, d.Password, "sslmode=disable"); err != nil {
		t.Errorf("in the pod: %v", err)
	}
	d.Stop()

	d = start(serverHost+2, public(map[string]string{}, ":5432"))
	contains(t, waitForLog(t, d, "INFO MP605"), openToAll)
	n.everybody(d)
}

// TestSelfSignedCertificateStays shows that a client can keep its copy of the
// certificate when the container changes.
func TestSelfSignedCertificateStays(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	// Without a public port of the platform, 0.0.0.0/0 opens nothing. This list
	// permits the same addresses.
	open := with(normal, "ALLOWED_IPS", "0.0.0.0/1, 128.0.0.0/1")
	first := Start(t, Options{Volume: volume, Env: open})
	print := loggedFingerprint(t, waitForLog(t, first, "INFO MP605"))
	if err := try(first.Outside() + "?sslmode=require"); err != nil {
		t.Errorf("the published port of Docker: %v", err)
	}
	if err := try(first.Outside() + "?sslmode=disable"); err == nil || !strings.Contains(err.Error(), noTLS) {
		t.Errorf("the published port of Docker without TLS: %v", err)
	}
	first.Kill()
	first.Restart()
	waitFor(t, first, "INFO MP605", 2, time.Minute)
	if got := loggedFingerprint(t, first.Logs()); got != print {
		t.Error("a crash changes the certificate")
	}
	first.Stop()

	second := Start(t, Options{Volume: volume, Env: open})
	if got := loggedFingerprint(t, waitForLog(t, second, "INFO MP605")); got != print {
		t.Error("a new container changes the certificate")
	}
	second.Stop()

	// Without the list, the database is closed again.
	third := Start(t, Options{Volume: volume})
	contains(t, waitForLog(t, third, "INFO MP201"), "- TLS: none")
	if err := try(third.Outside()); err == nil {
		t.Error("the database is still open")
	}
	third.Stop()

	// A key that others can read is not a secret any more.
	image, _ := build(t)
	docker.Shell(t, image, volume, Root, "chmod 755 19/docker.tls")
	fourth := Start(t, Options{Volume: volume, Env: open})
	log := waitForLog(t, fourth, "INFO MP201")
	contains(t, log, "WARNING MP606", "folder for the certificates is not safe", "outside are not possible")
	if err := try(fourth.Outside()); err == nil {
		t.Error("the database is open with an unsafe key")
	}
}

// TestWrongCertificate shows that a bad certificate of the customer never gives
// a public database, and never stops the app.
func TestWrongCertificate(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	a := newAuthority(t)
	good := a.valid(n)
	for i, c := range []struct {
		name, reason string
		pair         certificate
	}{
		{"expired", "the certificate is expired", a.sign(n, time.Now().Add(-48*time.Hour), time.Now().Add(-24*time.Hour))},
		{"not valid yet", "the certificate is not valid yet", a.sign(n, time.Now().Add(24*time.Hour), time.Now().Add(48*time.Hour))},
		{"different key", "the private key does not belong", certificate{good.pem, a.valid(n).key}},
		{"damaged", "not in PEM format", certificate{strings.Replace(good.pem, body(good.pem), "!", 1), good.key}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			volume := docker.Volume(t)
			env := with(normal, "ALLOWED_IPS", n.list(), "TLS_CERTIFICATE", c.pair.pem, "TLS_KEY", c.pair.key)
			d := Start(t, Options{Volume: volume, Env: env})
			n := &internet{Network: n.Network, t: t, allowed: n.allowed, other: n.other, server: 20 + i}
			n.Join(d.Container, n.server)
			log := waitForLog(t, d, "INFO MP201")
			contains(t, log, "WARNING MP606", c.reason, "outside are not possible")
			if strings.Contains(log, "MP605") {
				t.Error("the image says that the database is open")
			}
			n.closed(d)
			// An app must continue, with and without TLS.
			for _, mode := range []string{"sslmode=disable", "sslmode=require"} {
				if err := inPod(d, Password, mode); err != nil {
					t.Errorf("in the pod, %s: %v", mode, err)
				}
			}
			noKey(t, d, c.pair.key)
			d.Stop()
			if i > 0 {
				return
			}
			// The correct certificate opens the database.
			d = Start(t, Options{Volume: volume, Env: with(env, "TLS_CERTIFICATE", good.pem, "TLS_KEY", good.key)})
			waitForLog(t, d, "INFO MP605")
			d.Container.Kill()
		})
	}
}

// TestCertificateRotation changes the files of the customer while the database
// runs. Postgres never stops, and never shows a certificate that is not good.
func TestCertificateRotation(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	a := newAuthority(t)
	first := a.valid(n)
	d := Start(t, Options{
		Volume: docker.Volume(t),
		Env:    with(normal, "ALLOWED_IPS", n.list(), "TLS_CERTIFICATE_FILE", "/certificate.pem", "TLS_KEY_FILE", "/key.pem"),
		Files:  map[string][]byte{"/certificate.pem": []byte(first.pem), "/key.pem": []byte(first.key)},
	})
	n.Join(d.Container, serverHost)
	n.allowed.Put("/tmp/ca.crt", a.pem, "postgres")
	log := waitForLog(t, d, "INFO MP605")
	contains(t, log, "- TLS: own authority", first.fingerprint())
	verified := func(when string) {
		t.Helper()
		out, err := from(n.allowed, d, n.host(), Password, "sslmode=verify-full&sslrootcert=/tmp/ca.crt")
		works(t, when, out, err)
	}
	put := func(c certificate) {
		d.Put("/key.pem", c.key, "root")
		d.Put("/certificate.pem", c.pem, "root")
	}
	verified("first")
	started := d.Query("select pg_postmaster_start_time()::text")
	session, err := pgx.Connect(t.Context(), d.Inside()+"?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(t.Context())

	second := a.valid(n)
	put(second)
	contains(t, waitForLog(t, d, "INFO MP608"), second.fingerprint())
	verified("second")
	n.shows(d, second)

	// The key does not belong to the certificate, so the old pair stays.
	put(certificate{a.valid(n).pem, second.key})
	contains(t, waitForLog(t, d, "WARNING MP607"), "the private key does not belong")
	verified("after a wrong pair")
	n.shows(d, second)

	// This one ends soon. After that, nobody outside can connect.
	short := a.sign(n, time.Now().Add(-time.Hour), time.Now().Add(20*time.Second))
	put(short)
	waitForLog(t, d, short.fingerprint())
	contains(t, waitForLog(t, d, "WARNING MP606"), "the certificate is expired")
	out, err := from(n.allowed, d, n.host(), Password, "sslmode=require")
	fails(t, "after the end", noRule, out, err)
	if err := inPod(d, Password, "sslmode=require"); err != nil {
		t.Errorf("in the pod after the end: %v", err)
	}
	if err := inPod(d, Password, "sslmode=disable"); err == nil {
		t.Error("in the pod, a connection without TLS works after the end")
	}

	last := a.valid(n)
	put(last)
	waitForLog(t, d, last.fingerprint())
	verified("last")
	n.shows(d, last)

	var one int
	if err := session.QueryRow(t.Context(), "select 1").Scan(&one); err != nil {
		t.Errorf("a connection did not survive: %v", err)
	}
	if got := d.Query("select pg_postmaster_start_time()::text"); got != started {
		t.Error("Postgres started again")
	}
	noKey(t, d, first.key, second.key, short.key, last.key)
	StandardCheck(t, d, nil)
}

// shows compares the certificate that a client gets.
func (n *internet) shows(d *Database, want certificate) {
	n.t.Helper()
	out, err := n.allowed.Exec("sh", "-c", `openssl s_client -starttls postgres -connect "$1" </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256`,
		"sh", net.JoinHostPort(n.Four(serverHost), "5432"))
	if err != nil || !strings.HasSuffix(out, "="+want.fingerprint()) {
		n.t.Errorf("a client gets %q %v", out, err)
	}
}

// TestBackupHasNoKey restores a backup of a database that has its key on the
// same volume, and looks for the key in the copy.
func TestBackupHasNoKey(t *testing.T) {
	docker.Need(t)
	s := S3(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), S3: s, Env: with(normal, "ALLOWED_IPS", "203.0.113.7")})
	waitFor(t, d, "INFO MP605", 1, time.Minute)
	waitFor(t, d, fullDone, 1, time.Minute)
	if out, err := d.ExecRoot("grep", "-rlF", "PRIVATE KEY-----", Root); err != nil || out != Root+"/19/docker.tls/self-signed.pem" {
		t.Fatalf("the key is in %q %v", out, err)
	}
	for key := range s.Objects() {
		if strings.Contains(key, "docker.tls") || strings.Contains(key, "self-signed") {
			t.Errorf("S3 has %s", key)
		}
	}
	dsn := copyOf(t, d)
	for _, sql := range []string{
		"create table seen (line text)",
		"copy seen from program 'ls " + Root + "/19/docker; grep -rlF \"PRIVATE KEY-----\" " + Root + " || true'",
	} {
		if _, err := ask(t.Context(), dsn, sql); err != nil {
			t.Fatal(err)
		}
	}
	found, err := ask(t.Context(), dsn, "select string_agg(line, ' ') from seen")
	if err != nil || !strings.Contains(found, "PG_VERSION") || strings.Contains(found, "/") {
		t.Errorf("the copy has %q %v", found, err)
	}
}
