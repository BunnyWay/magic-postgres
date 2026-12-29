package image

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const fullDone = "INFO MP308"

// waitFor waits until the log has a text a number of times.
func waitFor(t *testing.T, d *Database, text string, times int, limit time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(limit); strings.Count(d.Logs(), text) < times; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) || d.Stopped() {
			t.Fatalf("%q is not %d times in the log", text, times)
		}
	}
}

// fulls lists the full backups in S3.
func fulls(s *s3.Server) []string {
	found := map[string]bool{}
	for key := range s.Objects() {
		rest, ok := strings.CutPrefix(key, place+"backup/main/")
		label, file, _ := strings.Cut(rest, "/")
		if ok && file == "backup.manifest" && strings.HasSuffix(label, "F") {
			found[label] = true
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// refusedEverywhere expects a refusal that changes neither the volume nor S3.
func refusedEverywhere(t *testing.T, o Options, texts ...string) {
	t.Helper()
	before := o.S3.Objects()
	refusedUnchanged(t, o, texts...)
	if !maps.Equal(before, o.S3.Objects()) {
		t.Error("the storage zone changed")
	}
}

// TestFirstBackup turns backups on for a new database. The customer sets only
// S3, and gets a backup that works.
func TestFirstBackup(t *testing.T) {
	s := S3(t)
	t.Parallel()
	image, _ := build(t)
	d := Start(t, Options{Volume: docker.SmallVolume(t, image, largeVolume), S3: s})
	contains(t, d.Logs(), "Backups: on. The place in S3 is /magic-postgres/shop/repo.")
	w := write(t, d)
	waitFor(t, d, fullDone, 1, time.Minute)
	waitForRows(t, w, 50)

	// No secret is in the log, in a command, in the environment of Postgres, or
	// in the backup.
	seen, err := d.Exec("bash", "-c", "cat /proc/[0-9]*/cmdline /proc/$(head -1 "+Root+"/19/docker/postmaster.pid)/environ 2>/dev/null | tr '\\0' ' '; true")
	if err != nil || !strings.Contains(seen, "postgres") {
		t.Fatalf("%v %s", err, seen)
	}
	texts := map[string]string{"log": d.Logs(), "commands": seen}
	for key := range s.Objects() {
		content, _ := s.Read(key)
		texts[key] = string(content)
	}
	for where, text := range texts {
		if strings.Contains(text, s3Key) || strings.Contains(text, Password) {
			t.Errorf("a secret is in: %s", where)
		}
	}
	// Without a passphrase, a good setup has one warning.
	if log := d.Logs(); strings.Count(log, "[magic] WARNING") != 1 || !strings.Contains(log, notEncrypted) {
		t.Errorf("the log has other warnings:\n%s", log)
	}

	// A start with a good backup does not make a new one.
	d.Stop()
	d.Restart()
	w.MoveTo(d.Inside())
	waitForRows(t, w, 50)
	time.Sleep(12 * time.Second)
	if got := fulls(s); len(got) != 1 {
		t.Errorf("full backups: %v", got)
	}
	StandardCheck(t, d, w)
}

// TestBackupsForExistingDatabase turns backups on for a volume that has data.
func TestBackupsForExistingDatabase(t *testing.T) {
	s := S3(t)
	t.Parallel()
	volume := docker.Volume(t)
	first := Start(t, Options{Volume: volume})
	first.Query("create table a as select n, md5(n::text) from generate_series(1, 50000) n")
	first.Stop()
	fast := with(normal, "BACKUP_INTERVAL", "5s")
	d := Start(t, Options{Volume: volume, S3: s, Env: fast})
	waitFor(t, d, fullDone, 1, time.Minute)
	StandardCheck(t, d, nil)

	// Without backups for some time, the change files have a gap.
	d.Stop()
	off := Start(t, Options{Volume: volume, S3: s, Env: with(normal, "BACKUPS", "off")})
	contains(t, off.Logs(), "WARNING MP302")
	off.Query("insert into a select n from generate_series(50001, 100000) n")
	off.Query("select pg_switch_wal()")
	off.Stop()
	again := Start(t, Options{Volume: volume, S3: s, Env: fast})
	again.Query("insert into a values (0)")
	waitFor(t, again, "WARNING MP313", 1, time.Minute)
	waitFor(t, again, fullDone, 1, time.Minute)
	if got := fulls(s); len(got) != 2 {
		t.Errorf("full backups: %v", got)
	}
	StandardCheck(t, again, nil)
}

// TestBackupsForOfficialVolume has large change files, and a different number
// for the user postgres.
func TestBackupsForOfficialVolume(t *testing.T) {
	s := S3(t)
	t.Parallel()
	image, _ := build(t)
	volume := docker.Volume(t)
	env := with(normal, "POSTGRES_USER", "shop")
	old := Official(t, "19-trixie", volume, env)
	if out, err := old.Exec("psql", "-U", "shop", "-c", "create table a as select n, md5(n::text) from generate_series(1, 50000) n"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	old.Stop()
	docker.Shell(t, image, volume, Root, "chown -R 70:70 19")
	d := Start(t, Options{Volume: volume, S3: s, Env: with(env, "BACKUP_INTERVAL", "5s")})
	contains(t, d.Logs(), "INFO MP217", "16MB")
	waitFor(t, d, fullDone, 1, time.Minute)
	StandardCheck(t, d, nil)
	d.Stop()

	// The backup tool needs this user.
	contains(t, Refused(t, Options{Volume: volume, S3: s, Env: map[string]string{"POSTGRES_USER": "other"}}),
		"ERROR MP310", "The user other cannot log in")
}

// slowBackup makes the upload of the first backup endless.
func slowBackup(s *s3.Server) {
	s.SetFaults(s3.Fault{Delay: time.Hour, Match: func(r *http.Request) bool {
		return r.Method != http.MethodGet && strings.Contains(r.URL.Path, "/backup/main/2") && strings.Contains(r.URL.Path, "/bundle/")
	}})
}

// TestFirstBackupInterrupted crashes, and then stops, during the first backup.
// The volume can continue. Without the volume, the image does not create a
// database.
func TestFirstBackupInterrupted(t *testing.T) {
	s := S3(t)
	t.Parallel()
	backupBegins := func() {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); s.Affected() == 0; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("no backup began")
			}
		}
	}
	slowBackup(s)
	d := Start(t, Options{Volume: docker.Volume(t), S3: s, Env: with(normal, "BACKUP_INTERVAL", "5s")})
	d.Query("create table a as select 7 as n")
	backupBegins()
	d.Kill()
	s.SetFaults()
	if got := fulls(s); len(got) != 0 {
		t.Fatalf("the backup was not interrupted: %v", got)
	}
	refusedEverywhere(t, Options{Volume: docker.Volume(t), S3: s}, "REFUSED MP307")

	slowBackup(s)
	d.Restart()
	backupBegins()
	begin := time.Now()
	d.Stop()
	if code := d.Container.Wait(time.Second); code != 0 || time.Since(begin) > 20*time.Second {
		t.Errorf("exit code %d after %v", code, time.Since(begin))
	}
	s.SetFaults()

	d.Restart()
	waitFor(t, d, fullDone, 1, time.Minute)
	if got := d.Query("select n::text from a"); got != "7" {
		t.Errorf("got %q", got)
	}
	StandardCheck(t, d, nil)
}

// TestEmptyVolumeWithBackup shows that no setting creates an empty database
// while a backup exists, or while the customer asks for old data.
func TestEmptyVolumeWithBackup(t *testing.T) {
	s := S3(t)
	t.Parallel()
	refusedEverywhere(t, Options{Volume: docker.Volume(t), S3: s, Env: with(normal, "RESTORE_FROM", "other")}, "REFUSED MP420", "There is no approval")
	refusedEverywhere(t, Options{Volume: docker.Volume(t), S3: s, Env: with(normal, "RESTORE_TO", "2026-01-01T00:00:00Z")}, "REFUSED MP420", "There is no approval")

	d := Start(t, Options{Volume: docker.Volume(t), S3: s})
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Kill()
	refusedEverywhere(t, Options{Volume: docker.Volume(t), S3: s}, "REFUSED MP420")
	refusedEverywhere(t, Options{Volume: docker.Volume(t), S3: s, Env: with(normal, "AUTO_RESTORE", "off")}, "REFUSED MP402")
	refusedEverywhere(t, Options{Volume: docker.Volume(t), S3: s, Env: with(normal, "BACKUPS", "off")}, "REFUSED MP303")
}

// TestForeignBackup shows that two databases never share one place, and that
// they can share one zone.
func TestForeignBackup(t *testing.T) {
	s := S3(t)
	t.Parallel()
	first := Start(t, Options{Volume: docker.Volume(t), S3: s})
	waitFor(t, first, fullDone, 1, time.Minute)
	first.Stop()

	volume := docker.Volume(t)
	Start(t, Options{Volume: volume}).Stop()
	refusedEverywhere(t, Options{Volume: volume, S3: s}, "REFUSED MP306")
	other := Start(t, Options{Volume: volume, S3: s, Env: with(normal, "BACKUP_NAME", "", "BUNNYNET_MC_APPID", "app-2")})
	waitFor(t, other, fullDone, 1, time.Minute)
	contains(t, other.Logs(), "/magic-postgres/app-2/repo")
	if got := fulls(s); len(got) != 1 {
		t.Errorf("full backups of the first database: %v", got)
	}
}

// TestUnclearPlace has files that nobody can explain. The image does not touch
// them, with an empty volume and with a database.
func TestUnclearPlace(t *testing.T) {
	t.Parallel()
	for name, key := range map[string]string{
		"other file":         place + "notes.txt",
		"only one half":      place + "archive/main/archive.info",
		"unknown backup":     place + "backup/main/20261201-000000F/bundle/1",
		"folder without end": place + "archive/main/19-1/",
	} {
		t.Run(name, func(t *testing.T) {
			s := S3(t)
			t.Parallel()
			content := []byte("x")
			if strings.HasSuffix(key, "/") {
				content = nil
			}
			s.Write(key, content)
			refusedEverywhere(t, Options{Volume: docker.Volume(t), S3: s}, "REFUSED MP307")
			volume := docker.Volume(t)
			Start(t, Options{Volume: volume}).Stop()
			refusedEverywhere(t, Options{Volume: volume, S3: s}, "REFUSED MP307")
		})
	}
}

// TestEmptyFolders has only the two folders of the backup tool, without an entry. The
// tool begins there, so the image does it too. With an entry, the tool refuses.
func TestEmptyFolders(t *testing.T) {
	s := S3(t)
	t.Parallel()
	s.Write(place+"archive/main/", nil)
	s.Write(place+"backup/main/", nil)
	d := Start(t, Options{Volume: docker.Volume(t), S3: s})
	waitFor(t, d, fullDone, 1, time.Minute)

	s.Write("other/repo/archive/main/19-1/", nil)
	if o := tool(t, d, "stanza-create", "--no-online", "--repo1-path=/other/repo"); o.Exit == 0 || !strings.Contains(string(o.Stderr), "not empty") {
		t.Errorf("the tool begins in a folder with an entry: exit %d, %s", o.Exit, o.Stderr)
	}
}

// TestUnreadableS3 shows the reason, and changes nothing.
func TestUnreadableS3(t *testing.T) {
	s := S3(t)
	t.Parallel()
	used := docker.Volume(t)
	Start(t, Options{Volume: used}).Stop()
	for name, c := range map[string]struct{ setting, value, reason string }{
		"key":         {"S3_SECRET_KEY", "wrong-secret-key", "S3 refuses the key"},
		"zone":        {"S3_BUCKET", "other-zone", "S3 refuses the key"},
		"certificate": {"SSL_CERT_FILE", "/dev/null", "the certificate of S3 is not valid"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, volume := range []string{docker.Volume(t), used} {
				refusedEverywhere(t, Options{Volume: volume, S3: s, Env: with(normal, c.setting, c.value,
					// A variable of the tool must not turn a check off.
					"PGBACKREST_REPO1_STORAGE_VERIFY_TLS", "n", "PGBACKREST_REPO1_PATH", "/other")}, "REFUSED MP304", c.reason)
			}
		})
	}
	log := Refused(t, Options{S3: s, Env: with(normal, "S3_ENDPOINT", "s3.example.com", "BACKUP_NAME", "")})
	contains(t, log, "REFUSED MP101", "S3_ENDPOINT must be an address of Bunny S3", "BACKUP_NAME must have a value")
}

