package replica

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

// endpoint gives each app its own address. The zone has the first number of the account, so the primary has the
// address 203.0.113.1.
func endpoint(a *standin.App) {
	a.Endpoints = []standin.Object{{"id": "ep", "container": "db", "type": "anycast", "host": address4(a) + ":5432", "ports": "5432→5432", "ssl": nil}}
}

func address4(a *standin.App) string { return fmt.Sprintf("203.0.113.%d", number(a)) }

func number(a *standin.App) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(a.ID, "SIM"))
	return n - 1
}

func config() Config {
	return Config{Repo: "../../..", Profile: "SIMULATED", Registry: "42", Image: platform.PublicRepository + ":test@sha256:" + strings.Repeat("a", 64), Region: platform.Regions[0].Apps}
}

func checkRun(t *testing.T, d driver, c *standin.Account, name string) {
	t.Helper()
	root := private(t)
	s, err := d.run(t.Context(), root, name, config(), platform.Regions[1].Apps)
	if err != nil || s.Result != "pass" || s.Cleanup != "complete" || s.Replica != config().Region || s.Image != config().Image || s.Class != d.class ||
		name == "setup" && (!s.Backup || s.Seconds <= 0 || s.Seconds > 300) ||
		name == "address" && (s.Refusals != 2 || s.Other != platform.Regions[1].Apps) ||
		name == "faults" && (!s.NewCopy || s.Fresh != config().Region || len(s.Steps) != 7 || s.Used <= 0 || s.Used > mostUsed) {
		t.Fatalf("%+v %v", s, err)
	}
	if name != "faults" {
		text, err := os.ReadFile(filepath.Join(config().Repo, "docs/read-only-replica.md"))
		if err != nil || s.Text != fmt.Sprintf("%x", sha256.Sum256(text)) {
			t.Fatal("the result needs the sum of the replica guide")
		}
	}
	for _, step := range s.Steps {
		t.Log(step.Name, step.Facts)
		if step.Facts["primary_free_bytes"] == "" || step.Name != "disconnection shorter than the WAL limit" && step.Name != "replica behind the WAL limit" && step.Facts["orders_missing"] != "0" {
			t.Error("the evidence of a step is not complete")
		}
	}
	clean(t, c, root)
}

// replicas is what the replicas of the account have. The primary drops the WAL above walLimit during a cut.
type replicas struct {
	orders map[string]int
	lost   map[string]bool
	wal    int
	drops  int
}

const walLimit = 40_000_000

const refusal = `FATAL: no pg_hba.conf entry for replication connection from host "10.1.1.1", user "magic_postgres_replica", SSL encryption`

