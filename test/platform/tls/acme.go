package tls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

// The case of the public authority: the image gets a certificate of the staging
// environment of Let's Encrypt for the Anycast address of the app. It never contacts the
// production directory.
const (
	directory = "https://acme-staging-v02.api.letsencrypt.org/directory"
	// profile is the only one with a certificate for an IP address.
	profile  = "shortlived"
	httpPort = 80
	// rootsDir is on the volume. The image checks a new certificate with the authorities
	// of the system, and nobody trusts staging. SSL_CERT_DIR adds this folder.
	rootsDir = "/var/lib/postgresql/staging-roots"
	// ACMEResultFile is the result, in the folder of the run.
	ACMEResultFile = "evidence/acme.json"
)

// tolerant is factsScript for a server that can have no TLS yet.
var tolerant = strings.Replace(factsScript, "-sha256)", "-sha256 2>/dev/null || echo =none)", 1)

// stateScript adds to factsScript. A request puts a plan into the folder .acme and
// removes it, so the time of the folder shows each request, also a failed one.
var stateScript = tolerant + `; d=$(` + query + ` -c "show data_directory"); echo "started=$(` + query + ` -c "select extract(epoch from pg_postmaster_start_time())")"` +
	`; echo "asked=$(stat -c %.Y "$d.acme" 2>/dev/null || echo never)"; echo "issued=$(stat -c %.Y "$d.tls/issued.pem" 2>/dev/null || echo never)"` +
	`; if (exec 3<>/dev/tcp/127.0.0.1/80) 2>/dev/null; then echo port80=open; else echo port80=closed; fi`

//go:embed staging/roots.pem
var stagingRoots []byte

var notProvenACME = []string{
	"A renewal: the image renews after half of the 160 hours, and no setting makes this shorter.",
	"The production directory, its terms, and its limits.",
	"A domain in DNS, IPv6, and other regions.",
	"The refusal of a second computer. The other case of this package proves it.",
}

