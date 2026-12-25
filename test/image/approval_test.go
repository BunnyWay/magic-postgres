package image

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// approvalIn returns the approval in the log.
func approvalIn(t *testing.T, log string) string {
	t.Helper()
	_, rest, ok := strings.Cut(log, "RESTORE_APPROVAL=")
	if !ok {
		t.Fatalf("no approval in:\n%s", log)
	}
	return strings.Fields(rest)[0]
}

// TestApproval follows an operator from the loss of a volume to the next one.
func TestApproval(t *testing.T) {
	s := S3(t)
	t.Parallel()
	env := []string{"BACKUP_INTERVAL", "5s"}
	old := docker.Volume(t)
	d := Start(t, restorer(t, s, old, env...))
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Query("create table a as select 7 as n")
	lose(t, d)

	// Only the ID goes to the empty volume, and nothing to S3.
	volume, stored := docker.Volume(t), s.Objects()
	plain := restorer(t, s, volume, env...)
	granted := approved(t, plain)
	files := Snapshot(t, volume)
	if !strings.Contains(files, "docker.recovery.json") || strings.Contains(files, "PG_VERSION") {
		t.Errorf("the volume has:\n%s", files)
	}
	if !maps.Equal(stored, s.Objects()) {
		t.Error("the storage zone changed")
	}
	// The next start offers the same one, and changes nothing. No other setting
	// replaces it.
	a := "RESTORE_APPROVAL=" + granted.Env["RESTORE_APPROVAL"]
	for setting, code := range map[string]string{"": "MP420", "on": "MP420", "off": "MP402"} {
		o := plain
		if setting != "" {
			o.Env = with(plain.Env, "AUTO_RESTORE", setting)
		}
		refusedEverywhere(t, o, a, "REFUSED "+code)
	}
	// A wrong approval changes nothing.
	refusedEverywhere(t, Options{Volume: docker.Volume(t), S3: s, Env: maps.Clone(granted.Env)}, "REFUSED MP417")
	for _, c := range [][3]string{
		{"BUNNYNET_MC_APPID", "app-2", "MP417"}, {"BACKUP_NAME", "new", "MP419"},
		{"RESTORE_APPROVAL", "true", "MP101"}, {"RESTORE_APPROVAL", "app-1/shop/ABCDEFGHIJKLMNOPQRSTUVWXYZ", "MP417"},
	} {
		refusedEverywhere(t, Options{Volume: volume, S3: s, Env: with(granted.Env, c[0], c[1])}, "REFUSED "+c[2])
	}

	// The old volume needs no approval, and the setting has no effect there.
	d = Start(t, Options{Volume: old, S3: s, Env: maps.Clone(granted.Env)})
	if got := d.Query("select n::text from a"); got != "7" {
		t.Errorf("got %q", got)
	}
	expect(t, d, "status", 10*time.Second, "without an effect. Remove RESTORE_APPROVAL")
	lose(t, d)

	granted.Env = with(granted.Env, "AUTO_RESTORE", "off")
	d = Start(t, granted)
	contains(t, d.Logs(), restoring, restored, "the approval of an operator")
	if got := d.Query("select n::text from a"); got != "7" {
		t.Errorf("got %q", got)
	}
	expect(t, d, "status", 10*time.Second, "used at this start")
	// A restart with the same setting is a normal start.
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Stop()
	d.Restart()
	if n := strings.Count(d.Logs(), restoring); n != 1 {
		t.Errorf("%d restores", n)
	}
	lose(t, d)

	// The old volume is too old now. After the next loss, the setting is still
	// there, but does not work again.
	contains(t, Refused(t, restorer(t, s, old, env...)), "ERROR MP409", "this volume is older")
	other := granted
	other.Volume = docker.Volume(t)
	refusedEverywhere(t, other, "REFUSED MP417", "already had a result")
	other.Env = plain.Env
	if again := approved(t, other); again.Env["RESTORE_APPROVAL"] == granted.Env["RESTORE_APPROVAL"] {
		t.Error("a new loss has the old approval")
	}
}

