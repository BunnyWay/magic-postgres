package acmecert

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// withPlan gives the app a plan on its volume, for each start.
func (a *app) withPlan() (folder string) {
	a.t.Helper()
	account, folder := newAccount(a.t)
	e, err := NewEndpoint(names(a.t, "", "9.9.9.9"), true, netip.MustParseAddrPort("127.0.0.1:1"))
	if err != nil {
		a.t.Fatal(err)
	}
	a.plan = NewPlan(account, someDirectory, e, "")
	return folder
}

func (a *app) asked() int { return len(a.authority.requests()) }

// restart ends the app as a crash does, and starts it again.
func (a *app) restart() {
	a.t.Helper()
	a.stop()
	a.start()
}

// TestRestartsKeepThePause has a container that starts again every 10 minutes.
func TestRestartsKeepThePause(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		a.withPlan()
		a.authority.fail = func() error { return errors.New("down") }
		a.start()
		for range 24 * 6 {
			a.sleep(10 * time.Minute)
			a.restart()
		}
		if n := a.asked(); n < 4 || n > 9 {
			t.Errorf("%d requests in one day", n)
		}
		a.paced(4, time.Hour)
		a.authority.set(func() { a.authority.fail = nil })
		a.sleep(longestRetry * 2)
		if !a.trusted() || !a.shows(a.manager.State()) {
			t.Error("there is no certificate at the end")
		}
	})
}

// TestRestartsKeepTheLimit has a container that starts again each minute, while
// the authority cannot connect. A crash during a request counts too.
func TestRestartsKeepTheLimit(t *testing.T) {
	for name, crash := range map[string]func(request int) bool{
		"no crash":     func(int) bool { return false },
		"all crash":    func(int) bool { return true },
		"first crash":  func(request int) bool { return request == 1 },
		"second crash": func(request int) bool { return request == 2 },
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T, a *app) {
				a.withPlan()
				a.authority.instead = func(ctx context.Context, _ Order, _ *Challenge) ([]byte, error) {
					if crash(a.asked()) {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return nil, noRoute()
				}
				a.start()
				for range 4 * 60 {
					a.sleep(time.Minute)
					a.restart()
				}
				all := a.authority.requests()
				if len(all) < 4 {
					t.Fatalf("%d requests in 4 hours", len(all))
				}
				if short := all[1].Sub(all[0]) < firstRetry; short == crash(1) {
					t.Errorf("the first pause is %v", all[1].Sub(all[0]))
				}
				if wait := all[2].Sub(all[1]); wait < firstRetry {
					t.Errorf("the second pause is %v", wait)
				}
				a.paced(5, time.Hour)
			})
		})
	}
}

// TestCrashInARequest shows that the pause begins before the request, because
// nobody writes anything after a crash.
func TestCrashInARequest(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		folder := a.withPlan()
		var during []byte
		a.authority.fail = func() error {
			during, _ = os.ReadFile(onlyFile(t, folder))
			return errors.New("down")
		}
		a.start()
		a.sleep(time.Minute)
		a.stop()
		if len(during) == 0 {
			t.Fatal("there is no plan during the request")
		}
		if err := os.WriteFile(onlyFile(t, folder), during, 0o600); err != nil {
			t.Fatal(err)
		}
		a.start()
		a.sleep(firstRetry - 2*time.Minute)
		if a.asked() != 1 {
			t.Error("the crash causes a request")
		}
		a.sleep(firstRetry)
		if a.asked() != 2 {
			t.Errorf("%d requests", a.asked())
		}
	})
}

func TestSuccessEndsThePlan(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		folder := a.withPlan()
		a.firstCertificate()
		if all, _ := os.ReadDir(folder); len(all) != 0 {
			t.Errorf("the folder has %v", all)
		}
		a.restart()
		a.sleep(time.Hour)
		if a.asked() != 1 || !a.trusted() {
			t.Errorf("%d requests, trusted %v", a.asked(), a.trusted())
		}
	})
}

// TestLostCertificate has a certificate that is not on the volume. After a
// restart, a new one would count against the limit of the authority.
func TestLostCertificate(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		folder := a.withPlan()
		a.start()
		a.store.Close()
		a.sleep(time.Minute)
		if !a.trusted() || a.count(NotStored) != 1 {
			t.Fatalf("got %+v", a.manager.State())
		}
		failures, next, err := a.plan.load()
		if err != nil || failures == 0 || time.Until(next) < spentRetry-time.Minute {
			t.Errorf("got %d, %v, %v", failures, next, err)
		}
		onlyFile(t, folder)
	})
}

// TestNoPlaceForThePlan shows that nobody asks if a restart would forget it.
func TestNoPlaceForThePlan(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		a.withPlan()
		a.start()
		a.plan.account.Close()
		a.sleep(day)
		if a.asked() != 0 || a.count(Failed) == 0 {
			t.Errorf("%d requests, %d reports", a.asked(), a.count(Failed))
		}
		wants(t, a.lastErr(Failed), ReasonPlan)
	})
}

func TestPlanFile(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		folder := a.withPlan()
		if n, next, err := a.plan.load(); n != 0 || !next.IsZero() || err != nil {
			t.Fatalf("got %d, %v, %v", n, next, err)
		}
		for name, c := range map[string]struct {
			content  string
			from, to time.Duration
		}{
			"damaged":  {"{", firstRetry, firstRetry * 5 / 4},
			"negative": {`{"failures":-1,"next":"2000-01-01T00:00:00Z"}`, firstRetry, firstRetry * 5 / 4},
			"over":     {`{"failures":3,"next":"1999-01-01T00:00:00Z"}`, 0, startSpread},
			// The clock of an earlier node can be wrong.
			"endless": {`{"failures":3,"next":"2999-01-01T00:00:00Z"}`, longestLater, longestPause},
		} {
			if err := a.plan.save(1, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(onlyFile(t, folder), []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
			p := pace{jitter: a.jitter}
			p.resume(a.plan)
			if wait := time.Until(p.next); wait < c.from || wait > c.to {
				t.Errorf("%s: the pause is %v", name, wait)
			}
		}
	})
}

// TestPlanIsForOneSetup shows that a correction ends the pause.
func TestPlanIsForOneSetup(t *testing.T) {
	account, _ := newAccount(t)
	plan := func(directory, address, listen, profile string) string {
		e, err := NewEndpoint(names(t, "", address), true, netip.MustParseAddrPort(listen))
		if err != nil {
			t.Fatal(err)
		}
		p := NewPlan(account, directory, e, profile)
		if strings.Contains(p.name, "127.0.0.1") || filepath.Base(p.name) != p.name {
			t.Errorf("the name is %s", p.name)
		}
		return p.name
	}
	first := plan(someDirectory, "9.9.9.9", "0.0.0.0:80", "a")
	if first != plan(someDirectory, "9.9.9.9", "0.0.0.0:80", "a") {
		t.Error("the same setup has two plans")
	}
	for i, other := range []string{plan(someDirectory+"2", "9.9.9.9", "0.0.0.0:80", "a"), plan(someDirectory, "8.8.8.8", "0.0.0.0:80", "a"),
		plan(someDirectory, "9.9.9.9", "0.0.0.0:81", "a"), plan(someDirectory, "9.9.9.9", "0.0.0.0:80", "b")} {
		if other == first {
			t.Errorf("setup %d has the plan of a different one", i)
		}
	}
	var p *tlsconfig.Problem
	if err := NewPlan(account, "", Endpoint{}, "").save(1, time.Now()); errors.As(err, &p) {
		t.Error(err)
	}
}
