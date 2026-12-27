package tls

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

// The case renewal has a second app: a test authority with certificates that live some
// minutes. The program is in the folder authority. It also receives the webhook. Its app has
// its own folder with a ledger, next to the one of the database, so each cleanup finds it.

const (
	issuer = "authority" // The container.
	// lifeMinutes leaves half of it for the steps between two certificates.
	lifeMinutes = 5
	// pauseMinutes is longer than the pause of the image after a first failure: 15 minutes,
	// and up to a quarter more. The rest is for the new start and two requests. See
	// internal/acmecert/pace.go.
	pauseMinutes = 24
	// alert is the event of a request that failed at the authority. A wrong own certificate
	// has the same event, but a different code.
	alert = "certificate_failed_MP612"
	// partSize is for one command of "apps console", which has 1024 bytes at most.
	partSize = 700
)

// issuerPorts are the public ports of the authority: the directory, and the webhook.
var issuerPorts = []int{14000, 14001}

// Authority is what the case renewal needs for its second app.
type Authority struct {
	// Image has the Go compiler, from Docker Hub.
	Image    string `json:"image"`
	Registry string `json:"registry"`
	// Source is a file for "tar -xz" with the program and the files of its module.
	Source string `json:"source"`
}

var compiler = regexp.MustCompile(`^docker\.io/library/golang:[A-Za-z0-9_.-]+@sha256:[0-9a-f]{64}\z`)

func (a Authority) check() error {
	if text, err := readFile(a.Source); !compiler.MatchString(a.Image) || !numberText.MatchString(a.Registry) || err != nil || len(text) == 0 {
		return platform.Plain("authority: the case renewal needs the image of Go with its digest, its registry, and the source")
	}
	return nil
}

// container is the only container of the app.
func (d *Driver) container() string {
	if len(d.state.Ports) > 0 {
		return issuer
	}
	return database
}

// ports are the public ports of the app. Each one leads to the same port of the container.
func (d *Driver) ports() []int {
	switch {
	case len(d.state.Ports) > 0:
		return d.state.Ports
	case d.Case == "" || d.Case == NoPort80:
		return []int{port}
	}
	return []int{port, httpPort}
}

// mapped is how the CLI writes these ports.
func mapped(ports []int) string {
	var list []string
	for _, p := range ports {
		list = append(list, fmt.Sprintf("%d\u2192%d", p, p))
	}
	return strings.Join(list, ", ")
}

// startAuthority deploys the app of the authority. Nothing listens there yet, because the
// authority must know the address of the database first.
func (d *Driver) startAuthority(ctx context.Context) error {
	a := &Driver{CLI: d.CLI, Class: d.Class, Time: d.Time, Dial: d.Dial, Case: d.Case, Log: d.Log, spec: d.spec, oneMinute: d.oneMinute}
	var err error
	if a.dir, a.book, a.state, err = reserve(filepath.Dir(d.dir), d.spec, d.Class); err != nil {
		return err
	}
	if a.unlock, err = lock(filepath.Join(a.dir, "lock")); err != nil {
		return err
	}
	d.authority = a // From here on, the cleanup knows it.
	d.Log("# Folder of the authority: " + a.dir)
	a.state.ACME, a.state.Ports = true, issuerPorts
	a.state.Endpoint.State, a.state.Endpoint.Began = reliability.Creating, time.Now().UTC()
	type object = map[string]any
	var ports []object
	for _, p := range issuerPorts {
		ports = append(ports, object{"public": p, "container": p})
	}
	settings, err := reliability.File(a.book.App.Name, d.spec.Region, object{issuer: object{"image": d.spec.Authority.Image, "registry": d.spec.Authority.Registry,
		"command": []string{"sleep", "infinity"}, "endpoints": []object{{"type": anycast, "name": issuer, "ssl": false, "ports": ports}}}})
	if err != nil {
		return err
	}
	if err := a.start(ctx, settings, ""); err != nil {
		return err
	}
	return a.address(ctx)
}

