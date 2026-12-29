package image

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/docker"
)

const lockFile = Root + "/19/docker/postmaster.pid"

// unlock follows the guide for MP222 on a volume.
func unlock(t *testing.T, volume string) {
	t.Helper()
	guide, err := os.ReadFile("../../docs/log-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	command := regexp.MustCompile(`--entrypoint find magic-postgres \\\n\s+(.+ -delete)\n`).FindSubmatch(guide)
	if command == nil {
		t.Fatal("the guide has no command for MP222")
	}
	image, _ := build(t)
	docker.Shell(t, image, volume, Root, "find "+string(command[1]))
}

// TestEmptyLock has the volume that a kill leaves, if it comes between the
// creation of the lock file and its first byte.
func TestEmptyLock(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	volume := docker.Volume(t)
	d := Start(t, Options{Volume: volume})
	d.Query("create table a as select 7 as n")

	// The command of the guide keeps the lock file of a server that runs.
	unlock(t, volume)
	if out, err := d.Exec("cat", lockFile); err != nil || out == "" {
		t.Fatalf("the guide deleted a lock file that is in use: %q %v", out, err)
	}
	d.Kill()
	docker.Shell(t, image, volume, Root, ": > "+lockFile)

	// The refusal stays, in the same container and in a new one.
	for range 2 {
		before, volumeBefore := len(d.Logs()), Snapshot(t, volume)
		d.Container.Restart()
		if code := d.Container.Wait(20e9); code != 1 {
			t.Fatalf("exit code %d", code)
		}
		log := d.Logs()[before:]
		contains(t, log, "REFUSED MP222", lockFile, "The existing data did not change.")
		if strings.Contains(log, "FATAL") {
			t.Errorf("Postgres ran:\n%s", log)
		}
		if Snapshot(t, volume) != volumeBefore {
			t.Error("the volume changed")
		}
	}
	refusedUnchanged(t, Options{Volume: volume}, "REFUSED MP222", lockFile)

	unlock(t, volume)
	d.Restart()
	if got := d.Query("select n::text from a"); got != "7" {
		t.Errorf("the table has %q", got)
	}
	StandardCheck(t, d, nil)
}

// TestEmptyLockOfOfficialImage shows that the image never deletes the lock file
// of a database that it did not create.
func TestEmptyLockOfOfficialImage(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	volume := docker.Volume(t)
	old := Official(t, "19-trixie", volume, nil)
	old.Stop()
	docker.Shell(t, image, volume, Root, ": > "+lockFile+"; chown postgres: "+lockFile)
	refusedUnchanged(t, Options{Volume: volume}, "REFUSED MP222", lockFile)
}

// TestInterruptedPrivateStart has the empty lock file of a socket, from a
// container that was killed during the check of the sort order. It is not on
// the volume, but it stays in the container.
func TestInterruptedPrivateStart(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t)})
	if out, err := d.ExecRoot("bash", "-ec", `cd /run/magic-postgres; mkdir -p private
		: > private/.s.PGSQL.5432.lock; chown -R postgres: private; chmod 700 private`); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	d.Kill()
	d.Restart()
	if out, err := d.ExecRoot("bash", "-ec", "ls -d /run/magic-postgres/private*"); err != nil || out != "/run/magic-postgres/private" {
		t.Errorf("the check leaves its folder: %q %v", out, err)
	}
	StandardCheck(t, d, nil)
}
