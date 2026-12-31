package image

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
	"github.com/BunnyWay/magic-postgres/test/writer"
)

// patience is for each step. It only ends a test that hangs.
const patience = 3 * time.Minute

// updateImages returns the image of the project, and the same one with a changed
// program. UPDATE_FIRST_IMAGE is a real older image. It then comes first, and the
// image of the project is the second one. UPDATE_SECOND_IMAGE replaces that one,
// for example with a candidate. Both must be on this computer:
//
//	UPDATE_FIRST_IMAGE=REPOSITORY@sha256:OLD UPDATE_SECOND_IMAGE=REPOSITORY@sha256:NEW \
//		go test -count=1 -v -run '^TestUpdate' ./test/image
//
// An image that knows only an older form of magic-restore.json passes each change of the
// image, but not the last step: after a restore with an approval, it refuses with MP409.
func updateImages(t *testing.T) (first, second string) {
	t.Helper()
	image, _ := build(t)
	if old := os.Getenv("UPDATE_FIRST_IMAGE"); old != "" {
		if candidate := os.Getenv("UPDATE_SECOND_IMAGE"); candidate != "" {
			image = candidate
		}
		return old, image
	}
	// Bytes after the end of a Linux program change nothing but its sum.
	return image, docker.BuildOn(t, image, "RUN echo second >>/usr/local/bin/magic-postgres")
}

// update is one volume with backups, and the image that uses it now.
type update struct {
	*Database
	t *testing.T
	o Options
	w *writer.Writer
	// marks is the number of rows in the table marks.
	marks int
}

// newUpdate has rows from before and after the first full backup. Without S3, it
// has no backups.
func newUpdate(t *testing.T, s *s3.Server, image string, env ...string) *update {
	t.Helper()
	u := &update{t: t, o: restorer(t, s, docker.Volume(t), append([]string{"BACKUP_INTERVAL", "5s"}, env...)...)}
	u.o.Image = image
	u.Database = Start(t, u.o)
	u.Query("create table marks (n int primary key)")
	u.mark()
	u.w = write(t, u.Database)
	if s != nil {
		waitFor(t, u.Database, fullDone, 1, patience)
	}
	u.mark()
	return u
}

// mark adds confirmed rows, and returns the change file that has the last one.
func (u *update) mark() string {
	u.t.Helper()
	u.Query("insert into marks select generate_series(" + strconv.Itoa(u.marks+1) + ", " + strconv.Itoa(u.marks+1000) + ")")
	u.marks += 1000
	return u.Query("select pg_walfile_name(pg_switch_wal())")
}

// run starts an image on the volume, and does not wait for the database.
func (u *update) run(image string) {
	u.t.Helper()
	u.o.Image = image
	u.Database = Run(u.t, u.o)
}

// rows expects each row of marks. The writer has its own check at the end.
func (u *update) rows() {
	u.t.Helper()
	all := strconv.Itoa(u.marks)
	if got := u.Query("select concat_ws(' ', count(*), min(n), max(n)) from marks"); got != all+" 1 "+all {
		u.t.Errorf("marks has %s, want %s rows", got, all)
	}
}

// arrives waits until a change file is in S3.
func (u *update) arrives(file string) {
	u.t.Helper()
	for deadline := time.Now().Add(patience); !uploaded(u.s3, file); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			u.t.Fatalf("%s is not in S3", file)
		}
	}
}

// continues expects all rows, and that the backups go on after a change of the
// image. The image answers a lost change file with a new full backup, so there
// must be no second one.
func (u *update) continues() {
	u.t.Helper()
	u.moreRows()
	u.nextBackup()
}

func (u *update) moreRows() {
	u.t.Helper()
	waitFor(u.t, u.Database, "INFO MP201", 1, patience)
	u.Wait()
	u.rows()
	u.w.MoveTo(u.Inside())
	waitForRows(u.t, u.w, 50)
	if file := u.mark(); u.s3 != nil {
		u.arrives(file)
	}
}

func (u *update) nextBackup() {
	u.t.Helper()
	before := len(labels(u.s3))
	expect(u.t, u.Database, "backup now", patience, "INFO MP706")
	expect(u.t, u.Database, "status", patience, "done at ", "Protected.")
	if got := len(labels(u.s3)); got != before+1 {
		u.t.Errorf("%d backups, want %d", got, before+1)
	}
	if got := fulls(u.s3); len(got) != 1 {
		u.t.Errorf("full backups: %v", got)
	}
	if log := u.Logs(); strings.Contains(log, "MP313") || strings.Contains(log, dropped) {
		u.t.Error("changes are missing in S3")
	}
	quietHistory(u.t, u.Database)
}

