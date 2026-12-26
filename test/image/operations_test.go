package image

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// console runs a command as the administrator. It tells if the exit code is 0.
func console(d *Database, command string) (out string, good bool) {
	out, err := d.ExecRoot(append([]string{"magic-postgres"}, strings.Fields(command)...)...)
	if err != nil {
		return err.Error(), false
	}
	return out, true
}

// expect runs a command until its output has all texts.
func expect(t *testing.T, d *Database, command string, limit time.Duration, texts ...string) string {
	t.Helper()
	for deadline := time.Now().Add(limit); ; time.Sleep(200 * time.Millisecond) {
		out, _ := console(d, command)
		missing := ""
		for _, text := range texts {
			if !strings.Contains(out, text) {
				missing = text
			}
		}
		if missing == "" {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("%q is not in the output of %q:\n%s", missing, command, out)
		}
	}
}

// labels lists all backups in S3.
func labels(s *s3.Server) (all []string) {
	for key := range s.Objects() {
		rest, ok := strings.CutPrefix(key, place+"backup/main/")
		if label, file, _ := strings.Cut(rest, "/"); ok && file == "backup.manifest" {
			all = append(all, label)
		}
	}
	return all
}

// TestOperatorBackup asks the real image for a backup, and finds it in S3.
func TestOperatorBackup(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), S3: s, Env: with(normal, "BACKUP_INTERVAL", "5s", "BACKUP_DAYS", "9")})
	waitFor(t, d, fullDone, 1, time.Minute)
	contains(t, d.Logs(), "BACKUP_DAYS is 9.")
	before := expect(t, d, "status", 30*time.Second, "Protected.", "running", "on, for backups older than BACKUP_DAYS (9).", "vector ")
	if strings.Contains(before, "Your request") {
		t.Errorf("a request that nobody made:\n%s", before)
	}
	d.Query("create table asked as select 1 as n")

	out, good := console(d, "backup now")
	if !good || !strings.Contains(out, "INFO MP706") {
		t.Fatalf("%s", out)
	}
	after := expect(t, d, "status", time.Minute, "done at ", "Protected.")
	all := labels(s)
	if len(all) != 2 || len(fulls(s)) != 1 {
		t.Fatalf("the backups are %v", all)
	}
	for _, label := range all {
		if strings.Contains(label, "_") && !strings.Contains(after, label) {
			t.Errorf("%s is not in:\n%s", label, after)
		}
	}
	// A second request does not make a second backup, and there is no command to
	// cancel one.
	if out, good := console(d, "backup now"); good || !strings.Contains(out, "WARNING MP708") {
		t.Errorf("the second request: %s", out)
	}
	// An unknown command is no second start: that has the message MP208.
	if out, good := console(d, "backup cancel"); good || !strings.Contains(out, "WARNING MP712") || strings.Contains(out, "MP208") {
		t.Errorf("cancel: %s", out)
	}
	if out, good := console(d, "help"); !good || !strings.Contains(out, "magic-postgres backup now") || strings.Contains(out, "MP") {
		t.Errorf("help: %s", out)
	}
	// The database administrator is the user postgres in the container.
	if out, err := d.Exec("magic-postgres", "status"); err == nil || !strings.Contains(err.Error(), "Only the user root") {
		t.Errorf("as postgres: %s %v", out, err)
	}
	for _, secret := range []string{s3Key, Password} {
		if strings.Contains(after, secret) || strings.Contains(d.Logs(), secret) {
			t.Error("a secret is in the output")
		}
	}
	if len(labels(s)) != 2 {
		t.Errorf("the backups are %v", labels(s))
	}
	StandardCheck(t, d, nil)
}

// TestCommandsWithoutStorage has no S3 and no webhook, and a crash leaves the
// old socket there.
func TestCommandsWithoutStorage(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t)})
	for range 2 {
		expect(t, d, "status", 10*time.Second, "running", "Backups are off")
		if out, good := console(d, "backup now"); good || !strings.Contains(out, "MP708") || !strings.Contains(out, "Backups are off") {
			t.Errorf("backup now: %s", out)
		}
		if out, good := console(d, "test webhook"); good || !strings.Contains(out, "MP710") {
			t.Errorf("test webhook: %s", out)
		}
		d.Kill()
		d.Restart()
	}
}

// TestCommandsBeforeTheDatabase asks while the start waits for S3.
func TestCommandsBeforeTheDatabase(t *testing.T) {
	s := S3(t)
	t.Parallel()
	s.SetFaults(s3.Outage())
	d := Run(t, Options{Volume: docker.Volume(t), S3: s})
	waitFor(t, d, `"event":"start_waits"`, 1, time.Minute)
	expect(t, d, "status", 10*time.Second, "starting", "not known")
	if out, good := console(d, "backup now"); good || !strings.Contains(out, "The database does not run yet") {
		t.Errorf("backup now: %s", out)
	}
	s.SetFaults()
	d.Wait()
	expect(t, d, "status", time.Minute, "running", "Protected.")
}

// receiver is a webhook on this computer, with an address that looks public.
type receiver struct {
	url string
	ca  []byte

	lock   sync.Mutex
	bodies []map[string]any
	text   string
	silent bool
}

func receive(t *testing.T, n *docker.Network) *receiver {
	t.Helper()
	// Docker gives the first address of the network to this computer.
	host := n.Six(1)
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP(host)}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	r := &receiver{url: "https://" + listener.Addr().String() + "/token-in-the-path", ca: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
	server := &http.Server{Handler: r, ErrorLog: log.New(io.Discard, "", 0),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}}
	go server.ServeTLS(listener, "", "")
	t.Cleanup(func() { server.Close() })
	return r
}