// bare proves the exact app of the authority, and reads its pod.
func (d *Driver) bare(ctx context.Context) error {
	out, err := d.read(ctx, platform.ShowApp)
	if err != nil {
		return err
	}
	var app struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Containers []struct {
			Name     string `json:"name"`
			Digest   string `json:"imageDigest"`
			Registry string `json:"imageRegistryId"`
		} `json:"containerTemplates"`
		Pods []struct {
			ID string `json:"podId"`
		} `json:"containerInstances"`
	}
	a := d.book.App
	if json.Unmarshal(out, &app) != nil || app.ID != a.ID || app.Name != a.Name {
		return platform.Plain("the platform does not show the app of the authority")
	}
	_, digest, _ := strings.Cut(d.spec.Authority.Image, "@")
	if len(app.Containers) != 1 || app.Containers[0].Name != issuer || app.Containers[0].Digest != digest || app.Containers[0].Registry != d.spec.Authority.Registry ||
		len(app.Pods) != 1 || !identity.MatchString(app.Pods[0].ID) {
		return platform.Plain("the app of the authority does not run as planned")
	}
	if err := base.Proves(d.spec.Region, out, app.Pods[0].ID); err != nil {
		return err
	}
	a.Pod = app.Pods[0].ID
	return d.save()
}

// ask repeats a script in the app until the check accepts its answer. A second start of
// each script does no harm.
func (d *Driver) ask(ctx context.Context, limit time.Duration, what, script string, check func(map[string]string) bool) (got map[string]string, err error) {
	err = d.until(ctx, limit, what, func() (err error) {
		if err = d.same(ctx); err != nil { // The pod can be new.
			return err
		}
		d.planned = [][]string{d.execArgs(script)}
		if got, err = d.facts(ctx, script); err == nil && !check(got) {
			err = platform.Plain("the container did not confirm this: " + what)
		}
		return err
	})
	d.planned = nil
	return got, err
}

// openAuthority builds and starts the program, only for the address of the database. It
// returns the address of the webhook, and the certificates that the image must trust.
func (d *Driver) openAuthority(ctx context.Context) (hook string, trust []byte, err error) {
	a := d.authority
	source, err := readFile(d.spec.Authority.Source)
	if err != nil {
		return "", nil, err
	}
	n := 0
	for part := range slices.Chunk([]byte(base64.StdEncoding.EncodeToString(source)), partSize) {
		n++
		if _, err := a.ask(ctx, d.Time.Ready, "part of the source", fmt.Sprintf("mkdir -p /root/parts; printf %%s %s >/root/parts/%03d; echo part=%d", part, n, n),
			func(got map[string]string) bool { return got["part"] == strconv.Itoa(n) }); err != nil {
			return "", nil, err
		}
	}
	// The end of the console stops a program that has no own session yet, so the script waits
	// for pid.
	if _, err := a.ask(ctx, d.Time.Ready, "start of the authority", fmt.Sprintf(`cd /root; if [ ! -s run/pid ]; then rm -rf run; mkdir run; cat parts/* | base64 -d | tar -xz -C run; `+
		`(cd run; setsid nohup bash -c 'echo $$ >pid; go build -o authority ./test/platform/tls/authority && exec ./authority -address %s -only %s -life %dm' >log 2>&1 </dev/null &); fi; `+
		`for i in {1..100}; do if [ -s run/pid ]; then break; fi; sleep 0.1; done; [ -s run/pid ]; echo started=yes`,
		a.state.Endpoint.Address, d.state.Endpoint.Address, lifeMinutes),
		func(got map[string]string) bool { return got["started"] == "yes" }); err != nil {
		return "", nil, err
	}
	if trust, err = a.fetch(ctx, d.Time.Ready, "certificates of the authority", "cd /root/run; grep -q 'directory: ' log; cat trust.pem"); err != nil {
		return "", nil, err
	}
	// The program makes the path, so it is never an argument of a command.
	path, err := a.fetch(ctx, d.Time.Ready, "path of the webhook", "cat /root/run/path")
	if err != nil {
		return "", nil, err
	}
	d.secrets = append(d.secrets, string(path))
	if !x509.NewCertPool().AppendCertsFromPEM(trust) || !hookPath.Match(path) {
		return "", nil, platform.Plain("the certificates of the authority, or the path of the webhook, are not readable")
	}
	return "https://" + a.at(issuerPorts[1]) + "/" + string(path), trust, nil
}

