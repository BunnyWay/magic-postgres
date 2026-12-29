package image

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
)

// contains fails the test for each missing text.
func contains(t *testing.T, log string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(log, text) {
			t.Errorf("no %q in the log:\n%s", text, log)
		}
	}
}

// refusedUnchanged expects a refusal that does not touch the volume.
func refusedUnchanged(t *testing.T, o Options, texts ...string) {
	t.Helper()
	before := Snapshot(t, o.Volume)
	contains(t, Refused(t, o), append(texts, "The existing data did not change.")...)
	if after := Snapshot(t, o.Volume); after != before {
		t.Errorf("the volume changed.\nbefore:\n%.2000s\nafter:\n%.2000s", before, after)
	}
}

func with(env map[string]string, more ...string) map[string]string {
	all := maps.Clone(env)
	for i := 0; i < len(more); i += 2 {
		all[more[i]] = more[i+1]
	}
	return all
}

var (
	normal = map[string]string{"POSTGRES_PASSWORD": Password}
	s3Env  = with(normal, "S3_ENDPOINT", "de-s3.storage.bunnycdn.com", "S3_BUCKET", "test-zone", "S3_SECRET_KEY", "test-secret-key")
)

// TestOlderVersion shows that a wrong major version changes nothing, and that
// the correct image then continues.
func TestOlderVersion(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	old := Official(t, "18.7-trixie", volume, nil)
	if _, err := old.Exec("psql", "-c", "create table a as select 7 as n"); err != nil {
		t.Fatal(err)
	}
	old.Stop()
	refusedUnchanged(t, Options{Volume: volume}, "REFUSED MP203", "Postgres 18", "Postgres 19")
	again := Official(t, "18.7-trixie", volume, nil)
	if out, err := again.Exec("psql", "-Atc", "select n from a"); err != nil || out != "7" {
		t.Errorf("Postgres 18 does not continue: %q %v", out, err)
	}
}

// TestUnusableVolumes has the other volumes that the image must not touch.
func TestUnusableVolumes(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	for name, c := range map[string]struct {
		script string
		o      Options
		want   []string
	}{
		"newer version": {`mkdir -p 20/docker; echo 20 > 20/docker/PG_VERSION`, Options{}, []string{"MP203", "Postgres 20"}},
		"other folder":  {`mkdir -p data; echo 19 > data/PG_VERSION`, Options{}, []string{"MP204", "/var/lib/postgresql/data"}},
		"half created":  {`mkdir -p 19/docker/base; echo 19 > 19/docker/PG_VERSION`, Options{}, []string{"MP205"}},
		"wrong place":   {`true`, Options{Folder: Root + "/data"}, []string{"MP207", "/var/lib/postgresql/data"}},
		"PGDATA is the volume": {`true`, Options{Folder: Root + "/data",
			Env: with(normal, "PGDATA", Root+"/data")}, []string{"MP207", "/var/lib/postgresql/data"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.o.Volume = docker.Volume(t)
			docker.Shell(t, image, c.o.Volume, Root, c.script)
			refusedUnchanged(t, c.o, c.want...)
		})
	}
}

// TestRootFolder follows the advice for a database in the top folder of the
// volume. The old place of a volume for the official image gives this.
func TestRootFolder(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	volume := docker.Volume(t)
	first := Start(t, Options{Volume: volume})
	first.Query("create table a as select 7 as n")
	first.Stop()
	docker.Shell(t, image, volume, Root, "mv 19/docker/* .; rmdir 19/docker 19")

	const folder = Root + "/data"
	refusedUnchanged(t, Options{Volume: volume}, "REFUSED MP218", folder)
	d := Start(t, Options{Volume: volume, Folder: folder, Env: with(normal, "PGDATA", folder)})
	if got := d.Query("select n::text from a"); got != "7" {
		t.Errorf("got %q", got)
	}
	StandardCheck(t, d, nil)
}

// TestCreationElsewhere shows that a creation that stopped does not look like a
// database, also after a change of PGDATA.
func TestCreationElsewhere(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	volume := docker.Volume(t)
	docker.Shell(t, image, volume, Root, "mkdir -p shop.creating/global; echo 19 > shop.creating/PG_VERSION; touch shop.creating/global/pg_control")
	refusedUnchanged(t, Options{Volume: volume, Env: with(normal, "PGDATA", Root+"/shop.creating")}, "REFUSED MP101", "PGDATA must")
	d := Start(t, Options{Volume: volume})
	contains(t, waitForLog(t, d, "INFO MP201"), "INFO MP202")
	StandardCheck(t, d, nil)
}

// TestWrongSettings shows that all errors appear at one time, before anything
// touches the volume.
func TestWrongSettings(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	refusedUnchanged(t, Options{Volume: docker.Volume(t), Env: with(normal,
		"BACKUP_DAYS", "zero", "SORT_ORDER", "Swedish", "TLS_KEY", "hunter2", "PGDATA", "/tmp/data")},
		"REFUSED MP101", "BACKUP_DAYS must", "SORT_ORDER must", "TLS_KEY must", "PGDATA must")
}

// TestLanguageOrder shows that no database gets a sort order that nobody can
// repair later.
func TestLanguageOrder(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	refusedUnchanged(t, Options{Volume: docker.Volume(t), Env: with(normal, "SORT_ORDER", "sv")}, "REFUSED MP209")
}

