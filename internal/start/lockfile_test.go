package start

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// TestEmptyLock has the rest of a start that was killed between the creation
// of the lock file and its first byte. Inspect must report it, and keep it.
func TestEmptyLock(t *testing.T) {
	const lock = "19/docker/postmaster.pid"
	database := func(more map[string]string) map[string]string {
		all := map[string]string{"19/docker/PG_VERSION": "19\n", "19/docker/global/pg_control": "x"}
		for name, content := range more {
			all[name] = content
		}
		return all
	}
	for name, c := range map[string]struct {
		files map[string]string
		state Volume
	}{
		"empty":                       {database(map[string]string{lock: ""}), LockEmpty},
		"after a crash":               {database(map[string]string{lock: "21\n/var/lib/postgresql/19/docker\n"}), HasData},
		"after a clean stop":          {database(nil), HasData},
		"a restore stopped too":       {database(map[string]string{lock: "", "19/docker.restoring/": ""}), LockEmpty},
		"different version":           {map[string]string{"19/docker/PG_VERSION": "20\n", "19/docker/global/pg_control": "x", lock: ""}, OtherVersion},
		"not complete":                {map[string]string{"19/docker/PG_VERSION": "19\n", lock: ""}, Damaged},
		"in a creation that stopped":  {map[string]string{"19/docker.creating/PG_VERSION": "19\n", "19/docker.creating/postmaster.pid": ""}, Empty},
		"in a different, old version": {database(map[string]string{"18/docker/PG_VERSION": "18\n", "18/docker/postmaster.pid": ""}), HasData},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			files(t, root, c.files)
			state, detail, err := Inspect(root, filepath.Join(root, "19/docker"), "19")
			if err != nil || state != c.state {
				t.Errorf("%v %q %v, want %v", state, detail, err, c.state)
			}
			if state == LockEmpty && detail != filepath.Join(root, lock) {
				t.Errorf("the detail is %q, so the customer does not know the file", detail)
			}
			if _, had := c.files[lock]; had {
				if _, err := os.Stat(filepath.Join(root, lock)); err != nil {
					t.Errorf("the lock file is gone: %v", err)
				}
			}
		})
	}
}

// TestEmptyLockRefuses goes through all other facts. None of them permits a
// start, a creation, or a restore.
func TestEmptyLockRefuses(t *testing.T) {
	for backup := BackupNotKnown; backup <= BackupUnclear+1; backup++ {
		for bits := range 16 {
			f := Facts{Volume: LockEmpty, Backup: backup, BackupsOn: bits&1 != 0, AutoRestore: bits&2 != 0, RestoreAsked: bits&4 != 0, CanRestore: bits&8 != 0}
			if action, reason := Decide(f); action != Refuse || reason != message.LockEmpty {
				t.Errorf("%+v: %v %s", f, action, reason.Code)
			}
		}
	}
}
