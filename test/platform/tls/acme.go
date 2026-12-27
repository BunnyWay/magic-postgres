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
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

// Case is one flow of the automatic certificate. Each one has its own app.
type Case string

const (
	// Staging has the complete flow for the address, with the staging directory of Let's
	// Encrypt.
	Staging Case = "staging"
	// Domain has TLS_DOMAIN, also with staging. ALLOWED_IPS comes only after the certificate.
	Domain Case = "domain"
	// Production has no TLS setting, as the app of a customer.
	Production Case = "production"
	// NoPort80 has only port 5432, so the image must not ask an authority.
	NoPort80 Case = "no-port-80"
	// Renewal has a test authority in a second app, in renewal.go.
	Renewal Case = "renewal"
	// Long is production, and then the wait for the renewal, in long.go.
	Long Case = "production-renewal"
)

const (
	directory = "https://acme-staging-v02.api.letsencrypt.org/directory"
	// noDirectory leads to nobody. The image asks an authority without a setting, so the
	// cases with staging have this one until the proof of port 80, and until the roots are
	// on the volume.
	noDirectory = "https://127.0.0.1:1/directory"
	httpPort    = 80
	// rootsDir is on the volume. The image checks a new certificate with the authorities
	// of the system, and nobody trusts staging. SSL_CERT_DIR adds this folder.
	rootsDir = "/var/lib/postgresql/staging-roots"
	// publicNames is a public name service: 192-0-2-1.sslip.io leads to 192.0.2.1.
	publicNames = ".sslip.io"
	// firstMinutes is the limit for the first certificate. A failed check with its pause
	// fits into it. The normal pause of the image does not, and that breaks the main flow.
	firstMinutes = 15
	// ACMEResultFile is the result, in the folder of the run.
	ACMEResultFile = "evidence/acme.json"
)

// tolerant is factsScript for a server that can have no TLS yet.
var tolerant = strings.Replace(factsScript, "-sha256)", "-sha256 2>/dev/null || echo =none)", 1)

// stateScript adds to factsScript. A request puts a plan into the folder .acme and
// removes it, so the time of the folder shows each request, also a failed one.
var stateScript = tolerant + `; d=$(` + query + ` -c "show data_directory"); echo "started=$(` + query + ` -c "select ` + startTime + `")"` +
	`; echo "asked=$(stat -c %.Y "$d.acme" 2>/dev/null || echo never)"; echo "issued=$(stat -c %.Y "$d.tls/issued.pem" 2>/dev/null || echo never)"` +
	`; if (exec 3<>/dev/tcp/127.0.0.1/80) 2>/dev/null; then echo port80=open; else echo port80=closed; fi`

//go:embed staging/roots.pem
var stagingRoots []byte

// notProvenACME has only the known cases, so it is also their list.
var notProvenACME = map[Case][]string{
	Staging:    {notRenewed, "The production directory and its limits.", "A domain.", notDenied},
	Domain:     {notRenewed, "The production directory and its limits.", "A domain of a customer: the name is from a public name service.", notDenied},
	Production: {notRenewed, "The access before the certificate, and a restart. The case staging proves them.", "A domain.", notDenied},
	NoPort80:   {"A certificate of an authority.", notDenied},
	Renewal:    {"Let's Encrypt, its limits, and the real time of a renewal: the certificates of the test authority live 5 minutes.", "A domain.", notDenied},
	Long:       {"The access before the certificate, and a restart. The case staging proves them.", "A failed renewal. The case renewal proves it.", "A domain.", notDenied},
}

const (
	notRenewed = "A renewal: the image renews after half of the 160 hours, and no setting makes this shorter. The case renewal has a test authority, and production-renewal waits."
	notDenied  = "The refusal of a second computer. The command run of this package proves it."
)