var hookPath = regexp.MustCompile(`^[A-Z2-7]{26}\z`)

// fetch returns the output of a script. It is not empty. facts has 100 characters for a value.
func (d *Driver) fetch(ctx context.Context, limit time.Duration, what, script string) ([]byte, error) {
	got, err := d.ask(ctx, limit, what, "{ "+script+`; } | od -An -v -tx1 | tr -d ' \n' | fold -w 100 | awk '{printf "part_%d=%s\n", NR, $0}'`,
		func(got map[string]string) bool { return got["part_1"] != "" })
	if err != nil {
		return nil, err
	}
	text := ""
	for i := range len(got) {
		text += got[fmt.Sprintf("part_%d", i+1)]
	}
	return hex.DecodeString(text)
}

// planScript shows the plans of the image, and the times of the other files next to them. The
// account and the certificate have keys, so it never reads those files.
const planScript = `date -u; ls -la --time-style=full-iso "$PGDATA.acme" "$PGDATA.tls" 2>&1 || true; for f in "$PGDATA.acme"/plan-*.json; do if [ -e "$f" ]; then echo "== $f"; cat "$f"; echo; fi; done`

// keep saves what explains a certificate that did not arrive. It saves what it can get. It must run before the cleanup.
func (d *Driver) keep(ctx context.Context) error {
	if d.book.App.State != reliability.Owned {
		return nil // Nothing asked for a certificate.
	}
	d.Log("# Save the log and the plan files of the image")
	limit := 2 * d.minute()
	write := func(name string, text []byte, err error) error {
		if len(text) > 0 {
			err = errors.Join(err, os.WriteFile(filepath.Join(d.dir, "evidence", name), []byte(d.clean(string(text))), 0o600))
		}
		if err != nil {
			return fmt.Errorf("%s is not complete: %w", name, err)
		}
		return nil
	}
	plans, err := d.fetch(ctx, limit, "plan files", planScript)
	problems := []error{write("plans.txt", plans, err)}
	log, err := d.wholeLog(ctx, limit)
	problems = append(problems, write("image-log.json", log, err))
	if d.authority != nil && d.authority.book.App.State == reliability.Owned {
		text, err := d.authority.fetch(ctx, limit, "log of the authority", "cd /root/run; tail -c 60000 log; if [ -e events ]; then echo '== events'; cat events; fi")
		problems = append(problems, write("authority-log.txt", text, err))
	}
	return errors.Join(problems...)
}

// logPage is the most lines that the platform gives in one answer.
const logPage = 1000

// wholeLog has each line of the app, the newest first. Postgres writes why it did not load a
// certificate, and its lines have no word for a search. A line can be late, so it first waits
// for a minute. After an error, it returns the pages from before.
func (d *Driver) wholeLog(ctx context.Context, limit time.Duration) ([]byte, error) {
	select {
	case <-ctx.Done():
	case <-time.After(d.minute()):
	}
	// The end stays the same, so a new line does not move the pages.
	end := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	var all, before []jsontext.Value
	for full := true; full; full = len(before) == logPage {
		args := d.logArgs("")
		args[2] = fmt.Sprintf("/mc/apps/%s/logs?limit=%d&offset=%d&to=%s", d.book.App.ID, logPage, len(all), end)
		if err := d.until(ctx, limit, "log of the app", func() error {
			d.planned = [][]string{args}
			reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
			var page struct {
				Items *[]jsontext.Value `json:"items"`
			}
			if err != nil || reply.Code != 0 || json.Unmarshal(reply.Out, &page) != nil || page.Items == nil {
				return errors.Join(err, platform.Plain("the log has no answer in the known form"))
			}
			if len(before) > 0 && len(*page.Items) > 0 && string(before[0]) == string((*page.Items)[0]) {
				return stop("the log gives the same page again")
			}
			before = *page.Items
			return nil
		}); err != nil {
			text, _ := json.Marshal(all, jsontext.WithIndent(" "))
			return text, err
		}
		all = append(all, before...)
	}
	if len(all) == 0 {
		return nil, platform.Plain("the log is empty")
	}
	return json.Marshal(all, jsontext.WithIndent(" "))
}

