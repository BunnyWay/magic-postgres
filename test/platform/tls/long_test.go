package tls

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

// longFake adds the renewal by the image to acmeFake. It comes after some looks, and not after
// a time, so a slow computer does no harm.
type longFake struct {
	*acmeFake
	sign func(signed bool, host string, life time.Duration) (certificate, key string)
	// earlier is a certificate from before the first one.
	earlier [2]string
	// before has the logins at the first certificate. The wait begins after one more.
	before, waited int
	renewed        bool
	next           string // The new certificate.
	// atWait gets the number of each look of the wait, before its answer.
	atWait func(look int)
	// broken tells that the CLI has a problem now.
	broken bool
	// late counts the looks after the renewal.
	late int
}

// moved is a new address of the client.
const moved = "9.9.9.10"

// look counts the looks of the wait, and renews at the fourth one.
func (f *longFake) look() {
	f.waited++
	if f.atWait != nil {
		f.atWait(f.waited)
	}
	switch f.Fault {
	case "new address":
		f.source, f.more = moved, []string{`FATAL:  no pg_hba.conf entry for host "` + moved + `", user "postgres"`}
	case "new start in the wait":
		f.clock++
		f.begin(f.clock)
	}
	if f.waited != 4 || f.Fault == "never renews" {
		return
	}
	f.renewed = true
	f.clock++
	f.asked, f.issued = f.clock, f.clock
	switch f.Fault {
	case "same certificate":
		return
	case "earlier certificate":
		f.use(f.earlier[0], f.earlier[1])
		return
	case "late renewal":
		f.issued = 1 << 32 // Later than each limit.
	case "port 80 outside":
		f.listens = "open"
	case "port 80 inside":
		f.door = true
	}
	next, key := f.sign(f.Fault != "refused", public, 30*time.Minute)
	f.next = next
	f.use(next, key)
}

func (f *longFake) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	call, script := strings.Join(args, " "), args[len(args)-1]
	f.Mu.Lock()
	console := strings.HasPrefix(call, "apps console")
	if console && strings.Contains(script, stateScript) && f.issued > 0 && f.logins > f.before && !f.renewed && f.app() != nil {
		f.look()
	} else if console && f.renewed && f.Fault == "new start" && f.started < f.issued { // Only after the look that ends the wait.
		f.clock++
		f.begin(f.clock)
	}
	if console && f.renewed && strings.Contains(script, stateScript) {
		f.late++
	}
	broken := f.broken
	f.Mu.Unlock()
	if broken {
		return base.Reply{}, errors.New("SIMULATED problem of the network")
	}
	return f.fake.Run(ctx, dir, args)
}

func (f *longFake) console(app *standin.App, container, script string) (string, int) {
	if strings.Contains(script, "plan-*.json") {
		return begin + "\npart_1=" + hex.EncodeToString([]byte(`{"failures": 1}`)) + "\n@tls exit=0\n", 0
	}
	return f.acmeFake.console(app, container, script)
}

func (f *longFake) dial(ctx context.Context, network, address string) (net.Conn, error) {
	f.Mu.Lock()
	if f.issued == 0 {
		f.before = f.logins
	}
	f.Mu.Unlock()
	return f.acmeFake.dial(ctx, network, address)
}

// withWait gives the case production-renewal its renewal.
func withWait(t *testing.T, f *acmeFake, d *Driver) {
	l := &longFake{acmeFake: f}
	var root string
	root, l.sign = newAuthority(t)
	l.earlier[0], l.earlier[1] = l.sign(true, public, 159*time.Hour)
	f.ready[0], f.ready[1] = l.sign(true, public, 159*time.Hour)
	l.Console = l.console
	d.CLI, d.Dial, d.roots, d.pause = l, l.dial, []byte(root), 20*time.Millisecond
	wait := 30 * time.Second
	if f.Fault != "" {
		d.Time.Ready, wait = 3*time.Second, 5*time.Second
	}
	d.latest = func(lifetime) time.Time { return time.Now().Add(wait) }
}

// newLong is a run without a fault.
func newLong(t *testing.T) (*longFake, *Driver) {
	_, d := newACME(t, Long, "")
	return d.CLI.(*longFake), d
}

// again is a new process with the same command.
func again(d *Driver) *Driver {
	return &Driver{CLI: d.CLI, Class: d.Class, Time: d.Time, Dial: d.Dial, Case: Long, Log: func(string) {},
		roots: d.roots, oneMinute: d.oneMinute, pause: d.pause, latest: d.latest}
}

func deploys(f *longFake) (n int) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	for _, c := range f.Calls {
		if strings.HasPrefix(c, "apps deploy") {
			n++
		}
	}
	return n
}