// TestLostBackupData deletes the data of the only full backup, and keeps its
// list of files. The tool says that this backup is good.
func TestLostBackupData(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), S3: s, Env: with(normal, "BACKUP_INTERVAL", "5s")})
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Stop()
	for key := range s.Objects() {
		if strings.Contains(key, "/bundle/") {
			s.Delete(key)
		}
	}
	refusedEverywhere(t, Options{Volume: docker.Volume(t), S3: s}, "REFUSED MP307")
	d.Restart()
	waitFor(t, d, fullDone, 2, time.Minute)
	StandardCheck(t, d, nil)
}

// TestCustomerCannotStopTheArchive has a configuration that would lose changes.
func TestCustomerCannotStopTheArchive(t *testing.T) {
	s := S3(t)
	t.Parallel()
	volume := docker.Volume(t)
	refusedEverywhere(t, Options{Volume: volume, S3: s, Env: with(normal, "POSTGRES_CONFIG", "wal_level = minimal\nmax_wal_senders = 0")},
		"REFUSED MP213", "wal_level is minimal")
	d := Start(t, Options{Volume: volume, S3: s, Args: []string{"postgres", "-c", "archive_mode=off"},
		Env: with(normal, "BACKUP_INTERVAL", "5s", "POSTGRES_CONFIG", "archive_command = 'true'\narchive_timeout = 0")})
	d.Query("alter system set archive_command = '/bin/true'")
	d.Query("select pg_reload_conf()")
	waitFor(t, d, fullDone, 1, time.Minute)
	if got := d.Query("select current_setting('archive_mode') || current_setting('archive_timeout')"); got != "on5s" {
		t.Errorf("archive: %s", got)
	}
	StandardCheck(t, d, nil)
}