// clean removes the secrets and the address of this computer.
func (d *Driver) clean(text string) string {
	for _, s := range d.secrets {
		text = strings.ReplaceAll(text, s, "SECRET")
	}
	if d.state.Long != nil {
		text = d.strangers(text)
	}
	return strings.ReplaceAll(text, d.spec.Allow, "ADDRESS")
}

func (d *Driver) at(port int) string {
	return net.JoinHostPort(d.state.Endpoint.Address, strconv.Itoa(port))
}

// reaches proves the way from the database to both ports of the authority, with the trust on
// the volume. Without it, the first request would fail, and the image would wait for 15
// minutes or more. A look from this computer can fail while this way works.
func (d *Driver) reaches(ctx context.Context) error {
	script := "for p in"
	for _, p := range issuerPorts {
		script += " " + d.authority.at(p)
	}
	_, err := d.ask(ctx, d.Time.Ready, "way from the database to the authority", script+"; do openssl s_client -connect $p -CAfile "+rootsDir+
		"/1.pem -verify_ip ${p%:*} -verify_return_error </dev/null >/dev/null 2>&1; done; echo way=open", func(got map[string]string) bool { return got["way"] == "open" })
	return err
}

// turn closes or opens the directory of the authority. The answer has how many events the
// webhook has.
func (d *Driver) turn(ctx context.Context, open bool) (events int, err error) {
	signal, want := "USR1", "closed"
	if open {
		signal, want = "USR2", "open"
	}
	got, err := d.authority.ask(ctx, d.Time.Ready, want+" directory", fmt.Sprintf(`pkill -%s -x authority; sleep 1; if (exec 3<>/dev/tcp/127.0.0.1/%d) 2>/dev/null; `+
		`then echo directory=open; else echo directory=closed; fi; touch /root/run/events; echo events=$(wc -l </root/run/events)`, signal, issuerPorts[0]),
		func(got map[string]string) bool { return got["directory"] == want })
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(got["events"])
}

// alerted waits for the alert after the first events.
func (d *Driver) alerted(ctx context.Context, before int) error {
	_, err := d.authority.ask(ctx, 2*lifeMinutes*d.minute(), "alert "+alert+" at the webhook",
		`awk '{printf "event_%d=%s_%s\n", NR, $1, $2}' /root/run/events`, func(got map[string]string) bool {
			for n := before + 1; got[fmt.Sprint("event_", n)] != ""; n++ {
				if got[fmt.Sprint("event_", n)] == alert {
					return true
				}
			}
			return false
		})
	return err
}

// renewed waits until a client gets a different certificate of the authority. Then this one
// is the only one that a client accepts.
func (d *Driver) renewed(ctx context.Context, limit time.Duration) (facts map[string]string, err error) {
	began, old := time.Now(), d.peer.Print
	err = d.until(ctx, limit, "new certificate of the authority", func() error {
		o, trusted, shown, _ := d.sight(ctx)
		if o != AsksPassword || !trusted || witness.Fingerprint(shown[0].Raw) == old {
			return platform.Plain("the last answer of the address: " + string(o) + ", without a new certificate")
		}
		facts, err = d.accept(shown)
		return err
	})
	if err != nil {
		return nil, errors.Join(err, platform.Plain("failed requests: "+d.reasons(ctx)))
	}
	facts["seconds"] = strconv.Itoa(int(time.Since(began).Seconds()))
	return facts, nil
}