// TestLongResult has the times, the reasons, and both certificates, also after failed looks and
// after an address that was different for some time.
func TestLongResult(t *testing.T) {
	t.Parallel()
	f, d := newLong(t)
	f.atWait = func(look int) {
		f.source = first
		if look == 2 {
			f.source = moved
		}
		if look == 3 { // No certificate is no renewal.
			f.use("", "")
		}
	}
	f.more = []string{"[magic] - The reason: the image cannot write the certificate."} // MP613 is no failed request.
	var log []string
	once := false
	d.Log = func(line string) {
		log = append(log, line)
		f.Mu.Lock()
		defer f.Mu.Unlock()
		// The look after the second one has no answer from the CLI at all.
		if strings.HasPrefix(line, "# This look failed") {
			f.broken = false
		} else if strings.Contains(line, "/logs?search=reason") && f.waited == 2 && !once {
			f.broken, once = true, true
		}
	}
	s, err := d.Run(t.Context(), root(t), spec(t))
	if err != nil || s.Result != Pass || s.Cleanup != "complete" {
		t.Fatalf("%+v %v", s, err)
	}
	r := s.Renewal
	if r.First.IsZero() || !r.Renewed.After(r.First) || r.Looks < 5 || r.FailedLooks < 2 || r.Moved.IsZero() || r.Limit.IsZero() ||
		!slices.Equal(r.Requests, []FailedRequest{{"2026-12-25T10:00:00Z", "SIMULATED."}}) {
		t.Errorf("%+v", r)
	}
	for _, want := range []string{"# THE PUBLIC ADDRESS OF THIS COMPUTER CHANGED", "# This computer has the address from the start of the run again"} {
		if n := strings.Count(strings.Join(log, "\n"), want); n != 1 {
			t.Errorf("%d lines with %q", n, want)
		}
	}
	one, _ := os.ReadFile(filepath.Join(d.Dir, firstChain))
	two, _ := os.ReadFile(filepath.Join(d.Dir, "evidence/chain.pem"))
	if strings.TrimSpace(string(one)) != f.ready[0] || strings.TrimSpace(string(two)) != f.next {
		t.Error("the public certificates are not complete")
	}
	clean(t, f.fake, d)
}

// TestLongContinues kills the tool at different moments. The same command continues with the
// same app, only from the folder of the dead run. The new process has a new address in its
// specification.
func TestLongContinues(t *testing.T) {
	for _, at := range []string{"# The certificate arrives", "# Postgres did not stop for the certificate", "# Log in", "# Wait", "look", "# A client with verify-full",
		"# Postgres did not stop for the renewal", "# Log in with verify-full and the password after", "# Clean up"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			f, d := newLong(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			dir, dead, same := root(t), root(t), spec(t)
			var next *Driver
			var s Summary
			var bad error
			d.Log = func(line string) {
				f.Mu.Lock()
				looks := f.waited
				f.Mu.Unlock()
				if next != nil || !strings.HasPrefix(line, at) && (at != "look" || looks < 2) {
					return
				}
				next = again(d)
				cancel() // The dead process does nothing more.
				if err := os.CopyFS(dead, os.DirFS(dir)); err != nil {
					t.Error(err)
				}
				moved := same
				moved.Allow, moved.Region = second, "" // The record has the region.
				s, bad = next.Run(t.Context(), dead, moved)
			}
			_, err := d.Run(ctx, dir, same)
			if next == nil || bad != nil || s.Result != Pass || s.Cleanup != "complete" || len(s.Passed) != 9 || s.Renewal.Looks < 4 {
				t.Fatalf("%+v %v", s, bad)
			}
			if at != "# Clean up" && (err == nil || !strings.Contains(err.Error(), "ITS APP STAYS") || s.Renewal.Moved.IsZero()) {
				t.Errorf("the dead run: %v, and %+v", err, s.Renewal)
			}
			if n := deploys(f); n != 1 {
				t.Errorf("%d deploys", n)
			}
			clean(t, f.fake, next)
		})
	}
}