// TestPassphrase encrypts the backups. A wrong passphrase, none, or only the name of
// a secret refuses. A passphrase for a place without encryption refuses too.
func TestPassphrase(t *testing.T) {
	s := S3(t)
	t.Parallel()
	volume := docker.Volume(t)
	const passphrase = "correct = horse #7"
	d := Start(t, Options{Volume: volume, S3: s, Env: with(normal, "BACKUP_PASSPHRASE", passphrase)})
	waitFor(t, d, fullDone, 1, time.Minute)
	StandardCheck(t, d, nil)
	for key := range s.Objects() {
		if content, _ := s.Read(key); len(content) > 0 && !strings.HasPrefix(string(content), "Salted__") && !strings.Contains(key, "/bundle/") {
			t.Errorf("%s is not encrypted", key)
		}
	}
	d.Stop()
	if strings.Contains(d.Logs(), passphrase) {
		t.Error("the passphrase is in the log")
	}
	if strings.Contains(d.Logs(), "[magic] WARNING") {
		t.Error("the log has a warning")
	}
	for _, other := range []string{"", "wrong", secretName} {
		for _, v := range []string{volume, docker.Volume(t)} {
			refusedEverywhere(t, Options{Volume: v, S3: s, Env: with(normal, "BACKUP_PASSPHRASE", other)},
				"REFUSED MP304", "the passphrase does not match the backup")
		}
	}

	plain, open := S3(t), docker.Volume(t)
	d = Start(t, Options{Volume: open, S3: plain})
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Stop()
	for _, v := range []string{open, docker.Volume(t)} {
		refusedEverywhere(t, Options{Volume: v, S3: plain, Env: with(normal, "BACKUP_PASSPHRASE", passphrase)},
			"REFUSED MP304", "the passphrase does not match the backup")
	}
}