// ended waits until a client with verify-full refuses the certificate because of its end. The
// server must still show exactly this one. Later clients accept it, but no other one.
func (d *Driver) ended(ctx context.Context) error {
	full := d.peer
	full.Clock = time.Time{}
	return d.until(ctx, lifeMinutes*d.minute()+d.Time.Ready, "end of the certificate", func() error {
		o, _, err := full.Knock(ctx, d.Dial, true)
		if bad, ok := errors.AsType[x509.CertificateInvalidError](err); o == WrongPeer && ok && bad.Reason == x509.Expired && witness.Fingerprint(bad.Cert.Raw) == full.Print {
			d.peer.Clock = bad.Cert.NotAfter
			return nil
		}
		return platform.Plain("the last answer with verify-full: " + string(o))
	})
}

// renewal has the steps after the first certificate. held is a connection from before the
// renewal, and restart starts the container again.
func (d *Driver) renewal(ctx context.Context, held *own, password, system *string, restart func() error) []task {
	events := 0
	// started is the start of Postgres that each login must show.
	enter := func(started string, facts map[string]string) (map[string]string, error) {
		got, err := d.enter(ctx, *password, *system)
		if err != nil {
			return nil, err
		}
		if started != "" && got["postgres_start"] != started {
			return nil, stop("Postgres started again")
		}
		for k, v := range facts {
			got[k] = v
		}
		return got, d.shut80(ctx)
	}
	return []task{
		{"The certificate renews. Postgres does not stop, and a connection from before continues", func() (map[string]string, error) {
			facts, err := d.renewed(ctx, lifeMinutes*d.minute())
			if err != nil {
				return nil, err
			}
			if now, err := ask(ctx, held.held); err != nil || now.started != held.before.started {
				return nil, stop("the connection from before the renewal ended")
			}
			facts["connection_from_before"] = "continues"
			return enter(held.before.started, facts)
		}},
		{"The authority stops. The renewal fails, and the alert arrives at the webhook", func() (_ map[string]string, err error) {
			if events, err = d.turn(ctx, false); err != nil {
				return nil, err
			}
			return map[string]string{"event": alert}, d.alerted(ctx, events)
		}},
		{"After the end of the certificate, Postgres stays open with it. A client that ignores the end connects, and verify-full refuses", func() (map[string]string, error) {
			if err := d.ended(ctx); err != nil {
				return nil, err
			}
			return enter(held.before.started, map[string]string{"fingerprint": d.peer.Print})
		}},
		{"The same after a restart", func() (map[string]string, error) {
			if err := restart(); err != nil {
				return nil, err
			}
			if err := d.ended(ctx); err != nil {
				return nil, err
			}
			return enter("", map[string]string{"fingerprint": d.peer.Print})
		}},
		{"The authority comes back. The next request of the image gets a new certificate", func() (map[string]string, error) {
			if _, err := d.turn(ctx, true); err != nil {
				return nil, err
			}
			facts, err := d.renewed(ctx, pauseMinutes*d.minute())
			if err != nil {
				return nil, err
			}
			return enter("", facts)
		}},
	}
}

// endAuthority removes the app of the authority. It goes first: later, somebody else can have
// the address of the database.
func (d *Driver) endAuthority(ctx context.Context) error {
	if d.authority == nil {
		return nil
	}
	err := d.authority.cleanup(ctx, d.authority.unlock)
	d.result.Authority = d.authority.book
	if err != nil {
		return fmt.Errorf("the app of the authority: %w", err)
	}
	return nil
}

// shutPorts proves that nobody answers on the ports of the authority.
func (d *Driver) shutPorts(ctx context.Context) error {
	looks := 0
	return d.until(ctx, d.Time.Gone, "proof that the ports of the authority are closed", func() error {
		for _, p := range d.state.Ports {
			short, cancel := context.WithTimeout(ctx, connectTime)
			conn, err := d.Dial(short, "tcp4", d.at(p))
			cancel()
			if err == nil {
				conn.Close()
			}
			if !closed(Unreachable, err) {
				looks = 0
				return platform.Plain(fmt.Sprintf("port %d is open, or this computer has a problem", p))
			}
		}
		if looks++; looks < d.Time.Looks {
			return platform.Plain("too few looks")
		}
		return nil
	})
}