func (d *Driver) testACME(ctx context.Context) error {
	if d.Case != Long { // Run did it.
		if err := d.version(ctx); err != nil {
			return err
		}
	}
	var password, system string
	var before map[string]string
	var early string    // The start of Postgres at the login with the self-signed certificate.
	var began time.Time // The start of the time to the first certificate.

	deploy := task{"Deploy the app with its endpoint", func() (_ map[string]string, err error) {
		password, err = d.deploy(ctx)
		began = d.book.App.Began
		return nil, err
	}}
	var held own
	defer held.close()
	prepare := task{"The app without an authority, and the staging roots on the volume", func() (map[string]string, error) {
		got, err := d.inside(ctx, func(got map[string]string) error {
			if got["port80"] != "closed" {
				return stop("the image opened port 80 without an authority")
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		system = got["system_id"]
		if d.Case == Renewal { // Its authority has no certificates yet.
			return map[string]string{"system_id": system}, nil
		}
		return map[string]string{"system_id": system}, d.sendRoots(ctx)
	}}
	way := task{"Port 80 leads to this container, and is closed before the request. Port 5432 leads to nothing", func() (map[string]string, error) {
		if err := d.address(ctx); err != nil {
			return nil, err
		}
		if err := d.own80(ctx); err != nil {
			return nil, err
		}
		return map[string]string{"port_80": "random answer of the container, then closed", "port_5432_without_ALLOWED_IPS": "closed"},
			errors.Join(d.shut80(ctx), d.shut5432(ctx))
	}}
	// failed adds what a person needs after a certificate that did not arrive.
	failed := func(facts map[string]string, err error) (map[string]string, error) {
		why := d.reasons(ctx)
		if err != nil {
			return nil, errors.Join(err, platform.Plain(fmt.Sprint("the looks: ", facts)), platform.Plain("failed requests: "+why))
		}
		facts["failed_requests"] = why
		return facts, nil
	}
	arrives := func(self bool) (map[string]string, error) {
		if err := d.address(ctx); err != nil {
			return nil, err
		}
		facts, err := d.arrive(ctx, began, password, system, self)
		early = facts[earlyStart]
		return failed(facts, err)
	}
	closed := task{"Postgres did not stop for the certificate, and port 80 is closed again", func() (map[string]string, error) {
		var err error
		if before, err = d.settled(ctx, system); err != nil {
			return nil, err
		}
		system = before["system_id"]
		if early != "" && before["started"] != early {
			err = stop("Postgres started again after the login with the self-signed certificate")
		}
		return map[string]string{"system_id": system, "port_80_outside": "closed", "port_80_inside": before["port80"]},
			errors.Join(err, noStop(before), d.shut80(ctx))
	}}
	login := task{"Log in with verify-full and the password", func() (map[string]string, error) {
		if err := d.address(ctx); err != nil {
			return nil, err
		}
		return d.enter(ctx, password, system)
	}}
	refuse := task{"The client refuses a different authority and a different name", func() (map[string]string, error) {
		return nil, d.controls(ctx)
	}}
	// restart starts the container again. Postgres must have the same certificate.
	restart := func() (err error) {
		if before, err = d.settled(ctx, system); err != nil {
			return err
		}
		args := []string{"apps", "restart", "--id", d.book.App.ID, "--profile", d.book.Config.Profile, "--output", "json"}
		d.planned = [][]string{args}
		if err := d.change(ctx, emptyDir, args); err != nil {
			return err
		}
		return d.until(ctx, d.Time.Ready, "new start of Postgres", func() error {
			after, err := d.settled(ctx, system)
			if err == nil && after["started"] == before["started"] {
				err = platform.Plain("Postgres did not start again yet")
			}
			return err
		})
	}
	// quiet waits for a minute, which is longer than the random delay of the image before a
	// request. Then the volume must show no new request.
	quiet := func() (map[string]string, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(d.minute()):
		}
		after, err := d.settled(ctx, system)
		if err != nil {
			return nil, err
		}
		return map[string]string{"fingerprint": "the same", "last_request": "the same", "seconds_without_a_request": "60"}, unchanged(before, after)
	}

	switch d.Case {
	case Staging:
		return d.follow([]task{deploy, prepare, way,
			{"Set the list and staging. A client connects with the self-signed certificate, and then the one of the authority arrives", func() (map[string]string, error) {
				began = time.Now()
				if err := d.set(ctx, "ALLOWED_IPS="+d.spec.Allow, "ACME_DIRECTORY="+directory, "SSL_CERT_DIR="+rootsDir); err != nil {
					return nil, err
				}
				return arrives(true)
			}},
			closed, login, refuse,
			{"A restart keeps the certificate, and asks for no new one", func() (map[string]string, error) {
				if err := restart(); err != nil {
					return nil, err
				}
				if _, err := d.enter(ctx, password, system); err != nil {
					return nil, err
				}
				facts, err := quiet()
				if err != nil {
					return nil, err
				}
				return facts, errors.Join(d.address(ctx), d.shut80(ctx))
			}},
		})
	case Domain:
		return d.follow([]task{deploy, prepare, way,
			{"Set the domain and staging, but no list. The certificate arrives, and nobody outside can connect", func() (map[string]string, error) {
				d.name = strings.ReplaceAll(d.state.Endpoint.Address, ".", "-") + publicNames
				began = time.Now()
				if err := d.set(ctx, "TLS_DOMAIN="+d.name, "ACME_DIRECTORY="+directory, "SSL_CERT_DIR="+rootsDir); err != nil {
					return nil, err
				}
				facts, err := failed(d.arriveInside(ctx, began))
				if err != nil {
					return nil, err
				}
				if err := errors.Join(d.shut5432(ctx), d.shut80(ctx)); err != nil {
					return nil, err
				}
				before, err = d.inside(ctx, func(got map[string]string) error {
					if got["system_id"] != system {
						return stop("this is a different database")
					}
					return nil
				})
				return facts, errors.Join(err, noStop(before))
			}},
			{"Set the list. The outside gets the certificate from before it", func() (map[string]string, error) {
				if err := d.set(ctx, "ALLOWED_IPS="+d.spec.Allow); err != nil {
					return nil, err
				}
				var facts map[string]string
				if err := d.until(ctx, d.Time.Ready, "access with the certificate of the authority", func() (err error) {
					o, trusted, shown, _ := d.sight(ctx)
					if o != AsksPassword || !trusted {
						return platform.Plain("the last answer of the address: " + string(o))
					}
					facts, err = d.accept(shown)
					return err
				}); err != nil {
					return nil, err
				}
				after, err := d.settled(ctx, system)
				if err != nil {
					return nil, err
				}
				return facts, errors.Join(unchanged(before, after), d.shut80(ctx))
			}},
			login, refuse,
		})
	case Renewal:
		var hook string
		return d.follow(append([]task{
			{"Deploy the app for the authority. Nothing listens there yet", func() (map[string]string, error) { return nil, d.startAuthority(ctx) }},
			deploy, prepare, way,
			{"Start the authority only for this address. Its certificates are on the volume, and the database reaches it", func() (_ map[string]string, err error) {
				if hook, d.roots, err = d.openAuthority(ctx); err != nil {
					return nil, err
				}
				if err := d.sendRoots(ctx); err != nil {
					return nil, err
				}
				return map[string]string{"life_minutes": strconv.Itoa(lifeMinutes)}, d.reaches(ctx)
			}},
			{"Set the list, the authority, and the webhook. The first certificate arrives", func() (map[string]string, error) {
				began = time.Now()
				if err := d.set(ctx, "ALLOWED_IPS="+d.spec.Allow, "ACME_DIRECTORY=https://"+d.authority.at(issuerPorts[0])+"/dir", "SSL_CERT_DIR="+rootsDir, "WEBHOOK_URL="+hook); err != nil {
					return nil, err
				}
				facts, err := arrives(false)
				if err != nil {
					return nil, err
				}
				return facts, d.until(ctx, d.Time.Ready, "connection before the renewal", func() (err error) {
					held.held, held.before, _, _, err = open(ctx, d.peer, d.Dial, password)
					return err
				})
			}},
		}, d.renewal(ctx, &held, &password, &system, restart)...))
	case Production:
		return d.follow([]task{deploy,
			{"The certificate arrives without a TLS setting", func() (map[string]string, error) { return arrives(false) }},
			closed, login, refuse,
		})
	case Long:
		l := d.state.Long
		password, before, system = d.kept.Password, l.Before, l.Before["system_id"]
		if err := d.restored(); err != nil {
			return err
		}
		return d.follow(append([]task{
			{deploy.name, func() (map[string]string, error) {
				if d.book.App.State == reliability.Planned {
					return deploy.do()
				}
				return nil, d.until(ctx, d.Time.Ready, "live app", func() error { return d.same(ctx) })
			}},
			{"The certificate arrives without a TLS setting", func() (map[string]string, error) {
				known := !began.IsZero()
				if !known { // A process from before deployed the app.
					began = time.Now()
				}
				facts, err := arrives(false)
				if err != nil {
					return nil, err
				}
				if !known {
					delete(facts, firstCertificate)
				}
				return facts, d.first()
			}},
			{closed.name, func() (map[string]string, error) {
				facts, err := closed.do()
				if err != nil {
					return nil, err
				}
				l.Before = map[string]string{}
				for _, k := range []string{"system_id", "fingerprint", "started", "issued"} { // The list has the address of this computer.
					l.Before[k] = before[k]
				}
				l.Renewal.First, err = moment(before["issued"])
				return facts, err
			}},
			login, refuse,
		}, d.selfRenewal(ctx, &password)...))
	}
	return d.follow([]task{deploy,
		{"A client gets the self-signed certificate", func() (map[string]string, error) {
			if err := d.address(ctx); err != nil {
				return nil, err
			}
			return nil, d.until(ctx, d.Time.Ready, "access with the self-signed certificate", func() error {
				o, trusted, shown, _ := d.sight(ctx)
				switch {
				case trusted:
					return stop("the server has a certificate of an authority, but the app has no port 80")
				case o != AsksPassword || !selfSigned(shown[0]):
					return platform.Plain("the last answer of the address: " + string(o))
				}
				d.peer = d.pin(shown[0])
				return nil
			})
		}},
		{"No request to an authority, and port 80 is closed in the container", func() (_ map[string]string, err error) {
			if before, err = d.settled(ctx, system); err != nil {
				return nil, err
			}
			system = before["system_id"]
			if before["asked"] != "never" || before["issued"] != "never" {
				return nil, stop("the image asked an authority without port 80")
			}
			return map[string]string{"system_id": system, "last_request": "never"}, nil
		}},
		{"The log says how to add port 80", func() (map[string]string, error) {
			return nil, d.until(ctx, d.Time.Ready, "line in the log", func() error {
				for word, text := range map[string]string{"MP614": "[magic] WARNING MP614:", "Anycast": "[magic] - Add port 80 to the Anycast endpoint."} {
					if found, err := d.said(ctx, word, text); err != nil || len(found) == 0 {
						return errors.Join(err, platform.Plain("the log does not have: "+text))
					}
				}
				return nil
			})
		}},
		login,
		{"Still no request after a minute", quiet},
	})
}

// noStop compares the times in the container. A new start for the certificate would be
// later than the file.
func noStop(got map[string]string) error {
	started, one := strconv.ParseFloat(got["started"], 64)
	issued, two := strconv.ParseFloat(got["issued"], 64)
	if one != nil || two != nil || started >= issued {
		return stop("Postgres started after the certificate arrived, or a time is missing")
	}
	return nil
}

// unchanged wants the same certificate and the same last request.
func unchanged(before, after map[string]string) error {
	for _, k := range []string{"fingerprint", "asked", "issued"} {
		if before[k] == "" || after[k] != before[k] {
			return stop("there was a new request or a new certificate: " + k)
		}
	}
	return nil
}

// same proves the exact app and its volume. Its endpoint is the subject of address.
func (d *Driver) same(ctx context.Context) error {
	if there, err := d.find(ctx); err != nil || !there {
		return errors.Join(err, platform.Plain("the app is not in the list"))
	}
	check := d.exact
	if len(d.state.Ports) > 0 {
		check = d.bare
	}
	err := check(ctx)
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
	err = d.until(ctx, d.Time.Ready, "state in the container", func() (err error) {
		if got, err = d.look(ctx); err != nil {
			return err
		}
		return check(got)
	})
	return got, err
}

func (d *Driver) look(ctx context.Context) (map[string]string, error) {
	if err := d.same(ctx); err != nil {
		return nil, err
	}
	d.planned = [][]string{d.execArgs(stateScript)}
	got, err := d.facts(ctx, stateScript)
	if err == nil && !digits.MatchString(got["system_id"]) {
		err = platform.Plain("the database has no identity yet")
	}
	return got, err
}

// settled is the state with the certificate: the one from outside, the planned rules, and
// no port 80. Without a known database, it accepts the one that it finds.
func (d *Driver) settled(ctx context.Context, system string) (map[string]string, error) {
	return d.inside(ctx, func(got map[string]string) error {
		list := map[string]string{}
		for k, v := range got {
			if strings.HasPrefix(k, "rule_") {
				list[k] = v
			}
		}
		switch {
		case system != "" && got["system_id"] != system:
			return stop("this is a different database")
		case got["fingerprint"] != d.peer.Print, !maps.Equal(list, rules(d.spec.Allow)):
			return platform.Plain("Postgres does not use the certificate and the list yet")
		case got["port80"] != "closed":
			return platform.Plain("port 80 is open in the container")
		}
		return nil
	})
}

// sendRoots writes one root at a time. host.Process sends a script above 1024 bytes in parts.
func (d *Driver) sendRoots(ctx context.Context) error {
	n, roots := 0, stagingRoots
	if len(d.roots) > 0 {
		roots = d.roots
	}
	for b, rest := pem.Decode(roots); b != nil; b, rest = pem.Decode(rest) {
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

// endpoint is the only one of the app. The platform permits one Anycast endpoint for each
// app, and "apps endpoints add" knows only one port, so the file has it from the start. The
// database is safe without ALLOWED_IPS: Postgres then listens only on localhost.
func (d *Driver) endpoint() []map[string]any {
	var ports []map[string]int
	for _, p := range d.ports() {
		ports = append(ports, map[string]int{"public": p, "container": p})
	}
	return []map[string]any{{"type": anycast, "name": "outside", "ssl": false, "ports": ports}}
}

// settings are those of the first start. Without ACME_DIRECTORY, the image asks the
// production directory, so only the case for it, and the one without port 80, leave it out.
func (d *Driver) settings() map[string]any {
	env := map[string]any{"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD", "BACKUPS": "off"}
	if d.Case == Production || d.Case == NoPort80 || d.Case == Long {
		env["ALLOWED_IPS"] = d.spec.Allow
	} else {
		env["ACME_DIRECTORY"] = noDirectory
	}
	return env
}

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
		address, err := x.address(uint16(d.ports()[0]))
		if err != nil {
			return errors.Join(d.saveState(), err)
		}
		if e.Address == "" {
			e.ID, e.State, e.Address = x.ID, reliability.Owned, address
			if err := d.saveState(); err != nil {
				return err
			}
		}
		if problems := x.problems(d.container(), mapped(d.ports())); len(problems) > 0 {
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

// set merges settings into those of the app, in one step. The address of this computer is
// only in the file, and never an argument.
func (d *Driver) set(ctx context.Context, lines ...string) error {
	file := filepath.Join(d.dir, privateDir, "acme.env")
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(file)
	args := []string{"apps", "env", "push", file, "--id", d.book.App.ID, "--container", database, "--profile", d.book.Config.Profile, "--output", "json"}
	d.planned = [][]string{args}
	err := d.change(ctx, emptyDir, args)
	d.planned = nil
	return err
}

// authorities are the ones that a client trusts: those of the system, or those of staging.
func (d *Driver) authorities() (*x509.CertPool, error) {
	text := d.roots
	if len(text) == 0 {
		if d.Case != Staging && d.Case != Domain {
			return x509.SystemCertPool()
		}
		text = stagingRoots
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(text)
	return roots, nil
}

// host is the name that a client checks.
func (d *Driver) host() string {
	if d.name != "" {
		return d.name
	}
	return d.state.Endpoint.Address
}

func (d *Driver) postgres() string {
	return net.JoinHostPort(d.state.Endpoint.Address, strconv.Itoa(port))
}

// pin is a client that trusts exactly this certificate. A self-signed one has the address
// only if the image can ask an authority, so the client then checks a name that it has.
func (d *Driver) pin(c *x509.Certificate) peer {
	name, roots := d.host(), x509.NewCertPool()
	if c.VerifyHostname(name) != nil && len(c.DNSNames) > 0 {
		name = c.DNSNames[0]
	}
	roots.AddCert(c)
	return peer{Address: d.postgres(), Name: name, Print: witness.Fingerprint(c.Raw), Roots: roots}
}

func selfSigned(c *x509.Certificate) bool {
	return c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) == nil
}

// sight looks at the certificate that the server shows, and then knocks as a client that
// trusts exactly this one. So the refusal is always the one of the server. It has no
// password. trusted tells that an authority of the case signed the certificate, and that it
// has the name.
func (d *Driver) sight(ctx context.Context) (o Outcome, trusted bool, shown []*x509.Certificate, err error) {
	ctx, cancel := context.WithTimeout(ctx, connectTime)
	defer cancel()
	conn, err := d.Dial(ctx, "tcp4", d.postgres())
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
	roots, err := d.authorities()
	if err != nil {
		return Unknown, false, nil, err
	}
	secure := tls.Client(conn, &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: d.host()})
	err = secure.HandshakeContext(ctx)
	if wrong, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		shown = wrong.UnverifiedCertificates
	} else if err != nil {
		return Unknown, false, nil, err
	} else {
		trusted, shown = true, secure.ConnectionState().PeerCertificates
	}
	if print := witness.Fingerprint(shown[0].Raw); !slices.Contains(d.state.Shown, print) {
		d.state.Shown = append(d.state.Shown, print)
		if err := d.saveState(); err != nil {
			return Unknown, trusted, shown, err
		}
	}
	o, _, err = d.pin(shown[0]).Knock(ctx, d.Dial, true)
	return o, trusted, shown, err
}

// arrive looks all the time until the certificate is there. Before it, the list already
// applies, with the self-signed one: a client logs in, and trusts only what the server
// shows. With "self", this login is necessary. The times are seconds after began.
func (d *Driver) arrive(ctx context.Context, began time.Time, password, system string, self bool) (map[string]string, error) {
	seen, first, open80, limit, early := map[string]int{}, map[string]int{}, 0, firstMinutes*d.minute(), ""
	if d.Case == Renewal { // Here the first request is only the start of the test.
		limit = pauseMinutes * d.minute()
	}
	var chain []*x509.Certificate
	facts := func() map[string]string {
		f := map[string]string{"port_80_answered": strconv.Itoa(open80), "login_with_self_signed": strconv.FormatBool(early != "")}
		if early != "" {
			f[earlyStart] = early
		}
		for k, n := range seen {
			f["looks_"+k] = fmt.Sprintf("%d, first after %d s", n, first[k])
		}
		return f
	}
	var passed time.Duration
	for {
		// A short limit, because an address without a way to the pod does not answer.
		short, cancel := context.WithTimeout(ctx, 4*time.Second)
		o, trusted, shown, _ := d.sight(short)
		cancel()
		passed = time.Since(began)
		kind := "without_certificate"
		if trusted {
			kind = "with_authority"
		} else if shown != nil {
			kind = "with_other"
			if selfSigned(shown[0]) {
				kind = "with_self_signed"
			}
		}
		if early == "" && o == AsksPassword && kind == "with_self_signed" {
			s, _, _, err := login(ctx, d.pin(shown[0]), d.Dial, password)
			if err == nil && (system == "" || s.system == system) {
				early = s.started
			}
		}
		kind = string(o) + "_" + kind
		if seen[kind]++; seen[kind] == 1 {
			first[kind] = int(passed.Seconds())
		}
		if ctx.Err() != nil || passed > limit {
			return facts(), platform.Plain("no certificate of the authority in " + limit.String())
		}
		if o == AsksPassword && trusted {
			chain = shown
			break
		}
		if text, _ := d.get80(ctx, "/"); text != "" {
			open80++
		}
		select {
		case <-ctx.Done():
		case <-time.After(d.Time.Poll / 20):
		}
	}
	got := facts()
	if self && early == "" {
		return got, platform.Plain("no client logged in before the certificate, so nothing proves this access")
	}
	more, err := d.accept(chain)
	maps.Copy(got, more)
	got[firstCertificate] = strconv.Itoa(int(passed.Seconds()))
	return got, err
}

// firstCertificate is the fact with the time to the first certificate. The list of the live
// tests reads it.
const firstCertificate = "first_certificate_seconds"

// earlyStart is the fact with the start of Postgres at the login with the self-signed certificate.
const earlyStart = "postgres_start_at_first_login"

// arriveInside waits for the certificate on the volume, because nobody outside can see it.
func (d *Driver) arriveInside(ctx context.Context, began time.Time) (map[string]string, error) {
	var passed time.Duration
	limit := firstMinutes * d.minute()
	err := d.until(ctx, limit, "certificate of the authority", func() error {
		if o, _, _, _ := d.sight(ctx); o != Unreachable {
			return stop("somebody answers on port 5432 without ALLOWED_IPS: " + string(o))
		}
		got, err := d.look(ctx)
		if passed = time.Since(began); err == nil && got["issued"] == "never" {
			err = platform.Plain("the volume has no certificate")
		}
		return err
	})
	if err == nil && passed > limit {
		err = platform.Plain("no certificate of the authority in " + limit.String())
	}
	return map[string]string{firstCertificate: strconv.Itoa(int(passed.Seconds())), "port_5432_without_ALLOWED_IPS": "closed"}, err
}

// accept makes this certificate the only one that a client accepts from now on.
func (d *Driver) accept(chain []*x509.Certificate) (map[string]string, error) {
	leaf := chain[0]
	var names []string
	for _, a := range leaf.IPAddresses {
		names = append(names, a.String())
	}
	if names = append(names, leaf.DNSNames...); len(names) != 1 || names[0] != d.host() {
		return nil, stop("the certificate has other names than the app")
	}
	roots, err := d.authorities()
	if err != nil {
		return nil, err
	}
	var public []byte
	for _, c := range chain {
		public = append(public, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	life := leaf.NotAfter.Sub(leaf.NotBefore)
	d.peer = peer{Address: d.postgres(), Name: d.host(), Print: witness.Fingerprint(leaf.Raw), Roots: roots}
	return map[string]string{"issuer": leaf.Issuer.CommonName, "fingerprint": d.peer.Print, "valid_hours": fmt.Sprintf("%.0f", life.Hours()),
		"renewal_not_before": leaf.NotAfter.Add(-life / 2).UTC().Format(time.RFC3339)}, os.WriteFile(filepath.Join(d.dir, "evidence/chain.pem"), public, 0o600)
}

// shut5432 wants several looks at a closed port. Without ALLOWED_IPS, one answer is wrong.
func (d *Driver) shut5432(ctx context.Context) error {
	looks := 0
	return d.until(ctx, d.Time.Ready, "closed port 5432", func() error {
		o, _, _, err := d.sight(ctx)
		if o != Unreachable {
			return stop("somebody answers on port 5432 without ALLOWED_IPS: " + string(o))
		}
		if !closed(o, err) {
			looks = 0
			return platform.Plain("this computer has a problem with the network")
		}
		if looks++; looks < d.Time.Looks {
			return platform.Plain("too few looks")
		}
		return nil
	})
}

// said returns the different lines of the log with this text. word is for the search.
func (d *Driver) said(ctx context.Context, word, text string) (found []string, err error) {
	args := d.logArgs(word)
	d.planned = [][]string{args}
	reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
	var v any
	if err != nil || reply.Code != 0 || json.Unmarshal(reply.Out, &v) != nil {
		return nil, errors.Join(err, platform.Plain("the log has no answer"))
	}
	return linesWith(v, text), nil
}

// linesWith returns the different lines with this text in all texts of an answer.
func linesWith(v any, text string) (found []string) {
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			for line := range strings.Lines(v) {
				if line = strings.TrimSpace(line); strings.Contains(line, text) && !slices.Contains(found, line) {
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
	return found
}

// reasons reads why requests of the image failed. The message of the image never has a text
// of the authority, and the result refuses an address of a client.
func (d *Driver) reasons(ctx context.Context) string {
	found, err := d.said(ctx, "reason", "[magic] - The reason:")
	if err != nil {
		return "unknown, because the log has no answer"
	}
	if len(found) == 0 {
		return "none in the log"
	}
	return strings.Join(found, " | ")
}

// silentACME proves that the address does not show a certificate of the run any more.
func (d *Driver) silentACME(ctx context.Context) error {
	shown, looks := slices.Clone(d.state.Shown), 0
	return d.until(ctx, d.Time.Gone, "proof that the public address is closed", func() error {
		o, _, now, err := d.sight(ctx)
		other := len(shown) > 0 && now != nil && !slices.Contains(shown, witness.Fingerprint(now[0].Raw))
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
