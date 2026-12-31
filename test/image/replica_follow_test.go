package image

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
)

const (
	replicaOffline  = "WARNING MP524"
	replicaAway     = "WARNING MP526"
	replicaOutdated = "WARNING MP527"
	needsCopy       = "not connected. This replica needs a new copy. See MP527 in the log."
	// quickTimeouts end a silent connection after 5 seconds, and not after 60.
	quickTimeouts = "wal_sender_timeout = 5s\nwal_receiver_timeout = 5s"
)

// statusIs waits until a line of the status has a value.
func statusIs(t *testing.T, d *Database, name, want string) {
	t.Helper()
	for deadline := time.Now().Add(40 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		got := statusValue(t, d, name)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %q, want %q", name, got, want)
		}
	}
}

// lagOver waits until the lag in the status is larger than some bytes.
func lagOver(t *testing.T, d *Database, least int64) int64 {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		var lag int64
		value := statusValue(t, d, "Replica lag")
		if _, err := fmt.Sscanf(value, "%d bytes", &lag); err == nil && lag > least {
			return lag
		}
		if time.Now().After(deadline) {
			t.Fatalf("the lag is %q, want more than %d bytes", value, least)
		}
	}
}

func bothCurrent(t *testing.T, p, r *Database) {
	t.Helper()
	statusIs(t, p, "Replica", "connected")
	statusIs(t, r, "Primary", "connected")
	statusIs(t, p, "Replica lag", "current")
	statusIs(t, r, "Replica lag", "current")
}

// sameCopy proves that the replica continued with its first copy.
func sameCopy(t *testing.T, r *Database) {
	t.Helper()
	log := r.Logs()
	if strings.Count(log, copyStarts) != 1 || strings.Contains(log, replicaOutdated) {
		t.Error("the replica made or asked for a new copy")
	}
}

// slotFree waits until the primary sees that the replica is away.
func slotFree(t *testing.T, p *Database) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); p.Query("select active::text from pg_replication_slots") != "false"; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the primary does not see the cut")
		}
	}
}

// TestReplicaReconnects cuts the network without a message to both sides.
func TestReplicaReconnects(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	n := newInternet(t)
	p := Start(t, Options{Volume: docker.SmallVolume(t, image, smallVolume), Env: n.primaryEnv("POSTGRES_CONFIG", quickTimeouts)})
	n.Join(p.Container, serverHost)
	r := n.follow(p, Options{Volume: docker.Volume(t), Env: n.replicaEnv("POSTGRES_CONFIG", quickTimeouts)})
	if got := statusValue(t, r, "Role"); got != "read-only replica" {
		t.Errorf("the role is %q", got)
	}
	before := time.Now().Add(-time.Second)
	p.Query("create table changed as select 1 as n")
	caughtUp(t, p, r)
	bothCurrent(t, p, r)
	replayed := statusValue(t, r, "Last replayed change")
	if at, err := time.Parse(time.RFC3339, replayed); err != nil || at.Before(before.Truncate(time.Second)) || at.After(time.Now()) {
		t.Errorf("the last replayed change is %q", replayed)
	}

	// The replica has the changes, but does not replay them.
	r.Query("select pg_wal_replay_pause()")
	changes(t, p, 5)
	first := lagOver(t, r, 4_000_000)
	changes(t, p, 5)
	lagOver(t, r, first+4_000_000)
	r.Query("select pg_wal_replay_resume()")
	bothCurrent(t, p, r)

	w := write(t, p)
	writesOn(t, w)
	n.Leave(r.Container)
	statusIs(t, p, "Replica", "not connected")
	statusIs(t, r, "Primary", "not connected")
	// Nobody tells the replica what the primary has now.
	statusIs(t, r, "Replica lag", "not known")
	first = lagOver(t, p, 0)
	changes(t, p, 20)
	lagOver(t, p, first+19_000_000)
	writesOn(t, w)
	if kept, limit := statusBytes(t, p, "Retained WAL"), statusBytes(t, p, "WAL limit"); kept < 19_000_000 || kept > limit {
		t.Errorf("the primary keeps %d bytes, with the limit %d", kept, limit)
	}
	r.Query("select count(*)::text from changed")
	n.Join(r.Container, replicaHost)
	statusIs(t, r, "Primary", "connected")
	hasRows(t, p, r, w)
	bothCurrent(t, p, r)
	sameCopy(t, r)
	StandardCheck(t, p, w)
}

