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

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

const (
	issuerID, issuerIP = "ISSUER", "4.4.4.4"
	hookSecret         = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	simulatedGo        = "docker.io/library/golang:simulated@sha256:cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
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

func (f *renewalFake) issuerThere() bool {
	return slices.ContainsFunc(f.apps, func(a *fakeApp) bool { return a.id == issuerID })
}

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
		switch f.fault {
		case "no alert", "only an old alert":
		case "alert of an own certificate":
			f.events = append(f.events, "certificate_failed_MP607")
		default:
			f.events = append(f.events, alert)
		}
	case f.renewed == 0 && f.fault != "no renewal" && f.fault != "no plan files":
		if f.fault == "only an old alert" {
			f.events = append(f.events, alert)
		}
		renew(6 * time.Second) // It must end during the run.
		if f.fault == "Postgres stops for the renewal" {
			f.clock++
			f.begin(f.clock)
		}
	case !f.away && f.failed == 1 && f.renewed == 1 && f.fault != "no request after the return":
		renew(time.Hour)
	}
}

func (f *renewalFake) Run(ctx context.Context, dir string, args []string) (host.Reply, error) {
	call, script := strings.Join(args, " "), args[len(args)-1]
	is := func(words string) bool { return strings.HasPrefix(call, words) }
	f.mu.Lock()
	f.tick()
	mine := slices.Contains(args, issuerID)
	answer := func(out string, code int) (host.Reply, error) {
		defer f.mu.Unlock()
		f.calls = append(f.calls, call)
		return host.Reply{Out: []byte(out), Code: code}, ctx.Err()
	}
	framed := func(out string) (host.Reply, error) { return answer(begin+"\n"+out+"\n@tls exit=0\n", 0) }
	file := func(text string) (host.Reply, error) {
		var lines []string
		for part := range slices.Chunk([]byte(hex.EncodeToString([]byte(text))), 100) {
			lines = append(lines, fmt.Sprintf("part_%d=%s", len(lines)+1, part))
		}
		return framed(strings.Join(lines, "\n"))
	}
	switch {
	case is("apps deploy --container " + issuer):
		settings, _ := os.ReadFile(filepath.Join(dir, "bunny.jsonc"))
		name := regexp.MustCompile(`"app":\s*\{\s*"name": "([^"]+)"`).FindSubmatch(settings)
		if name == nil || !strings.Contains(string(settings), simulatedGo) || strings.Contains(string(settings), "volumes") {
			return answer(hunter, 1)
		}
		region := regexp.MustCompile(`"regions": \[\s*"([A-Z]+)"\s*\]`).FindSubmatch(settings)
		if region == nil {
			return answer(hunter, 1)
		}
		f.regions = append(f.regions, string(region[1]))
		f.apps = append(f.apps, &fakeApp{id: issuerID, region: string(region[1]), name: string(name[1]), endpoints: []string{"endpoint-issuer"}})
		return answer(hunter, 0)
	case mine && is("apps show"):
		_, digest, _ := strings.Cut(simulatedGo, "@")
		runs := f.apps[1].region
		if f.fault == "the authority runs elsewhere" {
			runs = "DE"
		}
		return answer(text(object{"id": issuerID, "name": f.apps[1].name, "containerInstances": []object{{"podId": "pod-issuer"}},
			"containerTemplates": []object{{"name": issuer, "imageDigest": digest, "imageRegistryId": "7"}},
			"regionSettings":     object{"allowedRegionIds": []string{f.apps[1].region}, "requiredRegionIds": []string{f.apps[1].region}},
			"overview":           object{"regions": []object{{"region": runs, "pods": []object{{"name": "pod-issuer"}}}}}}))
	case mine && is("apps endpoints list") && f.issuerThere() && len(f.apps[1].endpoints) > 0:
		return answer(text([]object{{"id": "endpoint-issuer", "container": issuer, "name": issuer, "type": anycast, "ssl": nil,
			"host": issuerIP + ":14000", "ports": "14000\u219214000, 14001\u219214001"}}))
	case mine && is("apps delete") && f.fault == "the authority stays":
		return answer(hunter, 0)
	case mine && is("apps console"):
		switch {
		case strings.Contains(script, "echo part="):
			f.parts++
			return framed(regexp.MustCompile(`part=[0-9]+`).FindString(script))
		case strings.Contains(script, "echo started=yes"):
			f.runs = f.parts > 0 && strings.Contains(script, "-address "+issuerIP+" -only "+public+" -life 5m' ")
			return framed("started=yes")
		case strings.Contains(script, "trust.pem") && f.runs:
			return file(f.root)
		case strings.Contains(script, "cat /root/run/path") && f.runs:
			return file(hookSecret)
		case strings.Contains(script, "tail -c 60000 log"):
			return file("SIMULATED authority for " + first + " and " + hookSecret)
		case strings.Contains(script, "pkill -USR"):
			state := "open"
			if f.away = strings.Contains(script, "-USR1"); f.away {
				state = "closed"
			}
			return framed(fmt.Sprintf("directory=%s\nevents=%d", state, len(f.events)))
		case strings.Contains(script, "event_%d"):
			var lines []string
			for i, e := range f.events {
				lines = append(lines, fmt.Sprintf("event_%d=%s", i+1, e))
			}
			return framed(strings.Join(lines, "\n"))
		}
		return answer(hunter, 1)
	case is("apps console") && strings.Contains(script, "plan-*.json"):
		if f.fault == "no plan files" {
			return answer(hunter, 1)
		}
		return file(`{"failures": 1}`)
	case is("apps console") && strings.Contains(script, "echo way=open"):
		if f.fault == "no way to the authority" || !f.runs || !strings.Contains(script, issuerIP+":14000 "+issuerIP+":14001") {
			return answer(begin+"\n@tls exit=1\n", 0)
		}
		return framed("way=open")
	}
	f.mu.Unlock()
	got, err := f.acmeFake.Run(ctx, dir, args)
	f.mu.Lock()
	defer f.mu.Unlock()
	if is("apps restart") && f.fault == "self-signed after the restart" {
		f.use(f.sign(false, public, time.Hour))
	}
	return got, err
}