// TestOutageAtStart waits for S3, for an empty volume and for a database.
func TestOutageAtStart(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"empty volume", "database"} {
		t.Run(name, func(t *testing.T) {
			s := S3(t)
			t.Parallel()
			volume := docker.Volume(t)
			if name == "database" {
				Start(t, Options{Volume: volume}).Stop()
			}
			s.SetFaults(s3.Failing(1, http.StatusServiceUnavailable))
			d := Run(t, Options{Volume: volume, S3: s, Env: with(normal, "BACKUP_INTERVAL", "5s")})
			waitFor(t, d, "WARNING MP305", 1, time.Minute)
			if strings.Contains(d.Logs(), "MP201") || strings.Contains(d.Logs(), "MP202") {
				t.Fatal("the image did not wait for S3")
			}
			s.SetFaults()
			waitFor(t, d, fullDone, 1, 2*time.Minute)
			StandardCheck(t, d, nil)
		})
	}
	t.Run("stop", func(t *testing.T) {
		s := S3(t)
		t.Parallel()
		s.SetFaults(s3.Outage())
		d := Run(t, Options{Volume: docker.Volume(t), S3: s})
		time.Sleep(3 * time.Second)
		begin := time.Now()
		d.Stop()
		if code := d.Container.Wait(time.Second); code != 0 || time.Since(begin) > 10*time.Second {
			t.Errorf("exit code %d after %v", code, time.Since(begin))
		}
	})
}