// TestReplicaRestarts stops and kills each side, while the primary gets writes.
func TestReplicaRestarts(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	p := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv()})
	n.Join(p.Container, serverHost)
	r := n.follow(p, Options{Volume: docker.Volume(t), Env: n.replicaEnv()})
	w := write(t, p)
	starts := 1
	ready := func() {
		t.Helper()
		starts++
		waitFor(t, r, replicaReady, starts, time.Minute)
		r.Wait()
	}
	for _, stop := range []func(){r.Stop, r.Kill} {
		writesOn(t, w)
		stop()
		writesOn(t, w)
		r.RestartNoWait()
		ready()
		attached(t, p)
	}
	for _, stop := range []func(){p.Stop, p.Kill} {
		writesOn(t, w)
		stop()
		p.Restart()
		w.MoveTo(p.Inside())
		attached(t, p)
		statusIs(t, r, "Primary", "connected")
		writesOn(t, w)
	}
	if log := r.Logs(); strings.Contains(log, replicaAway) || strings.Contains(log, replicaOffline) {
		t.Error("a short restart gives a warning")
	}

	// Without a primary, the replica starts with old data.
	r.Stop()
	p.Stop()
	r.RestartNoWait()
	ready()
	contains(t, r.Logs(), replicaOffline, "The primary does not answer.", `"event":"replica_disconnected","code":"MP524"`)
	if r.Query("select (count(*) > 0)::text from magic_writer") != "true" {
		t.Error("the replica gives no old rows")
	}
	statusIs(t, r, "Primary", "not connected")
	statusIs(t, r, "Replica lag", "not known")
	p.Restart()
	w.MoveTo(p.Inside())
	attached(t, p)
	writesOn(t, w)
	hasRows(t, p, r, w)
	bothCurrent(t, p, r)
	sameCopy(t, r)
	StandardCheck(t, p, w)
}

// TestReplicaNewCopy: the primary drops the WAL of a replica that is away. A new
// container with an empty volume takes its place.
func TestReplicaNewCopy(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	n := newInternet(t)
	p := Start(t, Options{Volume: docker.SmallVolume(t, image, smallVolume),
		Env: n.primaryEnv("POSTGRES_CONFIG", quickTimeouts+"\nmin_wal_size = 16MB\nmax_wal_size = 64MB")})
	n.Join(p.Container, serverHost)
	w := write(t, p)
	old := n.follow(p, Options{Volume: docker.Volume(t), Env: n.replicaEnv("POSTGRES_CONFIG", quickTimeouts)})
	writesOn(t, w)
	n.Leave(old.Container)
	statusIs(t, old, "Primary", "not connected")
	for range 30 {
		changes(t, p, 10)
		if strings.Contains(p.Logs(), "WARNING MP506") {
			break
		}
	}
	waitFor(t, p, "WARNING MP506", 1, 10*time.Second)
	waitSlotDrop(t, p)

	// The old replica comes back after the new one. So it finds a good slot, but
	// not its own WAL.
	young := Run(t, Options{Volume: docker.Volume(t), Env: n.replicaEnv("POSTGRES_CONFIG", quickTimeouts)})
	n.Join(young.Container, replicaHost+1)
	young.of(p)
	attached(t, p)
	statusIs(t, young, "Primary", "connected")
	n.Join(old.Container, replicaHost)
	waitFor(t, old, replicaOutdated, 1, 30*time.Second)
	contains(t, old.Logs(), "The primary has no WAL for this replica.", "Start a new replica app with an empty volume.", `"event":"replica_outdated","code":"MP527"`)
	const rows = "select count(*)::text from magic_writer"
	kept := old.Query(rows)
	statusIs(t, old, "Primary", needsCopy)
	lag := lagOver(t, old, 0)
	changes(t, p, 10)
	lagOver(t, old, lag+9_000_000)
	attached(t, p)
	statusIs(t, young, "Primary", "connected")
	// The next start of the old one also leaves the slot alone, and deletes nothing.
	old.Stop()
	old.RestartNoWait()
	waitFor(t, old, replicaReady, 2, time.Minute)
	old.Wait()
	statusIs(t, old, "Primary", needsCopy)
	if got := old.Query("select current_setting('primary_conninfo') || current_setting('primary_slot_name') || current_setting('recovery_target_timeline')"); got != "current" {
		t.Errorf("the old replica starts with %q", got)
	}
	if got := old.Query(rows); kept == "0" || got != kept {
		t.Errorf("the old replica has %s rows, and had %s", got, kept)
	}
	if strings.Count(old.Logs(), replicaOutdated) != 2 || strings.Count(old.Logs(), copyStarts) != 1 {
		t.Error("the old replica gives a wrong number of messages")
	}
	// The old one never takes the free place of the new one.
	young.Stop()
	time.Sleep(12 * time.Second)
	if p.Query("select count(*)::text from pg_replication_slots where not active") != "1" {
		t.Error("the old replica uses the slot of the new one")
	}
	young.RestartNoWait()
	waitFor(t, young, replicaReady, 2, time.Minute)
	young.Wait()
	attached(t, p)
	hasRows(t, p, young, w)
	bothCurrent(t, p, young)
	StandardCheck(t, p, w)
}