// TestUpdateWithBackups changes the image in the normal setup, and goes back. In
// the end, the volume is lost. The second image restores it, and the first one
// continues.
func TestUpdateWithBackups(t *testing.T) {
	first, second := updateImages(t)
	s := S3(t)
	t.Parallel()
	u := newUpdate(t, s, first)
	for _, image := range []string{second, first} {
		waitForRows(t, u.w, 50)
		u.Stop()
		u.run(image)
		u.continues()
		if strings.Contains(u.Logs(), repaired) {
			t.Error("the stop was not clean")
		}
	}
	StandardCheck(t, u.Database, u.w)
	lose(t, u.Database)

	u.o.Volume, u.o.Image = docker.Volume(t), second
	u.Database = Start(t, approved(t, u.o))
	contains(t, u.Logs(), restored)
	u.rows()
	waitFor(t, u.Database, fullDone, 1, patience)
	u.Stop()
	u.run(first)
	u.Wait()
	u.rows()
	StandardCheck(t, u.Database, u.w)
}

// TestUpdateInOutage changes the image while changes wait and S3 is away. The
// new image waits for S3, as each start does, and then sends these changes.
func TestUpdateInOutage(t *testing.T) {
	first, second := updateImages(t)
	s := S3(t)
	t.Parallel()
	u := newUpdate(t, s, first)
	for _, image := range []string{second, first} {
		s.SetFaults(s3.Outage())
		file := u.mark()
		waitForRows(t, u.w, 200)
		u.Stop()
		u.run(image)
		waitFor(t, u.Database, "WARNING MP305", 1, patience)
		if uploaded(s, file) {
			t.Fatal("no change waited for S3")
		}
		s.SetFaults()
		u.arrives(file)
		u.continues()
	}
	StandardCheck(t, u.Database, u.w)
}

// TestUpdateAfterCrash kills a busy database, and a different image repairs it.
func TestUpdateAfterCrash(t *testing.T) {
	first, second := updateImages(t)
	s := S3(t)
	t.Parallel()
	u := newUpdate(t, s, first)
	if out, err := u.Exec("pgbench", "-i", "-q"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, image := range []string{second, first} {
		go u.Exec("pgbench", "-c", "4", "-R", "200", "-T", "600")
		waitForRows(t, u.w, 300)
		u.Kill()
		u.run(image)
		u.continues()
		contains(t, u.Logs(), repaired)
	}
	StandardCheck(t, u.Database, u.w)
}

// TestUpdateDuringBackup stops an image during the first full backup.
// The other image completes a full backup and restores it on an empty volume.
func TestUpdateDuringBackup(t *testing.T) {
	first, second := updateImages(t)
	t.Parallel()
	for name, images := range map[string][2]string{"update": {first, second}, "rollback": {second, first}} {
		t.Run(name, func(t *testing.T) {
			s := S3(t)
			t.Parallel()
			slowBackup(s)
			u := &update{t: t, o: restorer(t, s, docker.Volume(t), "BACKUP_INTERVAL", "5s")}
			u.o.Image = images[0]
			u.Database = Start(t, u.o)
			u.Query("create table marks (n int primary key)")
			u.mark()
			u.w = write(t, u.Database)
			for deadline := time.Now().Add(patience); s.Affected() == 0; time.Sleep(50 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("no backup began")
				}
			}
			u.Stop()
			s.SetFaults()
			if got := fulls(s); len(got) != 0 {
				t.Fatalf("the backup was not interrupted: %v", got)
			}
			var interrupted []string
			for key := range s.Objects() {
				rest, ok := strings.CutPrefix(key, place+"backup/main/")
				if label, file, _ := strings.Cut(rest, "/"); ok && file == "backup.manifest.copy" && strings.HasSuffix(label, "F") {
					interrupted = append(interrupted, label)
				}
			}
			if len(interrupted) != 1 {
				t.Fatalf("want one interrupted full backup, got %v", interrupted)
			}
			u.run(images[1])
			waitFor(t, u.Database, fullDone, 1, patience)
			full := fulls(s)
			if len(full) != 1 {
				t.Fatalf("want one complete full backup, got %v", full)
			}
			if full[0] == interrupted[0] {
				t.Logf("pgBackRest resumed the first full backup %s", full[0])
			} else {
				t.Logf("pgBackRest started the full backup again: %s became %s", interrupted[0], full[0])
			}

			// Restore all test rows from the full backup. The next backup must
			// end in a later second because pgBackRest records whole seconds.
			u.moreRows()
			u.w.Stop()
			moment := now(u.Database)
			time.Sleep(time.Second)
			u.nextBackup()
			// The standard check also commits a row after the target time.
			StandardCheck(t, u.Database, u.w)
			lose(t, u.Database)

			u.o.Volume = docker.Volume(t)
			u.o.Env = with(u.o.Env, "RESTORE_TO", moment)
			u.Database = Start(t, approved(t, u.o))
			contains(t, u.Logs(), restored, "The backup is "+full[0]+",")
			u.rows()
			waitFor(t, u.Database, fullDone, 1, patience)
			StandardCheck(t, u.Database, u.w)
		})
	}
}