// TestInterruptedRestore kills a restore. The same approval continues on the
// same volume. If this volume is lost too, a new approval gives the restore up.
func TestInterruptedRestore(t *testing.T) {
	good := S3(t)
	t.Parallel()
	old := docker.Volume(t)
	d := Start(t, restorer(t, good, old, "BACKUP_INTERVAL", "5s"))
	waitFor(t, d, fullDone, 1, time.Minute)
	// The tool has the end of a backup only in seconds.
	time.Sleep(time.Second)
	d.Query("create table a as select 7 as n")
	moment := now(d)
	d.Query("create table b as select 8 as n")
	lose(t, d)

	// open runs while the restore waits for S3.
	interrupted := func(t *testing.T, open func(*s3.Server), env ...string) (s *s3.Server, plain, granted Options) {
		s = sameS3(t, good)
		plain = restorer(t, s, docker.Volume(t), env...)
		granted = approved(t, plain)
		s.SetFaults(s3.Fault{Delay: 30 * time.Second, Match: changesAfter(0)})
		d := Run(t, granted)
		waitForFault(t, s)
		if open != nil {
			open(s)
			if d.Stopped() {
				t.Fatal("the restore ended too early, so this test proves nothing")
			}
		}
		d.Kill()
		s.SetFaults()
		contains(t, d.Logs(), restoring)
		noDatabase(t, plain.Volume)
		return s, plain, granted
	}
	complete := func(t *testing.T, o Options) *Database {
		t.Helper()
		d := Start(t, o)
		if got := d.Query("select n::text from a"); got != "7" {
			t.Errorf("got %q", got)
		}
		return d
	}

	t.Run("same volume", func(t *testing.T) {
		t.Parallel()
		_, plain, granted := interrupted(t, nil)
		// The rest of the restore is no approval, and other volumes have none.
		refusedEverywhere(t, plain, "RESTORE_APPROVAL="+granted.Env["RESTORE_APPROVAL"], "REFUSED MP420")
		other := granted
		other.Volume = docker.Volume(t)
		refusedEverywhere(t, other, "REFUSED MP417")
		d := complete(t, granted)
		waitFor(t, d, fullDone, 1, time.Minute)
		d.Stop()
		// The volume has the database now, so a start needs no approval.
		d = Start(t, plain)
		if log := d.Logs(); strings.Contains(log, restoring) || strings.Contains(log, "MP416") {
			t.Errorf("a normal start:\n%s", log)
		}
	})

	t.Run("old volume during a moment", func(t *testing.T) {
		t.Parallel()
		refuses := func(s *s3.Server, reason string) {
			t.Helper()
			stored, files := s.Objects(), Snapshot(t, old)
			contains(t, Refused(t, restorer(t, s, old)), "ERROR MP409", reason)
			if !maps.Equal(stored, s.Objects()) || files != Snapshot(t, old) {
				t.Error("the old volume or the storage zone changed")
			}
		}
		const different = "a restore to a different volume has the ID"
		s, _, granted := interrupted(t, func(s *s3.Server) { refuses(s, different) }, "RESTORE_TO", moment)
		refuses(s, different)
		d := complete(t, granted)
		if got := d.Query("select coalesce(to_regclass('b')::text, 'none')"); got != "none" {
			t.Errorf("the moment has the later table %s", got)
		}
		d.Stop()
		refuses(s, "this volume is older")
		complete(t, granted)
	})

	t.Run("volume lost", func(t *testing.T) {
		t.Parallel()
		s, plain, granted := interrupted(t, nil)
		stored, second := s.Objects(), plain
		second.Volume = docker.Volume(t)
		log := Refused(t, second)
		contains(t, log, "WARNING MP416", "An earlier recovery did not end", "This approval gives it up", "REFUSED MP420")
		if !maps.Equal(stored, s.Objects()) {
			t.Error("the storage zone changed")
		}
		second.Env = with(plain.Env, "RESTORE_APPROVAL", approvalIn(t, log))
		d := complete(t, second)
		contains(t, d.Logs(), "The approval gives up the earlier recovery", restored)
		d.Stop()
		// The first volume returns, but its restore can never continue.
		refusedEverywhere(t, granted, "REFUSED MP417", "a later approval gave this restore up")
	})
}