// TestWrongConfiguration shows that a wrong Postgres configuration stops the
// start before the volume changes, for a new and for an old database.
func TestWrongConfiguration(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	wrong := with(normal, "POSTGRES_CONFIG", "work_mem = lots")
	refusedUnchanged(t, Options{Volume: volume, Env: wrong}, "REFUSED MP213", "work_mem")
	d := Start(t, Options{Volume: volume, Env: with(normal, "POSTGRES_CONFIG", "work_mem = 9MB\nport = 5432")})
	if got := d.Query("show work_mem"); got != "9MB" {
		t.Errorf("work_mem is %s", got)
	}
	d.Stop()
	refusedUnchanged(t, Options{Volume: volume, Env: wrong}, "REFUSED MP213", "work_mem")
}

// TestImpossibleConfiguration uses a value that Postgres accepts, but that
// fails at the start. The database continues with a correct value.
func TestImpossibleConfiguration(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	impossible := with(normal, "POSTGRES_CONFIG", "shared_buffers = '8000GB'")
	contains(t, Refused(t, Options{Volume: volume, Env: impossible}), "ERROR MP211", "shared memory")
	d := Start(t, Options{Volume: volume})
	d.Query("create table a as select 7 as n")
	d.Stop()
	contains(t, Refused(t, Options{Volume: volume, Env: impossible}), "ERROR MP212", "shared memory")
	if got := Start(t, Options{Volume: volume}).Query("select n::text from a"); got != "7" {
		t.Errorf("got %q", got)
	}
}

// TestNotRoot explains why a different Linux user does not work.
func TestNotRoot(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	refusedUnchanged(t, Options{Volume: docker.Volume(t), User: "postgres"}, "REFUSED MP210")
}

// TestBackupsOff has S3 settings, but no backups. The image does not look in S3.
func TestBackupsOff(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	off := with(s3Env, "BACKUPS", "off")
	// The volume is empty, so a backup in S3 can be the only copy.
	refusedUnchanged(t, Options{Volume: volume, Env: off}, "REFUSED MP303")
	refusedUnchanged(t, Options{Volume: volume, Env: with(off, "RESTORE_FROM", "other")}, "REFUSED MP404")

	Start(t, Options{Volume: volume}).Stop()
	refusedUnchanged(t, Options{Volume: volume, Env: with(normal, "BACKUPS", "on")}, "REFUSED MP101", "S3 settings are necessary")
	d := Start(t, Options{Volume: volume, Env: off})
	contains(t, d.Logs(), "WARNING MP302")
	if strings.Contains(d.Logs(), s3Env["S3_SECRET_KEY"]) {
		t.Error("the S3 key is in the log")
	}
}

// TestVolumeInUse shows that two containers never use one volume.
func TestVolumeInUse(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	first := Start(t, Options{Volume: volume})
	contains(t, Refused(t, Options{Volume: volume}), "REFUSED MP208")
	first.Query("select 1")
	first.Kill()
	Start(t, Options{Volume: volume})
}

// TestWarnings shows each warning, and that a good setup has only the warning
// about backups.
func TestWarnings(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	t.Run("none", func(t *testing.T) {
		t.Parallel()
		image, _ := build(t)
		d := Start(t, Options{Volume: docker.SmallVolume(t, image, largeVolume)})
		log := waitForLog(t, d, "INFO MP201")
		if n := strings.Count(log, "[magic] WARNING"); n != 1 || !strings.Contains(log, "WARNING MP302") {
			t.Errorf("%d warnings:\n%s", n, log)
		}
	})
	t.Run("all", func(t *testing.T) {
		t.Parallel()
		d := Start(t, Options{
			Env: with(normal, "BACKUP_DAY", "3", "TLS_DOMAIN", "db.example.com",
				"POSTGRES_HOST_AUTH_METHOD", "trust"),
			Files: map[string][]byte{"/docker-entrypoint-initdb.d/a.sql": []byte("create table a ()")},
			Args:  []string{"postgres", "-c", "config_file=/etc/postgresql/postgresql.conf"},
		})
		log := waitForLog(t, d, "INFO MP201")
		contains(t, log, "WARNING MP102", "BACKUP_DAY ", "WARNING MP103", "TLS_DOMAIN",
			"WARNING MP104", "POSTGRES_HOST_AUTH_METHOD", "/docker-entrypoint-initdb.d", "- config_file", "WARNING MP206")
	})
}

// TestVolumeElsewhere has a volume at /data. Docker cannot tell if it is for the
// database, so the image starts, and the warning has the folder.
func TestVolumeElsewhere(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	const (
		what  = "[magic] WARNING MP206: No volume is attached.\n"
		next  = "[magic] Data: You lose all data when the container goes away.\n[magic] Next: Attach a volume at /var/lib/postgresql before you store important data.\n"
		named = what + "[magic] - The folder /data can be a volume. The database does not use it.\n" + next
	)
	for name, c := range map[string]struct {
		o       Options
		warning string
	}{
		"no volume":   {Options{}, what + next},
		"only /data":  {Options{Second: docker.Volume(t)}, named},
		"two volumes": {Options{Volume: docker.Volume(t), Second: docker.Volume(t)}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := Start(t, c.o)
			log := waitForLog(t, d, "INFO MP201")
			if !strings.Contains(log, c.warning) || (c.warning == "") == strings.Contains(log, "MP206") || strings.Contains(log, "MP223") {
				t.Errorf("log:\n%s", log)
			}
			if c.warning != named {
				return
			}
			// The database exists now, and starts again.
			d.Query("create table a as select 7 as n")
			d.Stop()
			d.Restart()
			if got := d.Query("select n::text from a"); got != "7" {
				t.Errorf("got %q", got)
			}
			if n := strings.Count(d.Logs(), named); n != 2 {
				t.Errorf("%d warnings:\n%s", n, d.Logs())
			}
		})
	}
}

func waitForLog(t *testing.T, d *Database, text string) string {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		log := d.Logs()
		if strings.Contains(log, text) || time.Now().After(deadline) || d.Stopped() {
			contains(t, log, text)
			return log
		}
	}
}
