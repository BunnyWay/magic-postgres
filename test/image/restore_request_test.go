package image

import (
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// record is the object with the record of the restores.
func record(name string) string { return "magic-postgres/" + name + "/restore.json" }

// now is the time of the database, for RESTORE_TO.
func now(d *Database) string {
	d.t.Helper()
	time.Sleep(50 * time.Millisecond)
	at := d.Query(`select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`)
	time.Sleep(50 * time.Millisecond)
	return at
}

// part returns the objects of one database.
func part(s *s3.Server, name string) map[string]string {
	all := s.Objects()
	maps.DeleteFunc(all, func(key, _ string) bool { return !strings.HasPrefix(key, "magic-postgres/"+name+"/") })
	return all
}

const names = "select string_agg(name, ' ' order by name) from marks"

// history starts a database with a full backup, a row before a moment, and a
// row after it. All of it is in S3, and the database is gone.
func history(t *testing.T, s *s3.Server, env ...string) (moment string) {
	t.Helper()
	d := Start(t, restorer(t, s, docker.Volume(t), append([]string{"BACKUP_INTERVAL", "5s"}, env...)...))
	waitFor(t, d, fullDone, 1, time.Minute)
	// The tool has the end of a backup only in seconds.
	time.Sleep(time.Second)
	d.Query("create table marks as select 'a' as name")
	moment = now(d)
	d.Query("insert into marks values ('b')")
	lose(t, d)
	return moment
}

// TestRestoreToMoment deletes the volume, and asks for a moment. The same
// moment later gives the newest data, and needs a new approval.
func TestRestoreToMoment(t *testing.T) {
	s := S3(t)
	t.Parallel()
	moment := history(t, s, "BACKUP_PASSPHRASE", "a passphrase")

	env := []string{"BACKUP_INTERVAL", "5s", "BACKUP_PASSPHRASE", "a passphrase", "RESTORE_TO", moment}
	first := approved(t, restorer(t, s, docker.Volume(t), env...))
	d := Start(t, first)
	contains(t, d.Logs(), restoring, restored, "The database has the state of "+strings.TrimRight(strings.TrimSuffix(moment, "Z"), "0"))
	if strings.Contains(d.Logs(), notEncrypted) {
		t.Error("the log says that the backups are not encrypted")
	}
	if strings.Contains(d.Logs(), restoredWAL) {
		t.Error("the log says that pg_wal was a link")
	}
	if strings.Contains(d.Logs(), "MP103") {
		t.Error("the log says that a setting has no effect")
	}
	if got := d.Query(names); got != "a" {
		t.Errorf("the moment has %q", got)
	}
	if content, ok := s.Read(record("shop")); !ok || strings.Contains(string(content), `"open"`) || !strings.Contains(string(content), `"done"`) {
		t.Errorf("the record: %s", content)
	}
	waitFor(t, d, fullDone, 1, time.Minute)
	StandardCheck(t, d, nil)
	d.Query("insert into marks values ('c')")
	lose(t, d)

	used := append(env[:len(env):len(env)], "RESTORE_APPROVAL", first.Env["RESTORE_APPROVAL"])
	refusedEverywhere(t, restorer(t, s, docker.Volume(t), used...), "REFUSED MP417", "already had a result")
	o := restorer(t, s, docker.Volume(t), env...)
	contains(t, Refused(t, o), "WARNING MP416", "so this approval is for the newest data")
	d = Start(t, approved(t, o))
	contains(t, d.Logs(), restored, "already ran one time")
	if got := d.Query(names); got != "a c" {
		t.Errorf("the newest data is %q", got)
	}
}

// TestCopy makes two copies of a database while its own volume is gone. So each
// change in its place is a write of a copy.
func TestCopy(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := Start(t, restorer(t, s, docker.Volume(t), "BACKUP_INTERVAL", "5s"))
	waitFor(t, d, fullDone, 1, time.Minute)
	time.Sleep(time.Second)
	d.Query("create extension pg_cron")
	d.Query("create table ticks (at timestamptz default clock_timestamp())")
	d.Query("create table marks as select 'a' as name")
	d.Query("select cron.schedule('tick', '1 second', 'insert into ticks default values')::text")
	for deadline := time.Now().Add(30 * time.Second); d.Query("select (count(*) > 1)::text from ticks") != "true"; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the job does not run in the original, so this test proves nothing")
		}
	}
	moment := now(d)
	d.Query("insert into marks values ('b')")
	lose(t, d)
	source := part(s, "shop")

	held := func(t *testing.T, d *Database) {
		t.Helper()
		contains(t, d.Logs(), "WARNING MP411")
		if got := d.Query("select count(*)::text || current_setting('cron.launch_active_jobs') from cron.job"); got != "1off" {
			t.Errorf("the job is not there, or not off: %s", got)
		}
		before := d.Query("select count(*)::text from ticks")
		time.Sleep(4 * time.Second)
		if after := d.Query("select count(*)::text from ticks"); after != before {
			t.Errorf("a job ran in the copy: %s rows, and then %s", before, after)
		}
	}
	// Without BACKUP_NAME, the ID of the app selects the place.
	for title, c := range map[string]struct{ name, app, id string }{
		"backup name":  {"copy", "app-1", "copy"},
		"only the app": {"", "Zk3vQ9sLw7TxB2m", "Zk3vQ9sLw7TxB2m"},
	} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			env := []string{"BACKUP_INTERVAL", "5s", "BACKUP_NAME", c.name, "BUNNYNET_MC_APPID", c.app, "RESTORE_FROM", "shop", "RESTORE_TO", moment}
			d := Start(t, approved(t, restorer(t, s, docker.Volume(t), env...)))
			contains(t, d.Logs(), restoring, restored)
			if got := d.Query(names); got != "a" {
				t.Errorf("the copy has %q", got)
			}
			held(t, d)
			secretsStay(t, d, s, c.id)
			// The customer cannot turn the jobs on by accident.
			d.Query("alter system set cron.launch_active_jobs = on")
			waitFor(t, d, fullDone, 1, time.Minute)
			d.Query("insert into marks values ('copy')")
			d.Stop()
			d.Restart()
			held(t, d)
			file := endFile(d)
			for deadline := time.Now().Add(30 * time.Second); !strings.Contains(strings.Join(keys(part(s, c.id)), " "), "/"+file+"-"); time.Sleep(50 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the copy has no backups of its own")
				}
			}
			d.Kill()

			// The copy loses its volume too. It comes back from its own place.
			d = Start(t, approved(t, restorer(t, s, docker.Volume(t), env...)))
			contains(t, d.Logs(), "The data is from test-zone/"+c.id+".", "already ran one time")
			if got := d.Query(names); got != "a copy" {
				t.Errorf("the copy has %q", got)
			}
			held(t, d)
			if !maps.Equal(source, part(s, "shop")) {
				t.Error("the copy changed the place of the original")
			}
		})
	}
}