func (d *Driver) testACME(ctx context.Context) error {
	if len(d.roots) == 0 {
		d.roots = stagingRoots
	}
	if err := d.version(ctx); err != nil {
		return err
	}
	var password, system string
	var before map[string]string
	return d.follow([]task{
		{"Deploy the app with one endpoint for both ports", func() (_ map[string]string, err error) {
			password, err = d.deploy(ctx)
			return nil, err
		}},
		{"The database is not public, and the staging roots on the volume", func() (map[string]string, error) {
			got, err := d.inside(ctx, func(got map[string]string) error {
				if got["asked"] != "never" || got["port80"] != "closed" {
					return stop("the image asked an authority or opened port 80 without the settings")
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			system = got["system_id"]
			return map[string]string{"system_id": system}, d.sendRoots(ctx)
		}},
		{"Port 80 leads to this container, and port 5432 to nothing", func() (map[string]string, error) {
			if err := d.address(ctx); err != nil {
				return nil, err
			}
			if err := d.own80(ctx); err != nil {
				return nil, err
			}
			o, _, _, _ := d.sight(ctx)
			if o != Unreachable {
				return nil, stop("somebody answers on port 5432 before ALLOWED_IPS exists: " + string(o))
			}
			return map[string]string{"port_80": "random answer of the container", "port_5432_without_ALLOWED_IPS": string(o)}, nil
		}},
		{"Set ACME. Nobody outside connects before the certificate, and then it arrives", func() (map[string]string, error) {
			if err := d.order(ctx); err != nil {
				return nil, err
			}
			facts, err := d.arrive(ctx)
			if err != nil {
				return nil, errors.Join(err, platform.Plain(fmt.Sprint("the looks: ", facts)), platform.Plain("failed requests: "+d.reasons(ctx)))
			}
			facts["failed_requests"] = d.reasons(ctx)
			return facts, nil
		}},
		{"Log in with verify-full and the staging roots", func() (map[string]string, error) {
			if err := d.address(ctx); err != nil {
				return nil, err
			}
			return d.enter(ctx, password, system)
		}},
		{"The client refuses without the staging roots, and for a different name", func() (map[string]string, error) {
			return nil, d.controls(ctx)
		}},
		{"Port 80 is closed after the request", func() (map[string]string, error) {
			var err error
			if before, err = d.settled(ctx, system); err != nil {
				return nil, err
			}
			return map[string]string{"outside": "closed", "inside": before["port80"]}, d.shut80(ctx)
		}},
		{"A restart keeps the certificate, and asks for no new one", func() (map[string]string, error) {
			args := []string{"apps", "restart", "--id", d.book.App.ID, "--profile", d.book.Config.Profile, "--output", "json"}
			d.planned = [][]string{args}
			if err := d.change(ctx, emptyDir, args); err != nil {
				return nil, err
			}
			var after map[string]string
			err := d.until(ctx, d.Time.Ready, "new start of Postgres", func() (err error) {
				if after, err = d.settled(ctx, system); err == nil && after["started"] == before["started"] {
					err = platform.Plain("Postgres did not start again yet")
				}
				return err
			})
			if err != nil {
				return nil, err
			}
			if _, err := d.enter(ctx, password, system); err != nil {
				return nil, err
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(d.minute()): // Longer than the random delay of the image before a request.
			}
			if after, err = d.settled(ctx, system); err != nil {
				return nil, err
			}
			for _, k := range []string{"fingerprint", "asked", "issued"} {
				if after[k] != before[k] {
					return nil, stop("after the restart, there was a new request or a new certificate: " + k)
				}
			}
			return map[string]string{"fingerprint": "the same", "last_request": "the same", "seconds_without_a_request": "60"},
				errors.Join(d.address(ctx), d.shut80(ctx))
		}},
	})
}

// same proves the exact app and its volume. Its endpoint is the subject of address.
func (d *Driver) same(ctx context.Context) error {
	if there, err := d.find(ctx); err != nil || !there {
		return errors.Join(err, platform.Plain("the app is not in the list"))
	}
	err := d.exact(ctx)
	if err != nil {
		d.trace(ctx)
	}
	return err
}

// trace logs each change of the pod and the volume while the app is not as planned.
func (d *Driver) trace(ctx context.Context) {
	var app struct {
		Status string `json:"status"`
		Pods   []struct {
			ID string `json:"podId"`
		} `json:"containerInstances"`
	}
	var volumes []struct {
		Attached  int `json:"attachedInstancesCount"`
		Instances []struct {
			ID     string   `json:"id"`
			Region string   `json:"region"`
			Status string   `json:"status"`
			Pods   []string `json:"attachedPods"`
		} `json:"volumeInstances"`
	}
	for op, into := range map[platform.Op]any{platform.ShowApp: &app, platform.ListVolumes: &volumes} {
		if out, err := d.read(ctx, op); err != nil || json.Unmarshal(out, into) != nil {
			return
		}
	}
	if now := fmt.Sprintf("app %+v, volumes %+v", app, volumes); now != d.traced {
		d.traced = now
		d.Log("# Not as planned: " + now)
	}
}

// Inside the app --------------------------------------------------------------

// inside reads the state in the container until the check accepts it. The pod can be new.
func (d *Driver) inside(ctx context.Context, check func(map[string]string) error) (got map[string]string, err error) {
	return got, d.until(ctx, d.Time.Ready, "state in the container", func() (err error) {
		if err = d.same(ctx); err != nil {
			return err
		}
		d.planned = [][]string{d.execArgs(stateScript)}
		if got, err = d.facts(ctx, stateScript); err != nil {
			return err
		}
		if !digits.MatchString(got["system_id"]) {
			return platform.Plain("the database has no identity yet")
		}
		return check(got)
	})
}

// settled is the state with the certificate: the one from outside, the planned rules, and
// no port 80.
func (d *Driver) settled(ctx context.Context, system string) (map[string]string, error) {
	return d.inside(ctx, func(got map[string]string) error {
		list := map[string]string{}
		for k, v := range got {
			if strings.HasPrefix(k, "rule_") {
				list[k] = v
			}
		}
		switch {
		case got["system_id"] != system:
			return stop("this is a different database")
		case got["fingerprint"] != d.peer.print, !maps.Equal(list, rules(d.spec.Allow)):
			return platform.Plain("Postgres does not use the certificate and the list yet")
		case got["port80"] != "closed":
			return platform.Plain("port 80 is open in the container")
		}
		return nil
	})
}

// sendRoots writes one root for each command, because a line has 4096 characters at most.
func (d *Driver) sendRoots(ctx context.Context) error {
	n := 0
	for b, rest := pem.Decode(d.roots); b != nil; b, rest = pem.Decode(rest) {
		n++
		script := fmt.Sprintf("mkdir -p %s; echo %s | base64 -d > %s/%d.pem; echo written=%d", rootsDir,
			base64.StdEncoding.EncodeToString(pem.EncodeToMemory(b)), rootsDir, n, n)
		d.planned = [][]string{d.execArgs(script)}
		if err := d.until(ctx, d.Time.Ready, "root on the volume", func() error {
			got, err := d.facts(ctx, script)
			if err == nil && got["written"] != strconv.Itoa(n) {
				err = platform.Plain("the root is not on the volume")
			}
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// The endpoints ---------------------------------------------------------------

// bothPorts is the only endpoint. The platform permits one Anycast endpoint for each app,
// and "apps endpoints add" knows only one port, so the file has both from the start. The
// database is safe before the settings: Postgres then listens only on localhost.
var bothPorts = []map[string]any{{"type": anycast, "name": "outside", "ssl": false,
	"ports": []map[string]int{{"public": port, "container": port}, {"public": httpPort, "container": httpPort}}}}

// address wants exactly the planned endpoint, and the same address at each look.
func (d *Driver) address(ctx context.Context) error {
	return d.until(ctx, d.Time.Ready, "endpoint with an address", func() error {
		list, err := d.endpoints(ctx)
		if err != nil {
			return err
		}
		if len(list) != 1 {
			return platform.Plain("the app does not have exactly one endpoint")
		}
		e := &d.state.Endpoint
		e.Seen = true
		var x listed
		if json.Unmarshal(list[0], &x, json.RejectUnknownMembers(true)) != nil || !identity.MatchString(x.ID) {
			return stop("the endpoint does not have the form of the CLI " + platform.HelpVersion)
		}
		address, err := x.address()
		if err != nil {
			return errors.Join(d.saveState(), err)
		}
		if e.Address == "" {
			e.ID, e.State, e.Address = x.ID, reliability.Owned, address
			if err := d.saveState(); err != nil {
				return err
			}
		}
		x.Ports = strings.Replace(x.Ports, fmt.Sprintf(", %d\u2192%d", httpPort, httpPort), "", 1)
		if problems := x.problems(); len(problems) > 0 {
			return stop(strings.Join(problems, "; "))
		}
		if e.ID != x.ID || e.Address != address {
			return stop("the endpoint has a different ID or address than before, so the certificate is for a wrong address")
		}
		return nil
	})
}

// Port 80 ---------------------------------------------------------------------

// get80 returns the first bytes of an answer on port 80. An error means no answer.
func (d *Driver) get80(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTime)
	defer cancel()
	conn, err := d.Dial(ctx, "tcp4", net.JoinHostPort(d.state.Endpoint.Address, strconv.Itoa(httpPort)))
	if err != nil {
		return "", err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, "GET "+path+" HTTP/1.0\r\nHost: "+d.state.Endpoint.Address+"\r\n\r\n"); err != nil {
		return "", err
	}
	text, err := io.ReadAll(io.LimitReader(conn, 4096))
	if len(text) > 0 {
		return string(text), nil
	}
	return "", errors.Join(err, io.ErrUnexpectedEOF)
}

// own80 starts a small server in the container for a minute. A different app can have
// port 80 of the same address, so only a random answer is a proof.
func (d *Driver) own80(ctx context.Context) error {
	path, answer := randomHex(16), randomHex(16)
	script := `perl -e 'use strict; use Socket; use IO::Socket::INET; my $s = IO::Socket::INET->new(Listen => 8, LocalPort => 80, ReuseAddr => 1) or die; ` +
		`alarm 50; my $n = 0; while ($n < 3) { my $c = $s->accept or next; setsockopt($c, SOL_SOCKET, SO_RCVTIMEO, pack("l!l!", 3, 0)); my $l = <$c> // ""; ` +
		`if ($l =~ m{^GET /` + path + ` }) { $n++; print $c "HTTP/1.0 200 OK\r\n\r\n` + answer + `\n" } else { print $c "HTTP/1.0 404 Not Found\r\n\r\n" } close $c } print "served=$n\n"'`
	d.planned = [][]string{d.execArgs(script)}
	return d.until(ctx, d.Time.Ready, "way from port 80 to this container", func() error {
		done := make(chan error, 1)
		go func() {
			got, err := d.facts(ctx, script)
			if err == nil && got["served"] != "3" {
				err = platform.Plain("the listener did not count three requests")
			}
			done <- err
		}()
		for good := 0; ; {
			select {
			case err := <-done:
				if err == nil && good == 0 {
					err = platform.Plain("the listener has requests that this computer did not see")
				}
				return err
			case <-time.After(d.Time.Poll / 10):
				if text, err := d.get80(ctx, "/"+path); err == nil && strings.Contains(text, answer) {
					good++
				}
			}
		}
	})
}

// shut80 wants several looks without an answer. own80 showed that the same way works.
func (d *Driver) shut80(ctx context.Context) error {
	looks := 0
	return d.until(ctx, d.Time.Ready, "closed port 80", func() error {
		if _, err := d.get80(ctx, "/"); !closed(Unreachable, err) {
			looks = 0
			return platform.Plain("port 80 answers, or this computer has a problem")
		}
		if looks++; looks < d.Time.Looks {
			return platform.Plain("too few looks")
		}
		return nil
	})
}

// The certificate -------------------------------------------------------------

// order sets everything for the authority in one step. The address of this computer is
// only in the file, and never an argument.
func (d *Driver) order(ctx context.Context) error {
	file := filepath.Join(d.dir, privateDir, "acme.env")
	env := "ALLOWED_IPS=" + d.spec.Allow + "\nACME_DIRECTORY=" + directory + "\nACME_ACCEPT_TERMS=yes\nACME_LISTEN=0.0.0.0:80\nACME_PUBLIC_IPS=" +
		d.state.Endpoint.Address + "\nACME_PROFILE=" + profile + "\nSSL_CERT_DIR=" + rootsDir + "\n"
	if err := os.WriteFile(file, []byte(env), 0o600); err != nil {
		return err
	}
	defer os.Remove(file)
	args := []string{"apps", "env", "push", file, "--id", d.book.App.ID, "--container", database, "--profile", d.book.Config.Profile, "--output", "json"}
	d.planned = [][]string{args}
	err := d.change(ctx, emptyDir, args)
	d.planned = nil
	return err
}

// sight looks at the certificate that the server shows, and then knocks as a client that
// trusts exactly this one. So the refusal is always the one of the server. It has no
// password. trusted tells that the staging authority signed the certificate.
func (d *Driver) sight(ctx context.Context) (o Outcome, trusted bool, shown []*x509.Certificate, err error) {
	ctx, cancel := context.WithTimeout(ctx, connectTime)
	defer cancel()
	address := d.state.Endpoint.Address
	to := net.JoinHostPort(address, strconv.Itoa(port))
	conn, err := d.Dial(ctx, "tcp4", to)
	if err != nil {
		return Unreachable, false, nil, err
	}
	defer conn.Close()
	end, _ := ctx.Deadline()
	conn.SetDeadline(end)
	request, err := (&pgproto3.SSLRequest{}).Encode(nil)
	if err != nil {
		return Unknown, false, nil, err
	}
	var answer [1]byte
	if _, err := conn.Write(request); err != nil {
		return Unreachable, false, nil, err
	}
	if _, err := io.ReadFull(conn, answer[:]); err != nil {
		return Unreachable, false, nil, err
	}
	if answer[0] != 'S' {
		return NoTLS, false, nil, nil
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(d.roots)
	secure := tls.Client(conn, &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: address})
	err = secure.HandshakeContext(ctx)
	if wrong, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		shown, roots = wrong.UnverifiedCertificates, x509.NewCertPool()
		roots.AddCert(shown[0])
	} else if err != nil {
		return Unknown, false, nil, err
	} else {
		trusted, shown = true, secure.ConnectionState().PeerCertificates
	}
	print := fingerprint(shown[0].Raw)
	if !slices.Contains(d.state.Shown, print) {
		d.state.Shown = append(d.state.Shown, print)
		if err := d.saveState(); err != nil {
			return Unknown, trusted, shown, err
		}
	}
	o, _, err = peer{to, address, print, roots}.knock(ctx, d.Dial, true)
	return o, trusted, shown, err
}

// arrive looks all the time from the order until the certificate opens the access. The
// limit has room for a second request of the image, 15 to 19 minutes after a failure. The
// third one is later than the limit. The times are seconds after the settings.
func (d *Driver) arrive(ctx context.Context) (map[string]string, error) {
	began, seen, first, open80, limit := time.Now(), map[string]int{}, map[string]int{}, 0, d.Time.Ready*5/2
	var chain []*x509.Certificate
	pause := d.Time.Poll / 20
	facts := func() map[string]string {
		f := map[string]string{"seconds": strconv.Itoa(int(time.Since(began).Seconds())), "port_80_answered": strconv.Itoa(open80)}
		for k, n := range seen {
			f["looks_"+k] = fmt.Sprintf("%d, first after %d s", n, first[k])
		}
		return f
	}
	for {
		// A short limit, because an address without a way to the pod does not answer.
		short, cancel := context.WithTimeout(ctx, 4*time.Second)
		at := int(time.Since(began).Seconds())
		o, trusted, shown, _ := d.sight(short)
		cancel()
		kind := "without_certificate"
		if trusted {
			kind = "with_staging_certificate"
		} else if shown != nil {
			kind = "with_self_signed"
		}
		kind = string(o) + "_" + kind
		if seen[kind]++; seen[kind] == 1 {
			first[kind] = at
		}
		if o == AsksPassword && !trusted {
			return facts(), stop("THE DOOR IS OPEN: the server asks for the password before the certificate of the authority")
		}
		if o == AsksPassword {
			chain = shown
			break
		}
		if text, _ := d.get80(ctx, "/"); text != "" {
			open80++
		}
		if ctx.Err() != nil || time.Since(began) > limit {
			return facts(), platform.Plain("no certificate of the authority in " + limit.String())
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
	got := facts()
	if seen[string(Denied)+"_with_self_signed"] == 0 {
		return got, platform.Plain("no look saw the refusal before the certificate, so nothing proves it")
	}
	leaf, address := chain[0], d.state.Endpoint.Address
	if len(leaf.DNSNames) != 0 || len(leaf.IPAddresses) != 1 || leaf.IPAddresses[0].String() != address {
		return got, stop("the certificate has other names than the address")
	}
	life := leaf.NotAfter.Sub(leaf.NotBefore)
	got["issuer"], got["fingerprint"] = leaf.Issuer.CommonName, fingerprint(leaf.Raw)
	got["valid_hours"], got["renewal_not_before"] = fmt.Sprintf("%.0f", life.Hours()), leaf.NotAfter.Add(-life/2).UTC().Format(time.RFC3339)
	var public []byte
	for _, c := range chain {
		public = append(public, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	if err := os.WriteFile(filepath.Join(d.dir, "evidence/chain.pem"), public, 0o600); err != nil {
		return got, err
	}
	var err error
	d.peer, err = newPeer(net.JoinHostPort(address, strconv.Itoa(port)), address, got["fingerprint"], string(d.roots))
	return got, err
}

// reasons reads why requests of the image failed. The message of the image never has a text
// of the authority, and the result refuses an address of a client.
func (d *Driver) reasons(ctx context.Context) string {
	args := []string{"api", "GET", "/mc/apps/" + d.book.App.ID + "/logs?search=reason&limit=" + logLimit, "--profile", d.book.Config.Profile, "--output", "json"}
	d.planned = [][]string{args}
	reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
	var v any
	if err != nil || reply.Code != 0 || json.Unmarshal(reply.Out, &v) != nil {
		return "unknown, because the log has no answer"
	}
	var found []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			for line := range strings.Lines(v) {
				if line = strings.TrimSpace(line); strings.Contains(line, "[magic] - The reason:") && !slices.Contains(found, line) {
					found = append(found, line)
				}
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(v)
	if len(found) == 0 {
		return "none in the log"
	}
	return strings.Join(found, " | ")
}

// silentACME proves that the address does not show a certificate of the run any more.
func (d *Driver) silentACME(ctx context.Context) error {
	if len(d.roots) == 0 {
		d.roots = stagingRoots
	}
	shown, looks := slices.Clone(d.state.Shown), 0
	return d.until(ctx, d.Time.Gone, "proof that the public address is closed", func() error {
		o, _, now, err := d.sight(ctx)
		other := len(shown) > 0 && now != nil && !slices.Contains(shown, fingerprint(now[0].Raw))
		if now == nil && !closed(o, err) || now != nil && !other {
			looks = 0
			return platform.Plain("the last answer of the address: " + string(o))
		}
		if looks++; looks < d.Time.Looks {
			return platform.Plain("too few looks")
		}
		return nil
	})
}