// TestOutage loses S3 under load. The database continues, stops cleanly, and
// loses no change file.
func TestOutage(t *testing.T) {
	t.Parallel()
	for name, fault := range map[string]s3.Fault{"no connection": s3.Outage(), "no answer": s3.Slow(1, time.Hour)} {
		t.Run(name, func(t *testing.T) {
			s := S3(t)
			t.Parallel()
			d := Start(t, Options{Volume: docker.Volume(t), S3: s, Env: with(normal, "BACKUP_INTERVAL", "5s")})
			waitFor(t, d, fullDone, 1, time.Minute)
			w := write(t, d)
			waitForRows(t, w, 50)
			s.SetFaults(fault)
			d.Query("create table a as select n, md5(n::text) from generate_series(1, 200000) n")
			waitFor(t, d, "WARNING MP311", 1, 3*time.Minute)
			waitForRows(t, w, 50)

			begin := time.Now()
			d.Stop()
			took := time.Since(begin)
			if code := d.Container.Wait(time.Second); code != 0 || took > 25*time.Second {
				t.Errorf("exit code %d after %v", code, took)
			}
			t.Logf("the stop took %v", took)

			s.SetFaults()
			before := len(d.Logs())
			d.Restart()
			w.MoveTo(d.Inside())
			waitForRows(t, w, 50)
			StandardCheck(t, d, w)
			if log := d.Logs()[before:]; strings.Contains(log, repaired) || strings.Contains(log, "MP313") {
				t.Error("the stop was not clean, or a change file is missing")
			}
			if got := fulls(s); len(got) != 1 {
				t.Errorf("full backups: %v", got)
			}
		})
	}
}

// TestLostChangeFile deletes a change file in S3 that Postgres already
// forgot. The image finds it at the next look, and makes a new full backup.
func TestLostChangeFile(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), S3: s, Env: with(normal, "BACKUP_INTERVAL", "5s")})
	waitFor(t, d, fullDone, 1, time.Minute)
	file := d.Query("insert into pg_catalog.pg_description values (1, 1, 1, 'x') returning pg_walfile_name(pg_current_wal_insert_lsn())")
	d.Query("select pg_switch_wal()")
	for deadline := time.Now().Add(time.Minute); !uploaded(s, file); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s is not in S3", file)
		}
	}
	time.Sleep(time.Second)
	d.Stop()
	for key := range s.Objects() {
		if strings.Contains(key, "/"+file+"-") {
			s.Delete(key)
		}
	}
	d.Restart()
	waitFor(t, d, "WARNING MP313", 1, time.Minute)
	waitFor(t, d, fullDone, 2, time.Minute)
	if got := fulls(s); len(got) != 2 {
		t.Errorf("full backups: %v", got)
	}
	StandardCheck(t, d, nil)
}
