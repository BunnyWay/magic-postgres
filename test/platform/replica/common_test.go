package replica

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

func clean(t *testing.T, c *standin.Account, root string) {
	t.Helper()
	if own, gone := c.Left(); len(own)+len(gone) > 0 {
		t.Fatal("cleanup", own, gone)
	}
	books, err := base.Runs[Config](root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for dir, b := range books {
		if _, err := os.Stat(filepath.Join(dir, base.PrivateDir)); !os.IsNotExist(err) || !b.Closed {
			t.Fatal("the ledger is open or private files remain")
		}
	}
}

func TestCommonFaults(t *testing.T) {
	type outcome struct {
		want, repeat, except string
		open                 bool
	}
	once := outcome{except: "the tool deploys each app only once"}
	table := map[string]outcome{
		"public":                    {want: "one Anycast endpoint"},
		"pull zone":                 {want: "no pull zone"},
		"second app":                once,
		"other name of the app":     {want: "do not belong together", open: true},
		"other name of the zone":    {want: "do not belong together", open: true},
		"volume stays attached":     {except: "the tool deletes the app after the stop and checks for remaining volumes"},
		"lost creation of the app":  {want: "no answer"},
		"lost creation of the zone": {want: "no answer"},
		"lost stop":                 {repeat: "apps undeploy"},
		"lost deletion of the app":  {repeat: "apps list"},
		"lost deletion of the zone": {repeat: "storage zones list"},
		"app stays":                 {want: "NOT REMOVED: app", open: true},
		"zone stays":                {want: "NOT REMOVED: zone", open: true},
		"404 for a different app":   {want: "does not say that the app is gone", open: true},
		"volume stays":              {want: "the volume still exists", open: true},
		"second volume":             {want: "second or a different volume", open: true},
		"new volume":                once,
		"stop at each command":      {},
		"killed, then cleanup":      {},
		"too many open runs":        {},
		"foreign names":             {},
		"secret in an answer":       {want: "console answer contains a secret"},
		"other version":             {want: "does not have the version"},
	}
	for _, name := range []string{"setup", "address", "faults"} {
		t.Run(name, func(t *testing.T) {
			normal, good := account(t)
			checkRun(t, normal, good, name)
			standin.Each(t, table, func(t *testing.T, f standin.Fault, x outcome) {
				if x.except != "" {
					t.Skip(x.except)
				}
				d, c := account(t)
				root := private(t)
				ctx := t.Context()
				switch f.Name {
				case "stop at each command":
					for i := range good.Calls {
						d, c := account(t)
						dir := private(t)
						work, cancel := context.WithCancel(ctx)
						c.Hook = func(string) {
							if len(c.Calls) == i {
								cancel()
							}
						}
						d.run(work, dir, name, config(), platform.Regions[1].Apps)
						stopped := work.Err() != nil
						cancel()
						if !stopped {
							t.Fatalf("no stop at command %d", i)
						}
						clean(t, c, dir)
					}
					return
				case "killed, then cleanup":
					// Leave both ledgers open, like a process that exits during the second deploy.
					cfg := config()
					cfg.Primary = true
					p, err := d.reserve(root, cfg)
					if err != nil {
						t.Fatal(err)
					}
					secret := base.RandomHex(24)
					if err := p.startPrimary(ctx, secret, name == "address"); err != nil {
						t.Fatal(err)
					}
					cfg.Primary = false
					r, err := d.reserve(root, cfg)
					if err != nil {
						t.Fatal(err)
					}
					c.Lose = "apps deploy"
					if err := r.startReplica(ctx, p, secret); err == nil || c.Lose != "" {
						t.Fatal("the deploy must lose its answer")
					}
					if err := d.cleanup(ctx, root); err != nil {
						t.Fatal(err)
					}
					clean(t, c, root)
					return
				case "too many open runs":
					if _, err := base.ReserveAll(root, d.class, nil, config(), config(), config()); err != nil {
						t.Fatal(err)
					}
					if _, err := d.run(ctx, root, name, config(), platform.Regions[1].Apps); err == nil || !strings.Contains(err.Error(), "runs are open") || len(c.Calls) != 0 {
						t.Fatal("the run starts with no place")
					}
					return
				}
				f.Plant(c)
				if x.open {
					d.timing.Gone, d.timing.Poll = 300*time.Millisecond, time.Millisecond
				}
				s, err := d.run(ctx, root, name, config(), platform.Regions[1].Apps)
				if x.want != "" {
					if err == nil || s.Result != "fail" || !strings.Contains(err.Error(), x.want) || x.open != (s.Cleanup == "incomplete") {
						t.Fatalf("%+v %v", s, err)
					}
				} else if err != nil || s.Result != "pass" || s.Cleanup != "complete" {
					t.Fatalf("%+v %v", s, err)
				} else if x.repeat != "" {
					count := func(a *standin.Account) int { return strings.Count(strings.Join(a.Calls, "\n"), x.repeat) }
					if c.Lose != "" || count(c) != count(good)+1 {
						t.Error("no extra", x.repeat)
					}
				} else if f.Name != "foreign names" || len(c.Foreign) != len(good.Foreign)+c.Deploys+1 {
					t.Error("no proof of the fault")
				}
				if x.open {
					c.Fault = ""
					d.timing.Gone = base.Normal.Gone
					if err := d.cleanup(ctx, root); err != nil {
						t.Fatal(err)
					}
				}
				clean(t, c, root)
			})
		})
	}
}
