package replica

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

func endpoint(a *standin.App) {
	host := "203.0.113.1:5432"
	if a.Containers["db"].Env["REPLICA_OF"] != "" {
		host = "203.0.113.2:5432"
	}
	a.Endpoints = []standin.Object{{"id": "ep", "container": "db", "type": "anycast", "host": host, "ports": "5432→5432", "ssl": nil}}
}

func config() Config {
	return Config{Profile: "SIMULATED", Registry: "42", Image: platform.PublicRepository + ":test@sha256:" + strings.Repeat("a", 64), Region: platform.Regions[0].Apps}
}

func checkRun(t *testing.T, d driver, c *standin.Account, name string) {
	t.Helper()
	root := private(t)
	s, err := d.run(t.Context(), root, name, config(), platform.Regions[1].Apps)
	if err != nil || s.Result != "pass" || s.Cleanup != "complete" || s.Replica != config().Region || s.Image != config().Image || s.Class != d.class ||
		name == "setup" && (!s.Backup || s.Seconds <= 0 || s.Seconds > 300) ||
		name == "address" && (s.Refusals != 2 || s.Other != platform.Regions[1].Apps) {
		t.Fatalf("%+v %v", s, err)
	}
	clean(t, c, root)
}

const refusal = `FATAL: no pg_hba.conf entry for replication connection from host "10.1.1.1", user "magic_postgres_replica", SSL encryption`

func account(t *testing.T) (driver, *standin.Account) {
	t.Helper()
	c := standin.New()
	var primary *standin.App
	var orders int
	backups := 1
	c.Deployed = func(dir string, a, before *standin.App) {
		endpoint(a)
		db := a.Containers["db"]
		if len(db.Volumes) != 1 || db.Volumes[0].Mount != "/var/lib/postgresql" || len(db.Endpoints) != 1 {
			t.Error("wrong plan")
		}
		if db.Env["REPLICA_OF"] == "" {
			primary = a
			if db.Env["S3_SECRET_KEY"] != standin.Key || db.Env["BACKUPS"] != "on" {
				t.Error("no storage")
			}
		} else if len(db.Env) != 2 || db.Env["REPLICA_OF"] != "203.0.113.1" || len(db.Env["REPLICA_PASSWORD"]) < 16 || db.Env["REPLICA_PASSWORD"] != primary.Containers["db"].Env["REPLICA_PASSWORD"] {
			t.Error("wrong replica settings")
		}
	}
	c.Console = func(a *standin.App, container, script string) (string, int) {
		out := ""
		switch {
		case strings.Contains(script, "IDENTIFY_SYSTEM"):
			if primary.Containers["db"].Env["ALLOWED_IPS"] != blocked {
				t.Error("the primary must block the replica first")
			}
			out = refusal
		case strings.Contains(script, "magic-postgres status"):
			out = "Role  read-only replica"
			if a == primary {
				out = "Database  running\nReplica  connected\nReplica lag  current\nYour request  done at now: 20260101-000000F"
			}
		case strings.Contains(script, "magic-postgres backup now"):
			backups++
		case strings.Contains(script, "pg_stat_replication"):
			out = "100|1000.01"
		case strings.Contains(script, "gen_random_uuid"):
			out = "00000000-0000-0000-0000-000000000001"
		case strings.Contains(script, "pg_database_size"):
			out = "50000000"
		case strings.Contains(script, "base64 -d"):
			if strings.Contains(script, "psql") && strings.Count(strings.Join(c.Calls, "\n"), "base64 -d") > 1 {
				for range batch {
					orders++
					out += fmt.Sprintf("confirmed=%d\n", orders)
				}
			}
		default:
			t.Error("unknown console command")
		}
		return marks.Begin() + "\n" + out + "\n@replica exit=0\n", 0
	}
	c.Logs = func(a *standin.App, path string) (string, int) {
		items := []string{"[magic] WARNING MP513:"}
		if a == primary {
			items = nil
			for range backups {
				items = append(items, "[magic] INFO MP308:")
			}
		} else if primary.Containers["db"].Env["ALLOWED_IPS"] != blocked {
			items = append(items, "[magic] INFO MP515:", "[magic] INFO MP517:", "[magic] INFO MP520:")
		}
		return standin.Text(standin.Object{"items": items})
	}
	d := driver{cli: c, class: "simulation", log: func(s string) {
		if strings.Contains(s, standin.Key) || strings.Contains(s, standin.Hunter) {
			t.Error("secret in log")
		}
	}, timing: base.Normal, elapsed: time.Since}
	d.client = func(ctx context.Context, dsn, secret, query string) base.Reply {
		if !strings.Contains(dsn, "sslmode=require") {
			t.Error("no TLS")
		}
		if query == "IDENTIFY_SYSTEM" {
			if !strings.Contains(dsn, "host=203.0.113.1 ") || secret != primary.Containers["db"].Env["REPLICA_PASSWORD"] || primary.Containers["db"].Env["ALLOWED_IPS"] != blocked+",10.1.1.1" {
				t.Error("wrong login or address")
			}
			if c.Broken("accepted") {
				return base.Reply{Out: []byte("identified")}
			}
			return base.Reply{Code: 2, Out: []byte(strings.Replace(refusal, "10.1.1.1", "198.51.100.1", 1))}
		}
		if !strings.Contains(dsn, "host=203.0.113.2 user=reader") || !strings.Contains(query, "pg_is_in_recovery()") {
			t.Error("wrong reader")
		}
		return base.Reply{Out: fmt.Appendf(nil, "t|t|%d", orders)}
	}
	d.timing.Ready, d.timing.Poll, d.timing.Gone, d.timing.Late = time.Second, 0, 5*time.Second, 0
	return d, c
}

func TestCommands(t *testing.T) {
	for _, name := range []string{"setup", "address"} {
		t.Run(name, func(t *testing.T) { d, c := account(t); checkRun(t, d, c, name) })
	}
}

func TestFailures(t *testing.T) {
	for _, x := range []struct{ name, fault, want string }{
		{"setup", "late", "300 seconds"},
		{"address", "accepted", "second computer can log in"},
		{"address", "app stays", "NOT REMOVED"},
	} {
		t.Run(x.fault, func(t *testing.T) {
			d, c := account(t)
			c.Fault = x.fault
			if x.fault == "app stays" {
				// Only the replica stays. A clean primary must not hide this failure.
				d.timing.Gone, d.timing.Poll = 300*time.Millisecond, time.Millisecond
				stops := 0
				c.Hook = func(call string) {
					if strings.HasPrefix(call, "apps undeploy ") {
						stops++
						if stops == 2 {
							c.Fault = ""
						}
					}
				}
			}
			if x.fault == "late" {
				d.elapsed = func(time.Time) time.Duration { return 300*time.Second + time.Millisecond }
			}
			root := private(t)
			s, err := d.run(t.Context(), root, x.name, config(), platform.Regions[1].Apps)
			if err == nil || !strings.Contains(err.Error(), x.want) || s.Result != "fail" || (s.Cleanup == "incomplete") != (x.fault == "app stays") {
				t.Fatalf("%+v %v", s, err)
			}
			if left, _ := c.Left(); x.fault == "app stays" && len(left) != 1 {
				t.Fatal("only the replica must stay")
			}
			c.Fault = ""
			c.Hook = nil
			d.timing.Gone = base.Normal.Gone
			if err := d.cleanup(t.Context(), root); err != nil {
				t.Fatal(err)
			}
			clean(t, c, root)
		})
	}
}

func private(t *testing.T) string {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}
