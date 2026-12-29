package image

import (
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/check"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const (
	restoring = "INFO MP406"
	restored  = "INFO MP407"
)

// restorer returns options for the image in an app of the platform. It restores
// nothing without an approval: see approved.
func restorer(t *testing.T, s *s3.Server, volume string, env ...string) Options {
	t.Helper()
	return Options{Volume: volume, S3: s, Env: with(with(normal, "BUNNYNET_MC_APPID", "app-1"), env...)}
}

// approved does what an operator does. The empty volume refuses, and shows its
// approval. The answer has this approval in the settings, for this volume only.
func approved(t *testing.T, o Options) Options {
	t.Helper()
	log := Refused(t, o)
	contains(t, log, "WARNING MP416", "REFUSED MP420")
	noDatabase(t, o.Volume)
	o.Env = with(o.Env, "RESTORE_APPROVAL", approvalIn(t, log))
	return o
}

// endFile closes the current change file, and returns its name. It is one
// statement: if BACKUP_INTERVAL closes the file before the switch, the name is of
// an empty file, and an idle database never uploads it.
func endFile(d *Database) string {
	d.t.Helper()
	return d.Query("select pg_walfile_name(pg_switch_wal()) from pg_logical_emit_message(false, 'test', 'end')")
}

// lose stops a database without a warning, after all its changes are in S3. Its
// volume is then gone.
func lose(t *testing.T, d *Database) {
	t.Helper()
	file := endFile(d)
	// The tool uploads some files at the same time. Only Postgres knows that all
	// files before this one arrived too.
	arrived := func() bool {
		return d.Query(`select coalesce(last_archived_wal collate "C" >= '`+file+`', false)::text from pg_stat_archiver`) == "true" && uploaded(d.s3, file)
	}
	for deadline := time.Now().Add(30 * time.Second); !arrived(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(file + " is not in S3")
		}
	}
	d.Kill()
}

// TestRestoreLostVolume is the main promise: the volume is gone, and a start
// with an approval brings the database back. The writer proves that no row is
// missing. Each extension gives its answer, and a scheduled job runs again.
func TestRestoreLostVolume(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := Start(t, restorer(t, s, docker.Volume(t), "BACKUP_INTERVAL", "5s"))
	w := write(t, d)
	waitFor(t, d, fullDone, 1, time.Minute)
	waitForRows(t, w, 200)
	d.Query("create table marks as select 'first' as name")
	// This is after the backup, so the restore must repeat it from the changes.
	if err := check.PrepareExtensions(t.Context(), d.Inside(), check.ExtensionNames()...); err != nil {
		t.Fatal(err)
	}
	scheduleJob(d)
	jobRuns(t, d)
	id := d.Query("select system_identifier::text from pg_control_system()")
	w.Stop()
	lose(t, d)

	volume := docker.Volume(t)
	d = Start(t, approved(t, restorer(t, s, volume, "BACKUP_INTERVAL", "5s")))
	contains(t, d.Logs(), restoring, restored, "INFO MP201", "restored log file", notEncrypted)
	if got := d.Query("select system_identifier::text from pg_control_system()"); got != id {
		t.Errorf("the database is %s, want %s", got, id)
	}
	if got := d.Query("select name from marks"); got != "first" {
		t.Errorf("got %q", got)
	}
	jobRuns(t, d)
	// The standard check compares the database with a copy, so nothing may write.
	d.Query("select cron.unschedule('each second')")
	// The check asks only the extensions that are there.
	if got, want := d.Query(`select string_agg(extname, ' ' order by extname collate "C") from pg_extension`), strings.Join(check.ExtensionNames(), " "); got != want {
		t.Errorf("the extensions are:\n%s\nwant:\n%s", got, want)
	}
	// The new timeline has a full backup of its own.
	waitFor(t, d, fullDone, 1, time.Minute)
	StandardCheck(t, d, w)

	// A normal restart is not a restore.
	d.Stop()
	d.Restart()
	if n := strings.Count(d.Logs(), restoring); n != 1 {
		t.Errorf("%d restores", n)
	}
	// The result of a restore can be lost too.
	d.Query("insert into marks values ('second')")
	lose(t, d)
	d = Start(t, approved(t, restorer(t, s, docker.Volume(t))))
	if got := d.Query("select string_agg(name, ' ' order by name) from marks"); got != "first second" {
		t.Errorf("got %q", got)
	}
	if got := d.Query("select substr(pg_walfile_name(pg_current_wal_lsn()), 1, 8)"); got != "00000003" {
		t.Errorf("the timeline is %s", got)
	}
}