// TestReplicaStreamEnds: a replica that needs a new copy leaves a new slot alone
// without a restart. It also ends a stream that starts again.
func TestReplicaStreamEnds(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	p := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv("POSTGRES_CONFIG", quickTimeouts)})
	n.Join(p.Container, serverHost)
	r := n.follow(p, Options{Volume: docker.Volume(t), Env: n.replicaEnv("POSTGRES_CONFIG", quickTimeouts)})
	attached(t, p)
	caughtUp(t, p, r)
	n.Leave(r.Container)
	statusIs(t, r, "Primary", "not connected")
	slotFree(t, p)
	p.Query("select pg_drop_replication_slot('" + replicaRole + "')")
	n.Join(r.Container, replicaHost)
	waitFor(t, r, replicaOutdated, 1, 30*time.Second)

	// The primary still has the WAL, so only the replica itself can stay away.
	p.Query("select pg_create_physical_replication_slot('" + replicaRole + "', true)::text")
	const received = "select pg_last_wal_receive_lsn()::text"
	before := r.Query(received)
	changes(t, p, 5)
	alone := func(when string) {
		t.Helper()
		// PostgreSQL tries again after 5 seconds.
		for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			if p.Query("select active::text from pg_replication_slots") != "false" {
				t.Fatalf("%s, the replica uses the slot", when)
			}
		}
	}
	alone("after the warning")
	if after := r.Query(received); after != before {
		t.Errorf("the replica gets WAL from %s to %s", before, after)
	}

	// An administrator ends the pause, and the stream starts.
	r.Query(`do $$ begin
		perform pg_wal_replay_resume();
		for i in 1..500 loop
			perform pg_stat_clear_snapshot(), pg_sleep(0.01);
			if exists (select from pg_stat_activity where backend_type = 'walreceiver') then return; end if;
		end loop;
		raise 'no stream starts, so the test proves nothing';
	end $$`)
	time.Sleep(3 * time.Second)
	alone("after the end of the pause")
	if got := r.Query("select pg_get_wal_replay_pause_state() || (select count(*) from pg_stat_activity where backend_type = 'walreceiver')"); got != "paused0" {
		t.Errorf("the replica has the state %q", got)
	}
	statusIs(t, r, "Primary", needsCopy)
}

