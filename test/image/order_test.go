package image

import (
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
)

// seed has a word that Alpine and Debian sort differently.
const seed = `create table customers (id int generated always as identity primary key, name text);
	insert into customers (name) select unnest(array['a', 'B', 'b', 'A', 'z', 'ä', 'Z', 'a b', 'ab', 'a-c']);
	create index by_name on customers (name);`

// strange is a sort order from a system that nobody has. The option "version"
// is for pg_upgrade.
const strange = `create collation strange (provider = icu, locale = 'sv', version = '0');`

func sql(t *testing.T, c *docker.Container, database, statements string) string {
	t.Helper()
	out, err := c.Exec("psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", database, "-Atqc", statements)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// idleLooks is how many times in a row a start can do nothing. All looks
// together take at least 20 seconds.
const idleLooks = 100

// refusal starts the image, and returns the log when the start ends. It has no
// limit for a start that works: this start stops Postgres and writes to the
// disk, and a busy disk can need longer than each fixed limit. An open database
// fails the test at once, and a start that does nothing fails it too. The limit
// of "go test" ends a start that is busy without an end.
func refusal(t *testing.T, o Options) string {
	t.Helper()
	d := Run(t, o)
	var before string
	for idle := 0; !d.Stopped(); time.Sleep(200 * time.Millisecond) {
		log := d.Logs()
		if strings.Contains(log, "INFO MP201") {
			t.Fatal("the image did not refuse, and the database is open")
		}
		processes := activity(d.Container)
		if idle++; busy(processes) || log+processes != before {
			idle = 0
		}
		before = log + processes
		if idle > idleLooks {
			t.Fatalf("the start does nothing:\n%s", processes)
		}
	}
	if code := d.Container.Wait(0); code != 1 {
		t.Fatalf("exit code %d", code)
	}
	return d.Logs()
}

// activity lists the state, the processor time, and the name of each process.
func activity(c *docker.Container) string {
	out, _ := exec.Command("docker", "top", c.ID, "-eo", "pid,stat,cputimes,comm").Output()
	return string(out)
}

// busy tells if a process waits for the disk, or uses the processor. Such a
// process has the state D or R.
func busy(processes string) bool {
	for line := range strings.Lines(processes) {
		if f := strings.Fields(line); len(f) > 1 && strings.ContainsAny(f[1][:1], "DR") {
			return true
		}
	}
	return false
}

func TestBusy(t *testing.T) {
	const head = "PID STAT TIME COMMAND\n"
	for processes, want := range map[string]bool{
		"":                                    false,
		head + "7 Ss 0 tini\n8 Sl 1 postgres": false,
		head + "7 Ss 0 tini\n8 Ts 1 postgres": false,
		head + "7 Ss 0 tini\n8 Ds 1 postgres": true,
		head + "7 Ss 0 tini\n8 R 1 postgres":  true,
	} {
		if got := busy(processes); got != want {
			t.Errorf("%q: busy is %v", processes, got)
		}
	}
}

// TestAlpineVolume follows the advice of the refusal.
func TestAlpineVolume(t *testing.T) {
	s := S3(t)
	t.Parallel()
	volume := docker.Volume(t)
	old := Official(t, "19-alpine", volume, nil)
	sql(t, old, "postgres", seed)
	old.Stop()

	for _, o := range []Options{{Volume: volume}, {Volume: volume, S3: s}, {Volume: volume, Env: map[string]string{"POSTGRES_USER": "missing"}}} {
		log := refusal(t, o)
		contains(t, log, "REFUSED MP220", "Database postgres: the default sort order has no recorded version", "public.by_name", "pg_dump", "The existing data did not change.")
		if strings.Contains(log, "MP201") {
			t.Errorf("the database was open:\n%s", log)
		}
	}
	if files := s.Objects(); len(files) != 0 {
		t.Errorf("the refusal wrote to S3: %v", files)
	}

	again := Official(t, "19-alpine", volume, nil)
	dump, err := again.Exec("pg_dump", "-U", "postgres", "postgres")
	if err != nil {
		t.Fatal(err)
	}
	d := Start(t, Options{Volume: docker.Volume(t), Files: map[string][]byte{"/dump.sql": []byte(dump)}})
	if out, err := d.Exec("psql", "-X", "-v", "ON_ERROR_STOP=1", "-f", "/dump.sql"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got := sql(t, d.Container, "postgres", "set enable_seqscan = off; select count(*) from customers where name = 'B'"); got != "1" {
		t.Errorf("the index finds %s rows", got)
	}
	d.Stop()
	d.Restart()
}

// TestSafeVolumes has databases of other images that do not depend on the
// system.
func TestSafeVolumes(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	for name, c := range map[string]struct {
		tag, initdb string
		unused      bool
	}{
		"Alpine builtin": {"19-alpine", "--locale-provider=builtin --builtin-locale=C.UTF-8", true},
		"Alpine C":       {"19-alpine", "--locale=C", true},
		"Debian":         {"19-trixie", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			volume := docker.Volume(t)
			old := Official(t, c.tag, volume, map[string]string{"POSTGRES_INITDB_ARGS": c.initdb})
			sql(t, old, "postgres", seed)
			old.Stop()
			d := Start(t, Options{Volume: volume})
			log := waitForLog(t, d, "INFO MP201")
			if strings.Contains(log, "WARNING MP221") != c.unused {
				t.Errorf("a warning about unused sort orders: want %v:\n%s", c.unused, log)
			}
			if got := sql(t, d.Container, "postgres", "set enable_seqscan = off; select count(*) from customers where name = 'B'"); got != "1" {
				t.Errorf("the index finds %s rows", got)
			}
			d.Stop()
			d.Restart()
			StandardCheck(t, d, nil)
		})
	}
}

// TestNothingActsBeforeTheCheck has a job and a subscription that begin with
// Postgres. Before a refusal, they must not run. The safe case shows that they
// do run in a normal start.
func TestNothingActsBeforeTheCheck(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	const worker = "logical replication apply worker for subscription"
	for name, safe := range map[string]bool{"safe": true, "refused": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			volume := docker.Volume(t)
			d := Start(t, Options{Volume: volume})
			sql(t, d.Container, "postgres", `create extension pg_cron; create table runs (at timestamptz);`+strange)
			if !safe {
				sql(t, d.Container, "postgres", `create table names (name text collate strange primary key)`)
			}
			// The subscription cannot connect, but its worker tries at once.
			sql(t, d.Container, "postgres", `create subscription s connection 'host=127.0.0.1 port=9 dbname=x' publication p with (connect = false, slot_name = 's')`)
			sql(t, d.Container, "postgres", `alter subscription s enable`)
			sql(t, d.Container, "postgres", `select cron.schedule('each second', '1 second', 'insert into public.runs values (now())')`)
			waitForLog(t, d, worker)
			time.Sleep(2 * time.Second)
			d.Stop()
			// The single-user mode runs no job.
			rows := func() string {
				out := docker.Shell(t, built.image, volume, Root, `gosu postgres postgres --single -D "$PWD/19/docker" postgres <<< "select count(*) from runs"`)
				_, value, _ := strings.Cut(out, ` 1: count = "`)
				value, _, _ = strings.Cut(value, `"`)
				return value
			}
			before := rows()
			if before == "" || before == "0" {
				t.Fatal("the job does not run")
			}
			if !safe {
				log := refusal(t, Options{Volume: volume})
				contains(t, log, "REFUSED MP220", "the sort order public.strange has version 0", "public.names_pkey")
				if strings.Contains(log, worker) {
					t.Errorf("the subscription ran:\n%s", log)
				}
				if after := rows(); after != before {
					t.Errorf("the job ran: %s rows, then %s", before, after)
				}
				return
			}
			d = Start(t, Options{Volume: volume})
			log := waitForLog(t, d, worker)
			if strings.Index(log, worker) < strings.Index(log, "shutting down") {
				t.Errorf("the subscription ran during the check:\n%s", log)
			}
			time.Sleep(2 * time.Second)
			if d.Query("select (count(*) > "+before+")::text from runs") != "true" {
				t.Error("the job does not run after the check")
			}
		})
	}
}