func keys(m map[string]string) (all []string) {
	for key := range m {
		all = append(all, key)
	}
	return all
}

// TestRecordNotWritten stops S3 between the last step on the volume and the
// record. Nobody can connect until the record is complete, and there is no
// second restore.
func TestRecordNotWritten(t *testing.T) {
	s := S3(t)
	t.Parallel()
	moment := history(t, s)
	o := approved(t, restorer(t, s, docker.Volume(t), "RESTORE_TO", moment))
	var writes atomic.Int32
	s.SetFaults(s3.Fault{Status: http.StatusForbidden, Match: func(r *http.Request) bool {
		return r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "restore.json") && writes.Add(1) > 1
	}})
	contains(t, Refused(t, o), restoring, "ERROR MP409")
	contains(t, Refused(t, o), "ERROR MP409")
	s.SetFaults()
	d := Start(t, o)
	if strings.Contains(d.Logs(), restoring) {
		t.Error("a second restore")
	}
	if got := d.Query(names); got != "a" {
		t.Errorf("got %q", got)
	}
}

// secretsStay checks who can read the key after a restore. The files with it
// are not on the volume, and the record in S3 does not have it.
func secretsStay(t *testing.T, d *Database, s *s3.Server, id string) {
	t.Helper()
	got := root(t, d, `cd /run/magic-postgres; stat -c '%n %a %U:%G' . source.conf backup.conf `+Root+`/19/docker/magic-restore.json`)
	want := ". 750 root:postgres\nsource.conf 640 root:postgres\nbackup.conf 640 root:postgres\n" + Root + "/19/docker/magic-restore.json 600 postgres:postgres"
	if got != want {
		t.Errorf("rights:\n%s\nwant:\n%s", got, want)
	}
	if _, err := d.ExecRoot("gosu", "nobody", "cat", "/run/magic-postgres/source.conf"); err == nil {
		t.Error("a different user can read the key")
	}
	content, ok := s.Read(record(id))
	if !ok || strings.Contains(string(content), s3Key) || strings.Contains(string(content), "secret") {
		t.Errorf("the record: %s", content)
	}
	if out := root(t, d, `grep -rlF '`+s3Key+`' `+Root+` || true`); out != "" {
		t.Errorf("the key is on the volume: %s", out)
	}
	if strings.Contains(d.Logs(), s3Key) {
		t.Error("the key is in the log")
	}
}
