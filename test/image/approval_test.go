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

// TestApprovalWithoutOwner has the program of the image. It offers and checks
// an approval, but never restores with it.
func TestApprovalWithoutOwner(t *testing.T) {
	s := S3(t)
	t.Parallel()
	app := with(normal, "BUNNYNET_MC_APPID", "app-1")
	old := docker.Volume(t)
	d := Start(t, Options{Volume: old, S3: s, Env: maps.Clone(app)})
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Query("create table a as select 7 as n")
	lose(t, d)

	// Only the ID goes to the empty volume, and nothing to S3.
	volume, stored := docker.Volume(t), s.Objects()
	log := Refused(t, Options{Volume: volume, S3: s, Env: maps.Clone(app)})
	contains(t, log, "WARNING MP416", "REFUSED MP401", "This version only checks the approval")
	files := Snapshot(t, volume)
	if !strings.Contains(files, "docker.recovery.json") || strings.Contains(files, "PG_VERSION") {
		t.Errorf("the volume has:\n%s", files)
	}
	if !maps.Equal(stored, s.Objects()) {
		t.Error("the storage zone changed")
	}
	// The next start offers the same one, and changes nothing.
	a := approvalIn(t, log)
	refusedEverywhere(t, Options{Volume: volume, S3: s, Env: maps.Clone(app)}, "RESTORE_APPROVAL="+a, "REFUSED MP401")
	refusedEverywhere(t, Options{Volume: volume, S3: s, Env: with(app, "AUTO_RESTORE", "off")}, "RESTORE_APPROVAL="+a, "REFUSED MP402")

	approved := with(app, "RESTORE_APPROVAL", a)
	refusedEverywhere(t, Options{Volume: volume, S3: s, Env: maps.Clone(approved)}, "REFUSED MP418", "no proof that the old instance stopped")
	refusedEverywhere(t, Options{Volume: docker.Volume(t), S3: s, Env: maps.Clone(approved)}, "REFUSED MP417")
	refusedEverywhere(t, Options{Volume: volume, S3: s, Env: with(approved, "BUNNYNET_MC_APPID", "app-2")}, "REFUSED MP417")
	refusedEverywhere(t, Options{Volume: volume, S3: s, Env: with(approved, "BACKUP_NAME", "new")}, "REFUSED MP419")
	refusedEverywhere(t, Options{Volume: volume, S3: s, Env: with(app, "RESTORE_APPROVAL", "true")}, "REFUSED MP101")
	refusedEverywhere(t, Options{Volume: volume, S3: s, Env: with(approved, "RESTORE_TO", "2026-01-01T10:00:00Z")}, "REFUSED MP403")

	// The old volume needs no approval, and the setting has no effect there.
	d = Start(t, Options{Volume: old, S3: s, Env: maps.Clone(approved)})
	if got := d.Query("select n::text from a"); got != "7" {
		t.Errorf("got %q", got)
	}
	if out, err := d.ExecRoot("magic-postgres", "status"); err != nil || !strings.Contains(out, "Remove RESTORE_APPROVAL") || !strings.Contains(out, "This version cannot restore") {
		t.Errorf("%v:\n%s", err, out)
	}
}

// TestApprovalWithOwner has the program for tests, whose owner is a local file.
// It is not proof for the platform.
func TestApprovalWithOwner(t *testing.T) {
	s := S3(t)
	t.Parallel()
	env := []string{"AUTO_RESTORE", "off", "BACKUP_INTERVAL", "5s"}
	d := Start(t, restorer(t, s, docker.Volume(t), env...))
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Query("create table a as select 7 as n")
	lose(t, d)

	volume := docker.Volume(t)
	log := Refused(t, restorer(t, s, volume, env...))
	contains(t, log, "WARNING MP416", "REFUSED MP402")
	env = append(env, "RESTORE_APPROVAL", approvalIn(t, log))
	d = Start(t, restorer(t, s, volume, env...))
	contains(t, d.Logs(), restoring, restored, "the approval of an operator")
	if got := d.Query("select n::text from a"); got != "7" {
		t.Errorf("got %q", got)
	}
	if out, err := d.ExecRoot("magic-postgres", "status"); err != nil || !strings.Contains(out, `"approval":"used"`) {
		t.Errorf("%v:\n%s", err, out)
	}
	// A restart with the same setting is a normal start.
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Stop()
	d.Restart()
	if n := strings.Count(d.Logs(), restoring); n != 1 {
		t.Errorf("%d restores", n)
	}
	// After the next loss, the setting is still there, but does not work again.
	lose(t, d)
	refusedEverywhere(t, restorer(t, s, docker.Volume(t), env...), "REFUSED MP417", "already had a result")
}

// TestOwnerNeedsApproval has a good owner, and AUTO_RESTORE with its default.
// They restore nothing without the decision of an operator. An interrupted
// restore continues only with the same approval on the same volume.
func TestOwnerNeedsApproval(t *testing.T) {
	s := S3(t)
	t.Parallel()
	// A place without a backup needs no approval for its first database.
	d := Start(t, restorer(t, s, docker.Volume(t), "BACKUP_INTERVAL", "5s"))
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Query("create table a as select 7 as n")
	lose(t, d)

	volume, stored := docker.Volume(t), s.Objects()
	plain := restorer(t, s, volume, "BACKUP_INTERVAL", "5s")
	if _, ok := plain.Env["AUTO_RESTORE"]; ok {
		t.Fatal("AUTO_RESTORE does not have its default")
	}
	granted := approved(t, plain)
	a := "RESTORE_APPROVAL=" + granted.Env["RESTORE_APPROVAL"]
	explicit := plain
	explicit.Env = with(plain.Env, "AUTO_RESTORE", "on")
	for _, o := range []Options{plain, explicit} {
		refusedEverywhere(t, o, a, "REFUSED MP420")
	}
	if !maps.Equal(stored, s.Objects()) {
		t.Error("the storage zone changed")
	}

	s.SetFaults(s3.Fault{Delay: time.Second, Match: changesAfter(0)})
	d = Run(t, granted)
	waitForFault(t, s)
	d.Kill()
	s.SetFaults()
	contains(t, d.Logs(), restoring)
	noDatabase(t, volume)
	// The rest of the restore is no approval, and other volumes have none.
	refusedEverywhere(t, plain, a, "REFUSED MP420")
	other := granted
	other.Volume = docker.Volume(t)
	refusedEverywhere(t, other, "REFUSED MP417")
	other.Env = plain.Env
	refusedEverywhere(t, other, "REFUSED MP420", "an earlier restore did not end")
	d = Start(t, granted)
	if got := d.Query("select n::text from a"); got != "7" {
		t.Errorf("got %q", got)
	}
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Stop()

	// The volume has the database now, so a start needs no approval.
	d = Start(t, plain)
	if log := d.Logs(); strings.Contains(log, restoring) || strings.Contains(log, "MP416") {
		t.Errorf("a normal start:\n%s", log)
	}
	// The next loss needs a new decision.
	lose(t, d)
	other.Env = granted.Env
	refusedEverywhere(t, other, "REFUSED MP417", "already had a result")
	other.Env = plain.Env
	if again := approved(t, other); again.Env["RESTORE_APPROVAL"] == granted.Env["RESTORE_APPROVAL"] {
		t.Error("a new loss has the old approval")
	}
}