func (r *receiver) ServeHTTP(_ http.ResponseWriter, q *http.Request) {
	content, _ := io.ReadAll(q.Body)
	var body map[string]any
	if json.Unmarshal(content, &body) != nil || q.Method != http.MethodPost || q.URL.Path != "/token-in-the-path" {
		body = map[string]any{"event": fmt.Sprintf("wrong call: %s %s", q.Method, content)}
	}
	r.lock.Lock()
	r.bodies, r.text = append(r.bodies, body), r.text+string(content)
	silent := r.silent
	r.lock.Unlock()
	if silent {
		<-q.Context().Done()
	}
}

func (r *receiver) be(silent bool) {
	r.lock.Lock()
	defer r.lock.Unlock()
	r.silent = silent
}

func (r *receiver) events() string {
	r.lock.Lock()
	defer r.lock.Unlock()
	var names []string
	for _, b := range r.bodies {
		names = append(names, fmt.Sprint(b["event"]))
	}
	return strings.Join(names, " ")
}

func (r *receiver) wait(t *testing.T, want string, limit time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(limit); r.events() != want; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the webhook has %q, want %q", r.events(), want)
		}
	}
}

// refusedBackups ends a backup at once. The tool repeats a 503 for more than a
// minute.
func refusedBackups() s3.Fault {
	f := brokenBackups()
	f.Status = http.StatusForbidden
	return f
}

// withWebhook starts the real program with its real way out. No call can leave
// this computer.
func withWebhook(t *testing.T, s *s3.Server, volume string) (*Database, *receiver) {
	t.Helper()
	n := docker.NewPublicNetwork(t)
	r := receive(t, n)
	const trust = "/trust.pem"
	d := Start(t, Options{Volume: volume, S3: s,
		Env:   with(normal, "WEBHOOK_URL", r.url, "SSL_CERT_FILE", trust, "BACKUP_INTERVAL", "5s"),
		Files: map[string][]byte{trust: append(append([]byte{}, s.CA...), r.ca...)}})
	n.Join(d.Container, 2)
	waitFor(t, d, fullDone, 1, time.Minute)
	return d, r
}

func TestWebhook(t *testing.T) {
	s := S3(t)
	t.Parallel()
	volume := docker.Volume(t)
	d, r := withWebhook(t, s, volume)
	expect(t, d, "test webhook", 10*time.Second, "INFO MP709", "The answer was 200.")
	// The good start and the good backup are no alerts.
	r.wait(t, "webhook_test", 5*time.Second)

	s.SetFaults(refusedBackups())
	if out, good := console(d, "backup now"); !good {
		t.Fatal(out)
	}
	r.wait(t, "webhook_test backup_failed", time.Minute)
	expect(t, d, "status", 10*time.Second, "AT RISK", "failed at")
	s.SetFaults()
	// No backup is due, so the next one comes from the next request. It must wait
	// one minute after a failure.
	expect(t, d, "backup now", 90*time.Second, "INFO MP706")
	r.wait(t, "webhook_test backup_failed backup_done", time.Minute)

	// A refusal is an event too, although the container ends at once.
	d.Stop()
	image, _ := build(t)
	docker.Shell(t, image, volume, Root, "echo 18 > 19/docker/PG_VERSION")
	d.Container.Restart()
	if code := d.Container.Wait(20 * time.Second); code != 1 {
		t.Errorf("exit code %d", code)
	}
	r.wait(t, "webhook_test backup_failed backup_done start_refused", 5*time.Second)

	r.lock.Lock()
	defer r.lock.Unlock()
	last := r.bodies[len(r.bodies)-1]
	if last["code"] != "MP203" || last["level"] != "REFUSED" || last["id"] == "" || last["time"] == "" || last["message"] == "" {
		t.Errorf("the refusal is %v", last)
	}
	for _, secret := range []string{s3Key, Password, "token-in-the-path"} {
		if strings.Contains(r.text, secret) || strings.Contains(d.Logs(), secret) {
			t.Error("a secret is in a call or in the log")
		}
	}
}

// TestSilentWebhook takes the call, but never answers. The database works, and
// the stop is clean and in time.
func TestSilentWebhook(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d, r := withWebhook(t, s, docker.Volume(t))
	r.be(true)
	s.SetFaults(refusedBackups())
	if out, good := console(d, "backup now"); !good {
		t.Fatal(out)
	}
	r.wait(t, "backup_failed", time.Minute)
	d.Query("create table a as select 1 as n")
	s.SetFaults()
	begin := time.Now()
	d.Stop()
	if took := time.Since(begin); took > 20*time.Second || d.Container.Wait(time.Second) != 0 {
		t.Errorf("the stop took %s", took)
	}
	contains(t, d.Logs(), "INFO MP215", "WARNING MP703", "The event is backup_failed.")
}

// TestPrivateWebhook has a name that leads to this computer. The real program
// refuses it, and the database works.
func TestPrivateWebhook(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), S3: s,
		Env: with(normal, "WEBHOOK_URL", fmt.Sprintf("https://%s:%d/", s3Host, s.Port))})
	if out, good := console(d, "test webhook"); good || !strings.Contains(out, "MP711") || !strings.Contains(out, "not on the public internet") {
		t.Errorf("%s", out)
	}
	d.Query("select 1")
}