func (f *renewalFake) dial(ctx context.Context, network, address string) (net.Conn, error) {
	f.mu.Lock()
	f.tick()
	open := f.issuerThere() && f.runs || f.fault == "the port of the authority stays open"
	f.mu.Unlock()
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
	d.CLI, d.Dial, d.roots = r, r.dial, nil
	switch f.fault {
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
			if slices.ContainsFunc(f.apps, func(a *fakeApp) bool { return a.volume != "" }) {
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
		if text, err := os.ReadFile(filepath.Join(d.dir, "evidence", name)); err != nil || !strings.Contains(string(text), want) {
			t.Errorf("%s: %q %v", name, text, err)
		}
	}
	clean(t, f.fake, d)
}

// TestAuthorityElsewhere has an authority in a different region than the one of the run.
func TestAuthorityElsewhere(t *testing.T) {
	f, d := newACME(t, Renewal, "the authority runs elsewhere")
	d.Time.Ready = time.Second
	if s, err := d.Run(t.Context(), root(t), spec(t)); err == nil || !strings.Contains(err.Error(), "runs in a different region than ES") || s.Cleanup != "complete" {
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
				ledgers, _ := filepath.Glob(filepath.Join(dead, "*", ledgerFile))
				if len(ledgers) != 2 {
					t.Errorf("%d ledgers", len(ledgers))
				}
				for _, l := range ledgers {
					again := &Driver{CLI: d.CLI, Class: d.Class, Time: d.Time, Dial: d.Dial, Log: func(string) {}}
					if err := again.Cleanup(t.Context(), filepath.Dir(l)); err != nil {
						t.Error(err)
					}
				}
				if len(f.apps) != 1 {
					t.Errorf("left: %d apps", len(f.apps)-1)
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
		if _, err := d.Run(t.Context(), root(t), s); err == nil || len(f.calls) > 0 {
			t.Errorf("%s: %v and %q", what, err, f.calls)
		}
	}
}

// gone proves the end of the second app, if the run made its folder.
func gone(t *testing.T, d *Driver, s Summary) {
	t.Helper()
	if d.authority != nil && (s.Authority == nil || !s.Authority.Closed || s.Authority.App.State != reliability.Gone && s.Authority.App.State != reliability.Planned) {
		t.Errorf("the authority: %+v", s.Authority)
	}
}