// TestClosedDatabase has a database that accepts no connections. The image
// reads it without a connection, and does not open it.
func TestClosedDatabase(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	d := Start(t, Options{Volume: volume})
	const closed = `the "closed' one`
	quoted := `"` + strings.ReplaceAll(closed, `"`, `""`) + `"`
	sql(t, d.Container, "postgres", `create database `+quoted)
	sql(t, d.Container, closed, seed+strange)
	sql(t, d.Container, "postgres", `create role nobody`)
	// These settings must not change the answer.
	for _, setting := range []string{"role = nobody", "statement_timeout = '1ms'", "search_path = nowhere", "default_transaction_read_only = off"} {
		sql(t, d.Container, "postgres", `alter database `+quoted+` set `+setting)
	}
	sql(t, d.Container, "postgres", `alter database `+quoted+` allow_connections false`)
	d.Stop()
	d.Restart()
	log := waitForLog(t, d, "WARNING MP221")
	contains(t, log, "Database "+closed+": 1 sort orders, for example public.strange.")
	if got := sql(t, d.Container, "postgres", "select count(*) from pg_database where not datallowconn"); got != "2" {
		t.Errorf("%s closed databases", got)
	}
	StandardCheck(t, d, nil)

	sql(t, d.Container, "postgres", `alter database `+quoted+` allow_connections true`)
	// The 1 ms limit can stop even the first SET. Override it only for this connection.
	dsn := "postgresql:///" + url.PathEscape(closed) + "?options=" + url.QueryEscape("-cstatement_timeout=0")
	sql(t, d.Container, dsn, `set role postgres; create index wrong on public.customers (name collate public.strange)`)
	sql(t, d.Container, "postgres", `alter database `+quoted+` allow_connections false`)
	d.Stop()
	contains(t, refusal(t, Options{Volume: volume}), "REFUSED MP220", "Database "+closed+": the sort order public.strange has version 0", "public.wrong")
}
