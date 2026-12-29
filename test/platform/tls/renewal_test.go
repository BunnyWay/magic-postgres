package tls

import (
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

const (
	issuerIP    = "4.4.4.4"
	hookSecret  = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	simulatedGo = "docker.io/library/golang:simulated@sha256:cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
)

// renewalFake adds the app of the authority to acmeFake. Its certificates change when the
// steps need it, and not after a time, so a slow computer does no harm.
type renewalFake struct {
	*acmeFake
	root   string
	sign   func(signed bool, host string, life time.Duration) (certificate, key string)
	parts  int
	runs   bool
	events []string
	// away tells that the directory is closed. The others count the renewals and the failures.
	away            bool
	renewed, failed int
	// before has the logins at the first certificate. The renewal waits for one more.
	before int
}

func (f *renewalFake) issuerThere() bool { return f.find(issuer) != nil }

// tick is one look of the image at its plan.
func (f *renewalFake) tick() {
	renew := func(life time.Duration) {
		f.renewed++
		f.use(f.sign(true, public, life))
		f.clock++
		f.asked, f.issued = f.clock, f.clock
	}
	if f.issued == 0 {
		f.before = f.logins
	}
	switch {
	case f.issued == 0 || f.logins == f.before || !f.issuerThere():
	case f.away && f.failed == 0:
		f.failed++
		switch f.Fault {
		case "no alert", "only an old alert":
		case "alert of an own certificate":
			f.events = append(f.events, "certificate_failed_MP607")
		default:
			f.events = append(f.events, alert)
		}
	case f.renewed == 0 && f.Fault != "no renewal" && f.Fault != "no plan files":
		if f.Fault == "only an old alert" {
			f.events = append(f.events, alert)
		}
		renew(6 * time.Second) // It must end during the run.
		if f.Fault == "Postgres stops for the renewal" {
			f.clock++
			f.begin(f.clock)
		}
	case !f.away && f.failed == 1 && f.renewed == 1 && f.Fault != "no request after the return":
		renew(time.Hour)
	}
}

// Run gives the image a look at its plan before each command.
func (f *renewalFake) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	f.Mu.Lock()
	f.tick()
	kept := f.find(issuer)
	f.Mu.Unlock()
	reply, err := f.fake.Run(ctx, dir, args)
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if f.Fault == "the authority stays" && kept != nil && !f.issuerThere() {
		f.Apps = append(f.Apps, kept.App)
	}
	return reply, err
}

func (f *renewalFake) deployed(dir string, app, before *standin.App) {
	if _, ok := app.Containers[issuer]; !ok {
		if f.acmeFake.deployed(dir, app, before); before != nil && f.Fault == "self-signed after the restart" && f.issued > 0 {
			f.use(f.sign(false, public, time.Hour))
		}
		return
	}
	if app.Containers[issuer].Image != simulatedGo || len(app.Volumes) > 0 {
		f.t.Error("the authority has a different image, or a volume")
	}
	a := &fakeApp{App: app}
	f.inApp[app.ID] = a
	a.Endpoints, a.ports = planned(app, issuer)
	a.Endpoints[0]["host"] = issuerIP + ":14000"
	if f.Fault == "the authority runs elsewhere" {
		a.Runs = "XX"
	}
	f.double(app)
}

func (f *renewalFake) console(app *standin.App, container, script string) (string, int) {
	framed := func(out string) (string, int) { return begin + "\n" + out + "\n@tls exit=0\n", 0 }
	file := func(text string) (string, int) {
		var lines []string
		for part := range slices.Chunk([]byte(hex.EncodeToString([]byte(text))), 100) {
			lines = append(lines, fmt.Sprintf("part_%d=%s", len(lines)+1, part))
		}
		return framed(strings.Join(lines, "\n"))
	}
	switch is := func(part string) bool { return strings.Contains(script, part) }; {
	case container == issuer && is("echo part="):
		f.parts++
		return framed(regexp.MustCompile(`part=[0-9]+`).FindString(script))
	case container == issuer && is("echo started=yes"):
		f.runs = f.parts > 0 && is("-address "+issuerIP+" -only "+public+" -life 5m' ")
		return framed("started=yes")
	case container == issuer && is("trust.pem") && f.runs:
		return file(f.root)
	case container == issuer && is("cat /root/run/path") && f.runs:
		return file(hookSecret)
	case container == issuer && is("tail -c 60000 log"):
		return file("SIMULATED authority for " + first + " and " + hookSecret)
	case container == issuer && is("pkill -USR"):
		state := "open"
		if f.away = is("-USR1"); f.away {
			state = "closed"
		}
		return framed(fmt.Sprintf("directory=%s\nevents=%d", state, len(f.events)))
	case container == issuer && is("event_%d"):
		var lines []string
		for i, e := range f.events {
			lines = append(lines, fmt.Sprintf("event_%d=%s", i+1, e))
		}
		return framed(strings.Join(lines, "\n"))
	case container == issuer, is("plan-*.json") && f.Fault == "no plan files":
		return hunter, 1
	case is("plan-*.json"):
		return file(`{"failures": 1}`)
	case is("echo way=open"):
		if f.Fault == "no way to the authority" || !f.runs || !is(issuerIP+":14000 "+issuerIP+":14001") {
			return begin + "\n@tls exit=1\n", 0
		}
		return framed("way=open")
	}
	return f.acmeFake.console(app, container, script)
}

