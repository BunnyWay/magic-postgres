package image

import (
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// TestOtherBackups replaces an app without a backup name. The new app creates a
// database, but it names the old backups one time.
func TestOtherBackups(t *testing.T) {
	const found, unknown = "WARNING MP321", "WARNING MP322"
	s := S3(t)
	t.Parallel()
	app := func(id string) Options {
		return Options{Volume: docker.Volume(t), S3: s, Env: with(normal, "BACKUP_NAME", "", "BUNNYNET_MC_APPID", id)}
	}
	restart := func(d *Database) {
		t.Helper()
		d.Stop()
		d.Restart()
	}
	check := func(d *Database, id string, times int) {
		t.Helper()
		status := expect(t, d, "status", 10*time.Second, "running")
		for name, want := range map[string]string{"Storage zone": s3Zone, "Backup ID": id} {
			_, rest, _ := strings.Cut(status, "\n"+name+" ")
			if line, _, _ := strings.Cut(rest, "\n"); strings.TrimSpace(line) != want {
				t.Errorf("%s is %q, want %q", name, line, want)
			}
		}
		log := d.Logs()
		if n := strings.Count(log, found); n != times {
			t.Errorf("%s: %d warnings, want %d", id, n, times)
		}
		// The webhook gets only the events in the log.
		if strings.Contains(log, `"code":"MP32`) {
			t.Error("the warning is an event")
		}
		for _, secret := range []string{s3Key, Password} {
			if strings.Contains(status+log, secret) {
				t.Error("a secret is in the status or in the log")
			}
		}
	}

	first := Start(t, app("app-1"))
	restart(first)
	check(first, "app-1", 0)
	first.Stop()
	old := part(s, "app-1")
	if len(old) == 0 {
		t.Fatal("the first app has no place, so this test proves nothing")
	}

	second := Start(t, app("app-2"))
	contains(t, second.Logs(), "The backup ID of the new database is app-2.", "The other backup IDs are app-1.")
	restart(second)
	check(second, "app-2", 1)

	// A failed look stops nothing.
	s.SetFaults(s3.Fault{Status: http.StatusForbidden, Match: func(r *http.Request) bool {
		return r.URL.Query().Get("prefix") == "magic-postgres/"
	}})
	third := Start(t, app("app-3"))
	contains(t, third.Logs(), unknown, "INFO MP201")
	check(third, "app-3", 0)
	if !maps.Equal(old, part(s, "app-1")) {
		t.Error("the place of the first app changed")
	}
}