// TestReplicaSlotTaken: a different receiver holds the slot, but the primary still
// has the WAL. The replica gives the reason, and later continues with its copy.
func TestReplicaSlotTaken(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	p := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv("POSTGRES_CONFIG", quickTimeouts)})
	n.Join(p.Container, serverHost)
	r := n.follow(p, Options{Volume: docker.Volume(t), Env: n.replicaEnv("POSTGRES_CONFIG", quickTimeouts)})
	w := write(t, p)
	attached(t, p)
	n.Leave(r.Container)
	slotFree(t, p)
	taken := make(chan error, 1)
	go func() {
		_, err := n.allowed.Exec("env", "PGPASSWORD="+replicaPassword, "pg_receivewal", "-D", "/tmp", "--slot", replicaRole,
			"-d", "host="+n.host()+" user="+replicaRole+" sslmode=require")
		taken <- err
	}()
	attached(t, p)
	n.Join(r.Container, replicaHost)
	waitFor(t, r, replicaAway, 1, 90*time.Second)
	contains(t, r.Logs(), "A different replica can have the place of this one.")
	statusIs(t, r, "Primary", "not connected")
	n.allowed.Kill()
	<-taken
	statusIs(t, r, "Primary", "connected")
	hasRows(t, p, r, w)
	bothCurrent(t, p, r)
	sameCopy(t, r)
}

// TestReplicaIdle: with long timeouts, an idle primary sends nothing for a minute.
// The replica stays current.
func TestReplicaIdle(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	const longTimeouts = "wal_sender_timeout = 120s\nwal_receiver_timeout = 120s"
	p := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv("POSTGRES_CONFIG", longTimeouts+"\nautovacuum = off")})
	n.Join(p.Container, serverHost)
	r := n.follow(p, Options{Volume: docker.Volume(t), Env: n.replicaEnv("POSTGRES_CONFIG", longTimeouts)})
	p.Query("create table idle as select 1 as n")
	p.Query("checkpoint")
	caughtUp(t, p, r)
	bothCurrent(t, p, r)
	const silence = "select extract(epoch from clock_timestamp() - last_msg_receipt_time)::int::text from pg_stat_wal_receiver"
	longest := 0
	for deadline := time.Now().Add(3 * time.Minute); longest < 52; time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("the longest silence is %d seconds, so the test proves nothing", longest)
		}
		seconds, err := strconv.Atoi(r.Query(silence))
		if err != nil {
			t.Fatal(err)
		}
		longest = max(longest, seconds)
		// Directly after a message, the replica can still replay it.
		link, lag := statusValue(t, r, "Primary"), statusValue(t, r, "Replica lag")
		if link != "connected" || seconds >= 5 && lag != "current" {
			t.Fatalf("after a silence of %d seconds, the primary is %q and the lag %q", seconds, link, lag)
		}
	}
	// The same silence without an answer is a cut.
	n.Leave(r.Container)
	statusIs(t, r, "Primary", "not connected")
	statusIs(t, r, "Replica lag", "not known")
}