// waiting returns a run that a signal stopped during the wait. Its app stays.
func waiting(t *testing.T) (f *longFake, d *Driver, dir string, s Spec) {
	t.Helper()
	f, d = newLong(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dir, s = root(t), spec(t)
	f.atWait = func(int) { cancel() }
	d.Log = func(line string) {
		if !strings.HasPrefix(line, "# Wait") {
			return
		}
		if _, err := again(d).Run(t.Context(), dir, s); err == nil || !strings.Contains(err.Error(), "a different process") {
			t.Errorf("a second process next to the first one: %v", err)
		}
	}
	if got, err := d.Run(ctx, dir, s); err == nil || !strings.Contains(err.Error(), "tls cleanup -dir "+d.Dir) || got.Result != Fail || f.app() == nil {
		t.Fatalf("%+v %v", got, err)
	}
	f.atWait = nil
	return f, d, dir, s
}

// TestLongEnds removes the app of a stopped run early. Later, nothing continues this run.
func TestLongEnds(t *testing.T) {
	t.Parallel()
	f, d, dir, s := waiting(t)
	other := s
	other.Registry = "43"
	next := again(d)
	if _, _, err := next.resume(dir, &other); err == nil || !strings.Contains(err.Error(), "different class, image") {
		t.Errorf("a different registry: %v", err)
	}
	other = s
	other.Region = "XX"
	if _, _, err := again(d).resume(dir, &other); err == nil || !strings.Contains(err.Error(), "or region. End it first") {
		t.Errorf("a different region: %v", err)
	}
	if err := next.Cleanup(t.Context(), d.Dir); err != nil {
		t.Fatal(err)
	}
	clean(t, f.fake, d)
	if _, found, err := again(d).resume(dir, &s); found || err != nil {
		t.Errorf("the run continues after its end: %v", err)
	}
}

// TestLongHalfEnd stops the command cleanup after its first part. The next start only cleans up.
func TestLongHalfEnd(t *testing.T) {
	t.Parallel()
	f, d, dir, s := waiting(t)
	if err := os.RemoveAll(filepath.Join(d.Dir, base.PrivateDir)); err != nil {
		t.Fatal(err)
	}
	next := again(d)
	if got, err := next.Run(t.Context(), dir, s); err == nil || !strings.Contains(err.Error(), "somebody ended the run") || got.Result != Fail || got.Cleanup != "complete" {
		t.Errorf("%+v %v", got, err)
	}
	clean(t, f.fake, next)
}

// TestLongVersion keeps the app if the CLI does not work at the start of a new process.
func TestLongVersion(t *testing.T) {
	t.Parallel()
	f, d, dir, s := waiting(t)
	f.broken = true
	if _, err := again(d).Run(t.Context(), dir, s); err == nil || !strings.Contains(err.Error(), "ITS APP STAYS") || f.app() == nil {
		t.Errorf("got %v", err)
	}
	f.broken = false
	next := again(d)
	if got, err := next.Run(t.Context(), dir, s); err != nil || got.Result != Pass {
		t.Errorf("%+v %v", got, err)
	}
	clean(t, f.fake, next)
}

// TestLongRare shows that a problem after the renewal does not make the looks more frequent.
func TestLongRare(t *testing.T) {
	for _, fault := range []string{"same certificate", "port 80 inside"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			_, d := newACME(t, Long, fault)
			f := d.CLI.(*longFake)
			end := time.Now().Add(time.Hour)
			d.latest = func(lifetime) time.Time { return end }
			d.Log = func(line string) {
				if strings.HasPrefix(line, "# Wait") { // Now one try has one look.
					end, d.oneMinute, d.Time.Ready = time.Now().Add(3*time.Second), time.Nanosecond, time.Second
				} else if strings.HasPrefix(line, "# This") && f.renewed {
					d.pause = time.Second
				}
			}
			s, err := d.Run(t.Context(), root(t), spec(t))
			if err == nil || s.Cleanup != "complete" || f.late < 2 || f.late > 6 {
				t.Errorf("%d looks after the renewal: %v", f.late, err)
			}
		})
	}
}

// TestLongAppGone ends the wait if the platform removed the app.
func TestLongAppGone(t *testing.T) {
	t.Parallel()
	f, d := newLong(t)
	f.atWait = func(look int) {
		if look == 2 {
			f.Apps = f.Apps[:1]
		}
	}
	d.Time.Gone = time.Second
	s, err := d.Run(t.Context(), root(t), spec(t))
	if err == nil || !strings.Contains(err.Error(), "the app does not exist any more") || s.Result != Fail || s.Cleanup != "complete" {
		t.Errorf("%+v %v", s, err)
	}
	clean(t, f.fake, d)
}

// TestLatestRenewal compares the limit of the wait with the values in the code of the image.
func TestLatestRenewal(t *testing.T) {
	starts := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for life, want := range map[time.Duration]time.Duration{
		160 * time.Hour:     (80 + 8) * time.Hour, // With the longest pause, the limit is before the end.
		90 * 24 * time.Hour: (60*24 + 12) * time.Hour,
	} {
		if got := latestRenewal(lifetime{Starts: starts, Ends: starts.Add(life)}).Sub(starts); got != want+60*time.Hour+10*time.Minute {
			t.Errorf("%s: %s", life, got)
		}
	}
	for file, lines := range map[string][]string{
		"tlsconfig/manager.go": {"rest := life / 3\n", "if life <= 10*24*time.Hour {\n\t\trest = life / 2\n", "return c.NotAfter.Add(-rest)\n"},
		"acmecert/pace.go": {"longestSpread = 12 * time.Hour\n", "longestLater = 48 * time.Hour\n", "wait = max(wait, min(later.After, longestLater))\n", "p.next = wall().Add(wait + p.spread(wait/4))\n",
			"p.next = renewAt.Add(p.spread(min(ends.Sub(renewAt)/10, longestSpread)))\n"},
		"acmecert/plan.go":   {"const longestPause = longestLater * 5 / 4\n"},
		"acmecert/issuer.go": {"requestTime = 5 * time.Minute\n"},
	} {
		text, err := os.ReadFile(filepath.Join("../../../internal", file))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			if !strings.Contains(string(text), line) {
				t.Errorf("internal/%s does not have %q any more, so correct latestRenewal", file, line)
			}
		}
	}
}
