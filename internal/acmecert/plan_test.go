package acmecert

import (
	"context"
	"crypto/x509"
	"errors"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// withPlan gives the app a plan on its volume, for each start.
func (a *app) withPlan() (folder string) {
	a.t.Helper()
	account, folder := newAccount(a.t)
	a.plan = planFor(a.t, account, someDirectory, a.names)
	return folder
}

func planFor(t testing.TB, account *Account, directory string, n tlsconfig.Names) *Plan {
	t.Helper()
	e, err := NewEndpoint(n, true, netip.MustParseAddrPort("127.0.0.1:1"))
	check(t, err)
	return NewPlan(account, directory, e)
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
		if got, err := a.plan.load(); err != nil || got.Failures == 0 || time.Until(got.Next) < spentRetry-time.Minute {
			t.Errorf("got %+v, %v", got, err)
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
		if got, err := a.plan.load(); got.Failures != 0 || !got.Next.IsZero() || len(got.Checks) != 0 || err != nil {
			t.Fatalf("got %+v, %v", got, err)
		}
		for name, c := range map[string]struct {
			content  string
			from, to time.Duration
		}{
			"damaged":  {"{", checkWindow, checkWindow},
			"negative": {`{"failures":-1,"next":"2000-01-01T00:00:00Z"}`, checkWindow, checkWindow},
			"over":     {`{"failures":3,"next":"1999-01-01T00:00:00Z"}`, 0, startSpread},
			// The clock of an earlier node can be wrong.
			"endless": {`{"failures":3,"next":"2999-01-01T00:00:00Z"}`, longestLater, longestPause},
			"checks of a wrong clock": {`{"failures":0,"next":"0001-01-01T00:00:00Z","checks":["2999-01-01T00:00:00Z","2999-01-01T00:00:00Z","2999-01-01T00:00:00Z","2999-01-01T00:00:00Z","2999-01-01T00:00:00Z"]}`,
				checkWindow, checkWindow + requestTime},
		} {
			if err := a.plan.save(planned{Failures: 1, Next: time.Now()}); err != nil {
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

// TestLimitOfOneName changes the names at each restart, while the authority
// cannot connect. The authority counts for each name, and permits 5 failed checks
// in one hour.
func TestLimitOfOneName(t *testing.T) {
	bubble(t, func(t *testing.T, a *app) {
		account, _ := newAccount(t)
		setups := []tlsconfig.Names{names(t, "", "9.9.9.9"), names(t, "db.example.com"), names(t, "", "9.9.9.9", "8.8.8.8"), names(t, "", "8.8.8.8")}
		failed := map[string][]time.Time{}
		a.authority.instead = func(_ context.Context, o Order, _ *Challenge) ([]byte, error) {
			all := []string{o.Names.Domain()}
			for _, ip := range o.Names.Addresses() {
				all = append(all, ip.String())
			}
			for _, name := range all {
				failed[name] = append(failed[name], time.Now())
			}
			return nil, noRoute()
		}
		for i := range 6 * 60 {
			a.names = setups[i%len(setups)]
			a.plan = planFor(t, account, someDirectory, a.names)
			a.start()
			a.sleep(time.Minute)
			a.stop()
		}
		for _, name := range []string{"9.9.9.9", "8.8.8.8", "db.example.com"} {
			all := failed[name]
			if len(all) < 4 {
				t.Errorf("%s: %d checks in 6 hours", name, len(all))
			}
			for i := range all {
				if i+5 < len(all) && all[i+5].Sub(all[i]) < time.Hour {
					t.Errorf("%s: more than 5 failed checks in one hour: %v", name, all[i:i+6])
				}
			}
		}
	})
}

// TestLimitAfterASuccess has failed checks with a success after each one. The
// authority counts the failures also after a success. The certificates are short,
// or the domain changes at each second start.
func TestLimitAfterASuccess(t *testing.T) {
	for name, step := range map[string]func(*testing.T, *app){
		"short certificates": func(t *testing.T, a *app) {
			a.start()
			a.sleep(6 * time.Hour)
		},
		"restarts": func(t *testing.T, a *app) {
			for range 6 * 60 {
				a.start()
				a.sleep(time.Minute)
				a.stop()
			}
		},
		"changed names": func(t *testing.T, a *app) {
			account := a.plan.account
			for i := range 6 * 20 {
				a.names = []tlsconfig.Names{names(t, "", "9.9.9.9"), names(t, "db.example.com")}[i%2]
				a.plan = planFor(t, account, someDirectory, a.names)
				a.start()
				a.sleep(3 * time.Minute)
				a.stop()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T, a *app) {
				a.withPlan()
				if name != "changed names" {
					a.authority.change = func(c *x509.Certificate) {
						c.NotBefore, c.NotAfter = time.Now().Add(-time.Second), time.Now().Add(39*time.Second)
					}
				}
				asked, failed, good := map[string]int{}, map[string][]time.Time{}, 0
				a.authority.instead = func(_ context.Context, o Order, _ *Challenge) ([]byte, error) {
					all := o.Names.Domain()
					for _, ip := range o.Names.Addresses() {
						all += ip.String()
					}
					if asked[all]++; asked[all]%2 == 1 {
						failed[all] = append(failed[all], time.Now())
						return nil, noRoute()
					}
					good++
					return a.authority.sign(o.CSR)
				}
				step(t, a)
				a.stop()
				if good < 5 {
					t.Errorf("only %d certificates", good)
				}
				for name, all := range failed {
					if len(all) < 6 {
						t.Errorf("%s: only %d failed checks", name, len(all))
					}
					for i := range all {
						if i+5 < len(all) && all[i+5].Sub(all[i]) < time.Hour {
							t.Fatalf("%s: more than 5 failed checks in one hour: %v", name, all[i:i+6])
						}
					}
				}
			})
		})
	}
}

// TestPlanIsForOneName shows which change ends the pause.
func TestPlanIsForOneName(t *testing.T) {
	account, _ := newAccount(t)
	pause := func(directory string, n tlsconfig.Names) bool {
		got, err := planFor(t, account, directory, n).load()
		check(t, err)
		return !got.Next.IsZero()
	}
	check(t, planFor(t, account, someDirectory, names(t, "", "9.9.9.9")).save(planned{Failures: 1, Next: time.Now()}))
	if !pause(someDirectory, names(t, "", "9.9.9.9")) || !pause(someDirectory, names(t, "", "8.8.8.8", "9.9.9.9")) {
		t.Error("the pause of a name is lost")
	}
	if pause(someDirectory+"2", names(t, "", "9.9.9.9")) || pause(someDirectory, names(t, "", "8.8.8.8")) || pause(someDirectory, names(t, "db.example.com")) {
		t.Error("a different name or authority has the pause")
	}
}