// TestReplicaOfNewHistory restores the primary to a moment that the replica
// already passed. Both then have the same identity, and different rows.
func TestReplicaOfNewHistory(t *testing.T) {
	s := S3(t)
	t.Parallel()
	n := newInternet(t)
	env := n.primaryEnv("BACKUP_INTERVAL", "5s", "BUNNYNET_MC_APPID", "app-1")
	first := Start(t, Options{S3: s, Volume: docker.Volume(t), Env: env})
	n.Join(first.Container, serverHost)
	waitFor(t, first, fullDone, 1, time.Minute)
	r := n.follow(first, Options{Volume: docker.Volume(t), Env: n.replicaEnv()})
	first.Query("create table history as select 'both' as name")
	time.Sleep(time.Second)
	moment := now(first)
	time.Sleep(time.Second)
	first.Query("insert into history values ('old')")
	caughtUp(t, first, r)
	lose(t, first)
	p := Start(t, approved(t, Options{S3: s, Volume: docker.Volume(t), Env: with(env, "RESTORE_TO", moment)}))
	p.Query("insert into history values ('new')")
	n.Join(p.Container, serverHost)

	const rows = "select string_agg(name, ' ' order by name) from history"
	const newer = "The primary came back from a backup, so its history is different."
	starts, warnings := 1, 0
	check := func(when string) {
		t.Helper()
		warnings++
		waitFor(t, r, replicaOutdated, warnings, time.Minute)
		waitFor(t, r, replicaReady, starts, time.Minute)
		r.Wait()
		statusIs(t, r, "Primary", needsCopy)
		if got := r.Query(rows); got != "both old" {
			t.Errorf("%s, the replica has %q", when, got)
		}
	}
	// forget makes a replica that did not see the restore.
	forget := func(more string) {
		t.Helper()
		root(t, r, "cd "+Root+"/19/docker.replica; sed -i s/outdated/complete/ state.json; grep -q complete state.json; "+more)
	}
	restart := func() {
		t.Helper()
		r.Stop()
		r.RestartNoWait()
		starts++
	}
	check("after the restore")
	contains(t, r.Logs(), newer)
	if got := p.Query(rows); got != "both new" {
		t.Fatalf("the restored primary has %q, so the test proves nothing", got)
	}

	// The volume has the start of the new history. PostgreSQL alone does not
	// start with it, and no primary answers now. The replica can stop its search
	// before it gets this file, so the test writes it.
	const history = "/pg_wal/00000002.history"
	r.Put(Root+"/19/docker.replica/data"+history, root(t, p, "cat "+Root+"/19/docker"+history)+"\n", "postgres")
	n.Leave(r.Container)
	forget("true")
	restart()
	check("after a restart without the primary")
	if strings.Count(r.Logs(), newer) != 2 {
		t.Error("the replica does not see the newer history on its volume")
	}

	n.Join(r.Container, replicaHost)
	young := Run(t, Options{Volume: docker.Volume(t), Env: n.replicaEnv()})
	n.Join(young.Container, replicaHost+1)
	young.of(p)
	attached(t, p)
	caughtUp(t, p, young)
	if got, want := young.Query(rows), p.Query(rows); got != want {
		t.Errorf("the new copy has %q, want %q", got, want)
	}

	// The slot of the new replica is free now. The old one must not use it.
	young.Stop()
	forget("rm data" + history)
	restart()
	check("with the slot of a different replica")
	if p.Query("select count(*)::text from pg_replication_slots where active") != "0" {
		t.Error("the old replica uses the slot")
	}
}

// TestReplicaSmallSetting gives the primary a larger setting, first while the
// replica runs.
func TestReplicaSmallSetting(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	volume, copied := docker.Volume(t), docker.Volume(t)
	p := Start(t, Options{Volume: volume, Env: n.primaryEnv()})
	n.Join(p.Container, serverHost)
	p.Query("create table kept as select 7 as n")
	r := n.follow(p, Options{Volume: copied, Env: n.replicaEnv()})
	attached(t, p)
	caughtUp(t, p, r)
	p.Stop()
	p = Start(t, Options{Volume: volume, Env: n.primaryEnv("POSTGRES_CONFIG", "max_connections = 150")})
	n.Join(p.Container, serverHost)
	const names = "max_connections is 100, and the primary has 150."
	waitFor(t, r, "WARNING MP528", 1, time.Minute)
	contains(t, r.Logs(), names, `"event":"replica_setting","code":"MP528"`)
	if r.Query("select n::text from kept") != "7" {
		t.Error("the replica gives no rows")
	}
	p.Query("insert into kept values (8)")
	lagOver(t, r, 0)
	r.Stop()
	if strings.Count(r.Logs(), "WARNING MP528") != 1 {
		t.Error("the warning comes again")
	}

	r.Container.Restart()
	if code := r.Container.Wait(time.Minute); code != 1 {
		t.Errorf("the exit code is %d", code)
	}
	contains(t, r.Logs(), "ERROR MP529", `"event":"start_failed","code":"MP529"`)
	if strings.Count(r.Logs(), names) != 2 {
		t.Error("the error does not name the setting")
	}

	r = n.follow(p, Options{Volume: copied, Env: n.replicaEnv("POSTGRES_CONFIG", "max_connections = 150")})
	caughtUp(t, p, r)
	if got := r.Query("select string_agg(n::text, ' ' order by n) from kept"); got != "7 8" || strings.Contains(r.Logs(), copyStarts) {
		t.Errorf("the replica has %q", got)
	}
	bothCurrent(t, p, r)
}
