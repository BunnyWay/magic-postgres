package image

import (
	"strconv"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// unreadSlot makes the slot of a replica. Nobody reads its WAL.
func (n *internet) unreadSlot(d *Database) {
	n.t.Helper()
	if _, err := replication(n.allowed, n.host(), replicaRole, replicaPassword, "require", "CREATE_REPLICATION_SLOT "+replicaRole+" PHYSICAL (RESERVE_WAL true)"); err != nil {
		n.t.Fatal(err)
	}
	if d.Query("select count(*) from pg_replication_slots where restart_lsn is not null and not active") != "1" {
		n.t.Fatal("the slot retains no WAL")
	}
}

// noReplication expects nothing of the replication on the volume.
func noReplication(t *testing.T, d *Database) {
	t.Helper()
	for what, query := range map[string]string{
		"replication role": "select rolname::text from pg_roles where rolname = '" + replicaRole + "'",
		"replication slot": "select slot_name::text from pg_replication_slots",
		"saved WAL limit":  savedLimit,
	} {
		if got := d.Query(query); got != "<nil>" {
			t.Errorf("the volume has a %s: %s", what, got)
		}
	}
}

// TestUpdateFromRelease updates a database of 19.0-v3 without the settings of a
// replica, and goes back.
func TestUpdateFromRelease(t *testing.T) {
	image, _ := build(t)
	t.Parallel()
	for name, backups := range map[string]bool{"without backups": false, "with backups": true} {
		t.Run(name, func(t *testing.T) {
			var s *s3.Server
			if backups {
				s = S3(t)
			}
			t.Parallel()
			u := newUpdate(t, s, release3)
			for _, next := range []string{image, release3} {
				u.Stop()
				u.run(next)
				u.moreRows()
				noReplication(t, u.Database)
				if backups {
					u.nextBackup()
					waitFor(t, u.Database, fullDone, 1, patience)
				}
			}
			StandardCheck(t, u.Database, u.w)
		})
	}
}

// walPeak writes more WAL than each limit of a test, and returns the largest size
// of the WAL folder in MB.
func walPeak(t *testing.T, d *Database) int {
	t.Helper()
	const written = 300
	peak := 0
	for range written / 10 {
		changes(t, d, 10)
		size, err := strconv.Atoi(d.Query("select (sum(size) / 1048576)::int::text from pg_ls_waldir()"))
		if err != nil {
			t.Fatal(err)
		}
		peak = max(peak, size)
	}
	t.Logf("%d MB of writes, and at most %d MB in the WAL folder", written, peak)
	return peak
}

// TestReplicaRollback goes back to 19.0-v3 on the volume of a primary. The slot
// of the replica retains WAL, and nobody reads it.
func TestReplicaRollback(t *testing.T) {
	image, _ := build(t)
	t.Parallel()
	const (
		limit = guarded / 2
		// PostgreSQL keeps the limit, WAL up to the next checkpoint, and WAL during it.
		bound  = limit + 2*64
		config = "wal_level = logical\nmin_wal_size = 16MB\nmax_wal_size = 64MB\nmax_slot_wal_keep_size = -1"
	)
	primary := func(t *testing.T, o Options) (*internet, *update) {
		n := newInternet(t)
		o.Volume = docker.SmallVolume(t, image, smallVolume)
		o.Env = with(o.Env, "POSTGRES_PASSWORD", Password, "ALLOWED_IPS", n.list(), "POSTGRES_CONFIG", config)
		u := &update{t: t, o: o}
		u.Database = Start(t, u.o)
		n.Join(u.Container, n.server)
		n.unreadSlot(u.Database)
		expect(t, u.Database, "status", patience, "Replica  ")
		u.Query("create table marks (n int primary key)")
		u.mark()
		u.w = write(t, u.Database)
		waitForRows(t, u.w, 50)
		u.Stop()
		return n, u
	}

	// POSTGRES_CONFIG does not replace the saved limit.
	t.Run("replication on", func(t *testing.T) {
		t.Parallel()
		n, u := primary(t, Options{Env: map[string]string{"REPLICA_PASSWORD": replicaPassword}})
		u.run(release3)
		u.moreRows()
		n.server++
		n.Join(u.Container, n.server)
		if got := u.Query("show max_slot_wal_keep_size"); got != strconv.Itoa(limit)+"MB" {
			t.Errorf("the WAL limit is %s", got)
		}

		// The changelog says what the role can do until the volume has no role.
		out, err := replication(n.allowed, n.host(), replicaRole, replicaPassword, "require", identify)
		fails(t, "replication login", noRule, out, err)
		session := func(sql string) (string, error) {
			return n.allowed.Exec("env", "PGPASSWORD="+replicaPassword, "psql", "-XwAtc", sql,
				"host="+n.host()+" user="+replicaRole+" dbname="+u.Name+" sslmode=require")
		}
		out, err = session("select count(*) from marks")
		fails(t, "table of the customer", "permission denied", out, err)
		u.Query("select pg_create_physical_replication_slot('of_customer')")
		for _, sql := range []string{
			"select pg_drop_replication_slot('of_customer')",
			"select pg_create_logical_replication_slot('made_by_role', 'test_decoding')",
		} {
			if out, err := session(sql); err != nil {
				t.Errorf("%s: %s %v", sql, out, err)
			}
		}
		u.Query("insert into marks values (-1)")
		if out, err := session("select data from pg_logical_slot_get_changes('made_by_role', null, null) where data like '%marks%'"); err != nil || !strings.Contains(out, "INSERT: n[integer]:-1") {
			t.Errorf("the role reads no change of a table: %s %v", out, err)
		}
		if out, err := session("select pg_drop_replication_slot('made_by_role')"); err != nil {
			t.Errorf("%s %v", out, err)
		}
		u.Query("delete from marks where n = -1")

		if peak := walPeak(t, u.Database); peak > bound {
			t.Errorf("the WAL folder has %d MB, want at most %d MB", peak, bound)
		}
		if got := u.Query("select wal_status from pg_replication_slots"); got != "lost" {
			t.Errorf("the slot is %s", got)
		}
		u.rows()
		StandardCheck(t, u.Database, u.w)
	})

	// Here, the command of the container turns the limit of 19.0-v3 off. It has priority
	// over the saved limit, so only the turn-off step prevents WAL without a limit.
	t.Run("replication off", func(t *testing.T) {
		t.Parallel()
		_, u := primary(t, Options{Args: []string{"postgres", "-c", "max_slot_wal_keep_size=-1"}, Env: map[string]string{"REPLICA_PASSWORD_FILE": "/replica-password"},
			Files: map[string][]byte{"/replica-password": []byte(replicaPassword)}})
		delete(u.o.Env, "REPLICA_PASSWORD_FILE")
		u.run(image)
		u.moreRows()
		// The changelog uses this line to see that replication is off.
		if status, ok := console(u.Database, "status"); !ok || strings.Contains(status, "Replica") {
			t.Errorf("the status shows a replica:\n%s", status)
		}
		u.Stop()
		u.run(release3)
		u.moreRows()
		noReplication(t, u.Database)
		if peak := walPeak(t, u.Database); peak > bound {
			t.Errorf("the WAL folder has %d MB, want at most %d MB", peak, bound)
		}
		u.rows()
		StandardCheck(t, u.Database, u.w)
	})
}

// TestReplicaVolumeRollback starts 19.0-v3 on the volume of a replica. MP204 names
// the outer folder, so an operator can also set PGDATA to this one.
func TestReplicaVolumeRollback(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	p := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv()})
	n.Join(p.Container, serverHost)
	p.Query("create table kept as select 7 as n")
	o := Options{Volume: docker.Volume(t), Env: n.replicaEnv()}
	r := n.follow(p, o)
	caughtUp(t, p, r)
	r.Stop()

	const folder = Root + "/19/docker.replica"
	o.Image = release3
	for _, c := range []struct{ pgdata, code string }{
		{"", "MP204"}, {folder, "MP205"}, {folder + "/data", "MP213"},
	} {
		t.Run(c.code, func(t *testing.T) {
			o := o
			if c.pgdata != "" {
				o.Env = with(o.Env, "PGDATA", c.pgdata)
			}
			refusedUnchanged(t, o, "REFUSED "+c.code)
		})
	}

	// The new image then continues with the same copy.
	p.Query("insert into kept values (8)")
	o.Image = ""
	r = Run(t, o)
	n.Join(r.Container, replicaHost+1)
	r.of(p)
	caughtUp(t, p, r)
	if got := r.Query("select string_agg(n::text, ' ' order by n) from kept"); got != "7 8" {
		t.Errorf("the replica has %q", got)
	}
}