func (f *renewalFake) dial(ctx context.Context, network, address string) (net.Conn, error) {
	f.Mu.Lock()
	f.tick()
	open := f.issuerThere() && f.runs || f.Fault == "the port of the authority stays open"
	f.Mu.Unlock()
	if strings.HasPrefix(address, issuerIP+":") {
		if !open {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		client, server := net.Pipe()
		server.Close()
		return client, nil
	}
	return f.acmeFake.dial(ctx, network, address)
}

// withAuthority gives the case renewal its second app.
func withAuthority(t *testing.T, f *acmeFake, d *Driver) *renewalFake {
	r := &renewalFake{acmeFake: f}
	r.root, r.sign = newAuthority(t)
	certificate, key := r.sign(true, public, time.Hour)
	f.ready = [2]string{certificate, key}
	r.Deployed, r.Console = r.deployed, r.console
	d.CLI, d.Dial, d.roots = r, r.dial, nil
	switch f.Fault {
	case "no renewal", "no plan files", "no alert", "only an old alert", "alert of an own certificate", "no request after the return":
		d.oneMinute = 300 * time.Millisecond
	case "no way to the authority", "self-signed after the restart", "the authority stays", "the port of the authority stays open":
		d.Time.Ready, d.Time.Gone = 3*time.Second, 2*time.Second
	}
	return r
}

// TestAuthorityStays shows that a result is good only if the second app is gone too.
func TestAuthorityStays(t *testing.T) {
	for fault, want := range map[string]string{"the authority stays": "NOT REMOVED", "the port of the authority stays open": "port 14000 is open"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			f, d := newACME(t, Renewal, fault)
			s, err := d.Run(t.Context(), root(t), spec(t))
			if err == nil || !strings.Contains(err.Error(), want) || s.Result != Fail || s.Cleanup != "incomplete" || !s.Ledger.Closed {
				t.Fatalf("%+v %v", s, err)
			}
			if f.app() != nil {
				t.Error("the database stays")
			}
		})
	}
}

// TestRenewalKeeps saves the log and the plan files before the cleanup deletes them.
func TestRenewalKeeps(t *testing.T) {
	f, d := newACME(t, Renewal, "no renewal")
	if s, err := d.Run(t.Context(), root(t), spec(t)); err == nil || strings.Contains(err.Error(), "is not complete") || s.Cleanup != "complete" {
		t.Fatalf("%+v %v", s, err)
	}
	for name, want := range map[string]string{"plans.txt": `{"failures": 1}`, "image-log.json": "LOG:  could not load the certificate of ADDRESS",
		"authority-log.txt": "SIMULATED authority for ADDRESS and SECRET"} {
		if text, err := os.ReadFile(filepath.Join(d.Dir, "evidence", name)); err != nil || !strings.Contains(string(text), want) {
			t.Errorf("%s: %q %v", name, text, err)
		}
	}
	clean(t, f.fake, d)
}

// TestAuthorityElsewhere has an authority in a different region than the one of the run.
func TestAuthorityElsewhere(t *testing.T) {
	f, d := newACME(t, Renewal, "the authority runs elsewhere")
	d.Time.Ready = time.Second
	if s, err := d.Run(t.Context(), root(t), spec(t)); err == nil || !strings.Contains(err.Error(), "runs in a different region than ") || s.Cleanup != "complete" {
		t.Fatalf("%+v %v", s, err)
	}
	clean(t, f.fake, d)
}

// TestRenewalAfterKill cleans up with only the folders of a dead run.
func TestRenewalAfterKill(t *testing.T) {
	for _, at := range []string{"# Deploy the app with its endpoint", "# The authority stops"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			f, d := newACME(t, Renewal, "")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			dir, dead := root(t), root(t)
			d.Log = func(line string) {
				if !strings.HasPrefix(line, at) {
					return
				}
				cancel()
				if err := os.CopyFS(dead, os.DirFS(dir)); err != nil {
					t.Error(err)
				}
				ledgers, _ := filepath.Glob(filepath.Join(dead, "*", base.LedgerFile))
				if len(ledgers) != 2 {
					t.Errorf("%d ledgers", len(ledgers))
				}
				for _, l := range ledgers {
					again := &Driver{CLI: d.CLI, Class: d.Class, Time: d.Time, Dial: d.Dial, Log: func(string) {}}
					if err := again.Cleanup(t.Context(), filepath.Dir(l)); err != nil {
						t.Error(err)
					}
				}
				if left, _ := f.Left(); len(left) > 0 {
					t.Errorf("left: %q", left)
				}
			}
			if _, err := d.Run(ctx, dir, spec(t)); err == nil {
				t.Error("the run did not stop")
			}
		})
	}
}

// TestAuthorityInput starts nothing without the parts of the authority.
func TestAuthorityInput(t *testing.T) {
	for what, change := range map[string]func(*Authority){
		"image without a digest": func(a *Authority) { a.Image = "docker.io/library/golang:1" },
		"different image":        func(a *Authority) { a.Image = strings.Replace(a.Image, "golang", "other", 1) },
		"registry":               func(a *Authority) { a.Registry = "" },
		"source":                 func(a *Authority) { a.Source = "" },
	} {
		f, d := newACME(t, Renewal, "")
		s := spec(t)
		change(&s.Authority)
		if _, err := d.Run(t.Context(), root(t), s); err == nil || len(f.Calls) > 0 {
			t.Errorf("%s: %v and %q", what, err, f.Calls)
		}
	}
}

// gone proves the end of the second app, if the run made its folder.
func gone(t *testing.T, d *Driver, s Summary) {
	t.Helper()
	if d.authority != nil && (s.Authority == nil || !s.Authority.Closed || s.Authority.App.State != base.Gone && s.Authority.App.State != base.Planned) {
		t.Errorf("the authority: %+v", s.Authority)
	}
}
