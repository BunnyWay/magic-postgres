package image

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// ownerFile makes a container the owner: see the program in the folder "owner".
const ownerFile = "/test/owner"

const (
	restoring = "INFO MP406"
	restored  = "INFO MP407"
)

var program struct {
	sync.Once
	content []byte
	err     error
}

// restorer returns options for the image with the program that has a local
// owner. The owner alone restores nothing: see approved. The image itself cannot
// restore at all: see TestImageWithoutOwner.
func restorer(t *testing.T, s *s3.Server, volume string, env ...string) Options {
	t.Helper()
	image, _ := build(t)
	program.Do(func() {
		_, file, _, _ := runtime.Caller(0)
		path := filepath.Join(t.TempDir(), "program")
		cmd := exec.Command("go", "build", "-ldflags=-s", "-o", path, "./owner")
		cmd.Dir, cmd.Env = filepath.Dir(file), append(os.Environ(), "CGO_ENABLED=0")
		out, err := cmd.CombinedOutput()
		if program.err = err; err != nil {
			t.Logf("%s", out)
			return
		}
		program.content, program.err = os.ReadFile(path)
	})
	if program.err != nil {
		t.Fatal(program.err)
	}
	return Options{Volume: volume, S3: s, Env: with(with(normal, "BUNNYNET_MC_APPID", "app-1"), env...),
		Image: docker.BuildOn(t, image, `ENTRYPOINT ["bash", "-c", "install -m 755 /test/program /usr/local/bin/magic-postgres && exec tini -- magic-postgres \"$@\"", "start"]
CMD ["postgres"]`),
		Files: map[string][]byte{"/test/program": program.content, ownerFile: nil}}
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

// lose stops a database without a warning, after all its changes are in S3. Its
// volume is then gone.
func lose(t *testing.T, d *Database) {
	t.Helper()
	d.Query("select pg_logical_emit_message(false, 'test', 'end')")
	file := d.Query("select pg_walfile_name(pg_switch_wal())")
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
// with an approval brings the database back. The writer proves that no row is missing.
func TestRestoreLostVolume(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := Start(t, restorer(t, s, docker.Volume(t), "BACKUP_INTERVAL", "5s"))
	w := write(t, d)
	waitFor(t, d, fullDone, 1, time.Minute)
	waitForRows(t, w, 200)
	d.Query("create table marks as select 'first' as name")
	id := d.Query("select system_identifier::text from pg_control_system()")
	w.Stop()
	lose(t, d)

	volume := docker.Volume(t)
	d = Start(t, approved(t, restorer(t, s, volume, "BACKUP_INTERVAL", "5s")))
	contains(t, d.Logs(), restoring, restored, "INFO MP201", "restored log file")
	if got := d.Query("select system_identifier::text from pg_control_system()"); got != id {
		t.Errorf("the database is %s, want %s", got, id)
	}
	if got := d.Query("select name from marks"); got != "first" {
		t.Errorf("got %q", got)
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

// TestImageWithoutOwner shows that the program of the image never restores.
func TestImageWithoutOwner(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), S3: s})
	waitFor(t, d, fullDone, 1, time.Minute)
	lose(t, d)
	for want, env := range map[string]map[string]string{
		"REFUSED MP401": normal,
		"REFUSED MP403": with(normal, "RESTORE_TO", time.Now().UTC().Format(time.RFC3339)),
	} {
		refusedEverywhere(t, Options{Volume: docker.Volume(t), S3: s, Env: maps.Clone(env)}, want)
	}
}