func account(t *testing.T) (driver, *standin.Account) {
	t.Helper()
	c := standin.New()
	var primary *standin.App
	var orders int
	backups := 1
	r := replicas{orders: map[string]int{}, lost: map[string]bool{}}
	// up copies all changes to each replica that can continue.
	up := func() bool {
		if primary == nil || len(primary.Endpoints) == 0 {
			return false
		}
		r.wal = 0
		for id := range r.orders {
			if !r.lost[id] {
				r.orders[id] = orders
			}
		}
		return true
	}
	c.Deployed = func(dir string, a, before *standin.App) {
		endpoint(a)
		if c.Broken("new address") && before != nil && len(before.Endpoints) == 0 {
			a.Endpoints[0]["host"] = "203.0.113.99:5432"
		}
		db := a.Containers["db"]
		if db.Env["REPLICA_OF"] != "" && before == nil {
			r.orders[a.ID] = orders
		}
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
			out = r.status(c, a, a == primary, up())
		case strings.Contains(script, "openssl x509 -in /run/magic-postgres/tls/server.pem"):
			if a == primary {
				t.Error("the reader needs the certificate of the replica")
			}
			if !c.Broken("no certificate") {
				out = "-----BEGIN CERTIFICATE-----\nYWJj\n-----END CERTIFICATE-----"
			}
			if c.Broken("two blocks") {
				out += "\n" + out
			}
		case strings.Contains(script, "magic-postgres backup now"):
			backups++
		case strings.Contains(script, "pg_stat_replication"):
			out = "100|1000.01"
		case strings.Contains(script, "from pg_replication_slots where"):
			out = fmt.Sprintf("active=%t", up() || c.Broken("sender stays"))
		case strings.Contains(script, "gen_random_uuid"):
			out = "00000000-0000-0000-0000-000000000001"
		case strings.Contains(script, "pg_database_size"):
			out = "50000000"
		case strings.Contains(script, "pg_logical_emit_message"):
			if r.wal += walBytes; r.wal > walLimit && !up() && !c.Broken("no drop") {
				r.wal, r.drops = 0, r.drops+1
				for id := range r.orders {
					r.lost[id] = true
				}
			}
		case strings.Contains(script, "df -B1"):
			out = "free=600000000\nsize=1000000000"
			if c.Broken("full") && !up() && r.wal > walBytes {
				out = "free=200000000\nsize=1000000000"
			}
		case strings.Contains(script, "pg_postmaster_start_time"):
			out = "started=" + a.Pod()
			if c.Broken("no restart") {
				out = "started=1"
			}
		case strings.Contains(script, "stat -c"):
			out = "copy=1"
			if c.Broken("copied again") && a.Pods > 1 {
				out = "copy=2"
			}
		case strings.Contains(script, "pg_current_wal_lsn"):
			out = "position=0/1A"
		case strings.Contains(script, "pg_last_wal_replay_lsn"):
			out = fmt.Sprintf("replayed=%t", up() && !r.lost[a.ID])
		case strings.Contains(script, "hashtextextended"):
			has := orders
			if up(); a != primary {
				if has = r.orders[a.ID]; c.Broken("old rows change") && r.lost[a.ID] {
					has = orders
				}
			}
			out = fmt.Sprintf("standby=%t\nsum=%d\norders=", a != primary, has)
			if c.Broken("other row") && a != primary {
				out = strings.Replace(out, "sum=", "sum=-", 1)
			}
			if c.Broken("old row changes") && r.lost[a.ID] {
				out = strings.Replace(out, "sum=", "sum=-", 1)
			}
			for n := range has {
				// The row is missing only after the restart, so the first checks pass.
				if n != 2 || !(c.Broken("missing row") && a.Pods > 1 && a != primary || c.Broken("old order missing") && r.lost[a.ID]) {
					out += fmt.Sprintf("%d ", n+1)
				}
			}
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
			for range r.drops {
				items = append(items, "[magic] WARNING MP506:")
			}
			if c.Broken("backup gap") && r.drops > 0 {
				items = append(items, "[magic] WARNING MP314:")
			}
		} else if primary.Containers["db"].Env["ALLOWED_IPS"] != blocked {
			items = append(items, "[magic] INFO MP515:", "[magic] INFO MP517:", "[magic] INFO MP520:")
			if r.lost[a.ID] && up() && !c.Broken("no message") {
				items = append(items, "[magic] WARNING MP527:")
			}
		}
		return standin.Text(entries(items))
	}
	d := driver{cli: c, class: "simulation", log: func(s string) {
		if strings.Contains(s, standin.Key) || strings.Contains(s, standin.Hunter) {
			t.Error("secret in log")
		}
	}, timing: base.Normal, elapsed: time.Since}
	d.client = func(ctx context.Context, dsn, secret, query, cert string) base.Reply {
		if query == "IDENTIFY_SYSTEM" {
			if !strings.Contains(dsn, "sslmode=require") {
				t.Error("no TLS")
			}
			if !strings.Contains(dsn, "host=203.0.113.1 ") || secret != primary.Containers["db"].Env["REPLICA_PASSWORD"] || primary.Containers["db"].Env["ALLOWED_IPS"] != blocked+",10.1.1.1" {
				t.Error("wrong login or address")
			}
			if c.Broken("accepted") {
				return base.Reply{Out: []byte("identified")}
			}
			return base.Reply{Code: 2, Out: []byte(strings.Replace(refusal, "10.1.1.1", "198.51.100.1", 1))}
		}
		data, err := os.ReadFile(cert)
		if err != nil || string(data) != "-----BEGIN CERTIFICATE-----\nYWJj\n-----END CERTIFICATE-----\n" ||
			!strings.Contains(dsn, " user=reader dbname=postgres sslmode=verify-ca sslrootcert=/tmp/server.crt ") {
			t.Error("the reader needs the database and certificate of the replica")
		}
		up()
		i := slices.IndexFunc(c.Apps, func(a *standin.App) bool { return strings.Contains(dsn, "host="+address4(a)+" user=reader") })
		if i < 0 || c.Apps[i] == primary || !strings.Contains(query, "pg_is_in_recovery()") {
			t.Error("wrong reader")
			return base.Reply{Code: 1}
		}
		return base.Reply{Out: fmt.Appendf(nil, "t|t|%d", r.orders[c.Apps[i].ID])}
	}
	d.timing.Ready, d.timing.Poll, d.timing.Gone, d.timing.Late = time.Second, 0, 5*time.Second, 0
	return d, c
}

// entries has the form of the platform log. One batch has one timestamp, and its lines have no order.
func entries(lines []string) standin.Object {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	items := []standin.Object{}
	for i, line := range lines {
		items = append(items, standin.Object{"timestamp": at, "message": standin.Object{"log": line + "\r\n", "time": at.Add(time.Duration(i))}})
	}
	rand.New(rand.NewPCG(1, 1)).Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })
	return standin.Object{"items": items}
}

// status has the lines of "magic-postgres status" that the tool reads.
func (r *replicas) status(c *standin.Account, a *standin.App, primary, up bool) string {
	attached := false
	for id := range r.orders {
		attached = attached || !r.lost[id]
	}
	switch {
	case !primary && r.lost[a.ID] && up && !c.Broken("no status"):
		return "Database  running\nRole  read-only replica\nPrimary  not connected. This replica needs a new copy. See MP527 in the log.\nReplica lag  not known"
	case !primary && (r.lost[a.ID] || !up):
		return "Database  running\nRole  read-only replica\nPrimary  not connected\nReplica lag  not known"
	case !primary:
		return "Database  running\nRole  read-only replica\nPrimary  connected\nReplica lag  current"
	}
	link, lag, kept := "connected", "current", min(r.wal, walLimit)
	if !up || !attached {
		link, lag = "not connected", fmt.Sprintf("%d bytes", r.wal)
	}
	if c.Broken("over the limit") && r.wal > walBytes {
		kept = walLimit + 1
	}
	return fmt.Sprintf("Database  running\nReplica  %s\nReplica lag  %s\nRetained WAL  %d bytes\nWAL limit  %d bytes\nYour request  done at now: 20260101-000000F", link, lag, kept, walLimit)
}

func TestCommands(t *testing.T) {
	for _, name := range []string{"setup", "address", "faults"} {
		t.Run(name, func(t *testing.T) { d, c := account(t); checkRun(t, d, c, name) })
	}
}

// A different command must stop both runs before even the first CLI call.
func TestChangedGuide(t *testing.T) {
	cfg := config()
	const guide = "docs/read-only-replica.md"
	data, err := os.ReadFile(filepath.Join(cfg.Repo, guide))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Repo = t.TempDir()
	path := filepath.Join(cfg.Repo, guide)
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ old, change string }{
		{"sslmode=verify-ca sslrootcert=$HOME/server.crt", "sslmode=require"},
		{"openssl x509 -in", "cat"},
		{`"REPLICA_OF": "PRIMARY_ADDRESS"`, `"REPLICA_OF": "other"`},
		{"env set ALLOWED_IPS", "env remove ALLOWED_IPS"},
	} {
		changed := strings.Replace(string(data), x.old, x.change, 1)
		if changed == string(data) {
			t.Fatalf("the guide does not contain %q", x.old)
		}
		if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"setup", "address"} {
			d, c := account(t)
			_, err := d.run(t.Context(), private(t), name, cfg, platform.Regions[1].Apps)
			if err == nil || len(c.Calls) != 0 {
				t.Errorf("%s with %q: %v, %d calls", name, x.change, err, len(c.Calls))
			}
		}
	}
}

func TestFailures(t *testing.T) {
	for _, x := range []struct{ name, fault, want string }{
		{"setup", "no certificate", "only one certificate"},
		{"setup", "two blocks", "only one certificate"},
		{"setup", "late", "300 seconds"},
		{"address", "accepted", "second computer can log in"},
		{"address", "app stays", "NOT REMOVED"},
		{"faults", "app stays", "NOT REMOVED"},
		{"faults", "missing row", "restart of the replica: ROWS ARE LOST"},
		{"faults", "other row", "differ from the primary"},
		{"faults", "full", "primary volume is 80 percent full"},
		{"faults", "over the limit", "more WAL than its limit"},
		{"faults", "sender stays", "no end of the old sender"},
		{"faults", "no drop", "no MP506 after"},
		{"faults", "backup gap", "has MP314"},
		{"faults", "no message", "no MP527"},
		{"faults", "no status", "no status line for a new copy"},
		{"faults", "old rows change", "exactly its old rows"},
		{"faults", "old row changes", "exactly its old rows"},
		{"faults", "old order missing", "exactly its old rows"},
		{"faults", "copied again", "made a new copy"},
		{"faults", "no restart", "no new start of PostgreSQL"},
		{"faults", "new address", "endpoint address changed"},
	} {
		t.Run(x.name+" "+x.fault, func(t *testing.T) {
			d, c := account(t)
			c.Fault = x.fault
			if x.name == "faults" {
				d.timing.Ready, d.timing.Poll = 100*time.Millisecond, time.Millisecond
			}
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
