package image

import (
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const (
	historyRepaired = "INFO MP326"
	historyWrong    = "WARNING MP327"
	// historyFile begins the timeline of the first restore.
	historyFile = place + "archive/main/19-1/00000002.history"
)

// histories lists the history files in the place of the tests.
func histories(s *s3.Server) (found []string) {
	for key := range s.Objects() {
		if strings.HasPrefix(key, place) && strings.HasSuffix(key, ".history") {
			found = append(found, key)
		}
	}
	return found
}

// quietHistory expects no message about the timeline history.
func quietHistory(t *testing.T, d *Database) {
	t.Helper()
	for _, code := range []string{historyRepaired, historyWrong} {
		if strings.Contains(d.Logs(), code) {
			t.Errorf("%s is in the log", code)
		}
	}
}

// oldPlace is a place in S3 that 19.0-v2 made after a restore: it has no history file.
type oldPlace struct {
	*update
	// source is the history file on the volume, and uploads counts those to S3.
	source  string
	uploads atomic.Int32
	// left is what 19.0-v2 left in S3, and volume what it left on the volume.
	left   map[string]string
	volume string
	// moment is after the full backup in the new location and before the last rows.
	moment string
	// repaired is the history file in S3 after the last repair, as S3 has it.
	repaired string
}

func newOldPlace(t *testing.T, s *s3.Server, env ...string) *oldPlace {
	t.Helper()
	u := newUpdate(t, s, release2, append([]string{"BACKUP_NAME", "first"}, env...)...)
	u.w.Stop()
	file := endFile(u.Database)
	for deadline := time.Now().Add(patience); u.Query(`select coalesce(last_archived_wal collate "C" >= '`+file+`', false)::text from pg_stat_archiver`) != "true"; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(file + " is not in S3")
		}
	}
	u.Kill()
	u.o.Volume = docker.Volume(t)
	u.Database = Start(t, approved(t, u.o))
	waitFor(t, u.Database, fullDone, 1, patience)
	u.Stop()
	u.o.Env = with(u.o.Env, "BACKUP_NAME", "shop")
	u.Database = Start(t, u.o)
	waitFor(t, u.Database, fullDone, 1, patience)
	moment := now(u.Database)
	u.arrives(u.mark())
	u.Stop()
	o := &oldPlace{update: u, moment: moment, left: s.Objects(), volume: Snapshot(t, u.o.Volume)}
	if found := histories(s); len(found) > 0 {
		t.Fatalf("19.0-v2 made %v, so this test proves nothing", found)
	}
	o.source = o.shell("cat 00000002.history") + "\n"
	o.faults()
	return o
}

// faults replaces the faults of S3, and continues to count the uploads.
func (o *oldPlace) faults(more ...s3.Fault) {
	o.s3.SetFaults(append([]s3.Fault{{Match: func(r *http.Request) bool {
		if historyRequest(r) && !reads(r) {
			o.uploads.Add(1)
		}
		return false
	}}}, more...)...)
}

func historyRequest(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, ".history") }

func reads(r *http.Request) bool { return r.Method == http.MethodGet || r.Method == http.MethodHead }

// shell runs a script in pg_wal, while no database runs.
func (o *oldPlace) shell(script string) string {
	o.t.Helper()
	image, _ := build(o.t)
	return docker.Shell(o.t, image, o.o.Volume, Root, "cd "+Root+"/19/docker/pg_wal && "+script)
}

// repairs has one start of the new image, which must complete the place. A restore must
// then accept it.
func (o *oldPlace) repairs() {
	o.t.Helper()
	// Later backups can hide a fault. So this copy has S3 as it is at the message.
	atMessage := S3(o.t)
	for key := range o.s3.Objects() {
		content, _ := o.s3.Read(key)
		atMessage.Write(key, content)
	}
	o.uploads.Store(0)
	o.run("")
	o.Wait()
	contains(o.t, o.Logs(), historyRepaired, "00000002.history")
	if strings.Contains(o.Logs(), historyWrong) || strings.Count(o.Logs(), historyRepaired) != 1 {
		o.t.Error("a warning after the repair, or not one message")
	}
	// The tool reads the file with the key of the place.
	answer := tool(o.t, o.Database, "repo-get", strings.TrimPrefix(historyFile, place))
	if string(answer.Stdout) != o.source || o.uploads.Load() != 1 {
		o.t.Errorf("S3 has %q after %d uploads, want %q: %s", answer.Stdout, o.uploads.Load(), o.source, answer.Stderr)
	}
	stored, _ := o.s3.Read(historyFile)
	if strings.HasPrefix(string(stored), "Salted__") != encrypted(o.t, o.s3, "shop") {
		o.t.Errorf("the encryption of the history file is not that of the backups: %q", stored)
	}
	o.repaired = string(stored)
	expect(o.t, o.Database, "status", patience, "Protection     Protected.")
	o.arrives(o.mark())
	o.Stop()
	// An empty volume shows an approval only if the plan of a restore accepts the place.
	atMessage.Write(historyFile, stored)
	lost := o.o
	lost.S3, lost.Volume = atMessage, docker.Volume(o.t)
	approved(o.t, lost)
}

// warned has one start with exactly one warning. The database runs, and its change
// files reach S3.
func (o *oldPlace) warned(texts ...string) {
	o.t.Helper()
	o.run("")
	o.Wait()
	waitFor(o.t, o.Database, "INFO MP201", 1, patience)
	o.rows()
	contains(o.t, o.Logs(), texts...)
	expect(o.t, o.Database, "status", patience, "Protection     AT RISK. See MP327 in the log.")
	o.arrives(o.mark())
	if n := strings.Count(o.Logs(), historyWrong); n != 1 || strings.Contains(o.Logs(), historyRepaired) {
		o.t.Errorf("%d warnings, or a repair", n)
	}
}

// comesBack expects a quiet start after the repair, and all rows after the loss of
// the volume.
func (o *oldPlace) comesBack() {
	o.t.Helper()
	o.run("")
	o.Wait()
	quietHistory(o.t, o.Database)
	if got, _ := o.s3.Read(historyFile); string(got) != o.repaired || o.uploads.Load() != 1 {
		o.t.Errorf("the next start changed the history: %q after %d uploads", got, o.uploads.Load())
	}
	o.mark()
	lose(o.t, o.Database)
	o.o.Volume = docker.Volume(o.t)
	o.Database = Start(o.t, approved(o.t, o.o))
	contains(o.t, o.Logs(), restored)
	quietHistory(o.t, o.Database)
	o.rows()
	waitFor(o.t, o.Database, fullDone, 1, patience)
	StandardCheck(o.t, o.Database, o.w)
}

// TestHistoryOfOldPlace: the new image repairs an old place, or warns at each start.
// After the repair, the place brings all rows back.
func TestHistoryOfOldPlace(t *testing.T) {
	t.Parallel()
	// The files in S3 and on the volume are those of 19.0-v2. No other start of the new
	// image comes before.
	t.Run("first start", func(t *testing.T) {
		s := S3(t)
		t.Parallel()
		o := newOldPlace(t, s)
		if o.o.Image != release2 || !maps.Equal(s.Objects(), o.left) || Snapshot(t, o.o.Volume) != o.volume {
			t.Fatal("something changed the files of 19.0-v2")
		}
		o.repairs()
		o.comesBack()
	})
	t.Run("later starts", func(t *testing.T) {
		s := S3(t)
		t.Parallel()
		laterStarts(t, s, newOldPlace(t, s))
	})
	t.Run("encrypted", func(t *testing.T) {
		s := S3(t)
		t.Parallel()
		o := newOldPlace(t, s, "BACKUP_PASSPHRASE", "a real passphrase")
		if !encrypted(t, s, "shop") {
			t.Fatal("19.0-v2 did not encrypt the place, so this test proves nothing")
		}
		o.repairs()
		o.comesBack()
	})
	t.Run("failed upload", func(t *testing.T) {
		s := S3(t)
		t.Parallel()
		failedUploads(t, s, newOldPlace(t, s))
	})
	t.Run("archive", func(t *testing.T) {
		s := S3(t)
		t.Parallel()
		archiveContinues(t, s, newOldPlace(t, s))
	})
}

// failedUploads has S3 that refuses the upload, and then S3 that takes the file but
// does not give it back. After each of them, the next start completes the place.
func failedUploads(t *testing.T, s *s3.Server, o *oldPlace) {
	o.faults(s3.Fault{Status: http.StatusForbidden, Match: func(r *http.Request) bool { return historyRequest(r) && !reads(r) }})
	o.warned("The cause is the upload", "The upload failed", "start the container again")
	if found := histories(s); len(found) > 0 || s.Affected() == 0 {
		t.Errorf("S3 has %v after %d refused uploads", found, s.Affected())
	}
	o.Stop()
	o.faults()
	o.repairs()

	s.Delete(historyFile)
	o.uploads.Store(0)
	o.faults(s3.Fault{Status: http.StatusForbidden, Match: func(r *http.Request) bool {
		return historyRequest(r) && reads(r) && o.uploads.Load() > 0
	}})
	o.warned("The cause is the upload", "after the upload", "start the container again")
	if s.Affected() == 0 {
		t.Error("S3 gave the file back, so this test proves nothing")
	}
	o.Stop()
	o.faults()
	o.run("")
	o.Wait()
	expect(t, o.Database, "status", patience, "Protection     Protected.")
	quietHistory(t, o.Database)
	if got, _ := s.Read(historyFile); string(got) != o.source || o.uploads.Load() != 1 {
		t.Errorf("S3 has %q after %d uploads, want %q", got, o.uploads.Load(), o.source)
	}
}

// archiveContinues has a volume without the history file, and then a conflict. The
// change files and a backup reach S3 each time.
func archiveContinues(t *testing.T, s *s3.Server, o *oldPlace) {
	continues := func(texts ...string) {
		t.Helper()
		history, _ := s.Read(historyFile)
		before := len(labels(s))
		o.warned(texts...)
		expect(t, o.Database, "backup now", patience, "INFO MP706")
		waitFor(t, o.Database, fullDone, 1, patience)
		expect(t, o.Database, "status", patience, "done at ", "AT RISK. See MP327")
		if got := len(labels(s)); got != before+1 {
			t.Errorf("%d backups, want %d", got, before+1)
		}
		o.arrives(o.mark())
		if strings.Contains(o.Logs(), "MP311") {
			t.Error("change files waited too long")
		}
		if got, _ := s.Read(historyFile); string(got) != string(history) || o.uploads.Load() != 0 {
			t.Errorf("S3 has %q, want %q, after %d uploads", got, history, o.uploads.Load())
		}
		o.Stop()
	}
	o.shell("mv 00000002.history /var/lib/postgresql/saved")
	continues("The cause is no source")
	if found := histories(s); len(found) > 0 {
		t.Errorf("without a source, S3 has %v", found)
	}
	// With this mark, Postgres gives the file to the archive command. The backup tool
	// replaces a file in S3 without a question.
	o.shell("mv /var/lib/postgresql/saved 00000002.history && mv archive_status/00000002.history.done archive_status/00000002.history.ready")
	s.Write(historyFile, []byte("1\t0/100000\ta different restore\n"))
	continues("The cause is a conflict")
	// Without the new mark, Postgres never gave the file to the command.
	o.shell("test -e archive_status/00000002.history.done")
}

// laterStarts has places that the image cannot repair, with two starts for each. Each
// start adds change files.
func laterStarts(t *testing.T, s *s3.Server, u *oldPlace) {
	// warns has two starts, and nothing changes the history in S3.
	warns := func(texts ...string) {
		t.Helper()
		before, _ := s.Read(historyFile)
		for range 2 {
			u.warned(texts...)
			u.Stop()
		}
		if after, _ := s.Read(historyFile); string(after) != string(before) || u.uploads.Load() != 0 {
			t.Errorf("S3 has %q, want %q, after %d uploads", after, before, u.uploads.Load())
		}
	}

	u.shell("mv 00000002.history /var/lib/postgresql/saved")
	warns("The cause is no source", "export your data with pg_dump", "Keep the volume")
	if found := histories(s); len(found) > 0 {
		t.Errorf("without a source, S3 has %v", found)
	}
	// S3 also has a damaged file. A new place does not help, because the volume has no
	// file for it.
	s.Write(historyFile, []byte("1\t0/"))
	warns("The cause is a conflict", "export your data with pg_dump", "A new BACKUP_NAME does not help")
	s.Delete(historyFile)
	u.shell("mv /var/lib/postgresql/saved 00000002.history")

	// The first place has the begin of timeline 2. With it, no wrong position fits: in
	// the same change file, or in the one before.
	begin := place + "archive/main/19-1/0000000200000000/"
	var copied []string
	for key := range s.Objects() {
		if name, ok := strings.CutPrefix(key, strings.Replace(begin, "/shop/", "/first/", 1)); ok && strings.HasSuffix(name, ".gz") {
			content, _ := s.Read(key)
			s.Write(begin+name, content)
			copied = append(copied, begin+name)
		}
	}
	fields := strings.Split(strings.TrimSpace(u.source), "\t")
	at, err := strconv.ParseUint(strings.TrimPrefix(fields[1], "0/"), 16, 32)
	if len(copied) == 0 || len(fields) != 3 || err != nil {
		t.Fatalf("%d change files, and the history %q", len(copied), u.source)
	}
	u.shell("cp -p 00000002.history /var/lib/postgresql/saved")
	for _, wrong := range []uint64{at + 96, at - 1<<20} {
		u.shell(fmt.Sprintf(`printf '1\t0/%X\t%%s\n' 'a wrong position' > 00000002.history`, wrong))
		warns("The cause is a conflict", "The WAL segments in S3 do not show that the timeline begins at this position")
	}
	u.shell("mv /var/lib/postgresql/saved 00000002.history")

	// With this mark, Postgres itself uploads the file.
	u.shell("mv archive_status/00000002.history.done archive_status/00000002.history.ready")
	s.Write(historyFile, []byte("1\t0/100000\ta different restore\n"))
	warns("The cause is a conflict", "Set BACKUP_NAME to a new, random backup ID", "message MP308")
	s.Delete(historyFile)

	// The first repair has the begin of the timeline in S3. The second one has only the
	// files of the place itself.
	u.repairs()
	s.Delete(historyFile)
	for _, key := range copied {
		s.Delete(key)
	}
	u.repairs()
	u.comesBack()
}

// TestHistoryBeforeRepair checks both refusals on an empty volume.
func TestHistoryBeforeRepair(t *testing.T) {
	s := S3(t)
	t.Parallel()
	o := newOldPlace(t, s)
	t.Run("missing history", func(t *testing.T) {
		refusedEverywhere(t, restorer(t, s, docker.Volume(t), "BACKUP_NAME", "shop"),
			"REFUSED MP420", "There is no approval", "the history file of timeline 2 is missing")
	})

	// S3 records the upload as the start of timeline 2. Stay outside the one-minute
	// interval where the image refuses any target because the clocks can differ.
	time.Sleep(time.Minute)
	o.repairs()
	t.Run("earlier moment", func(t *testing.T) {
		refusedEverywhere(t, restorer(t, s, docker.Volume(t), "BACKUP_NAME", "shop", "RESTORE_TO", o.moment),
			"REFUSED MP420", "There is no approval", "no backup leads to timeline 1")
	})
}

// TestHistoryRollback checks all rows and a new backup on the same volume with 19.0-v3.
func TestHistoryRollback(t *testing.T) {
	t.Parallel()
	for _, result := range []string{"repair", "warning"} {
		t.Run(result, func(t *testing.T) {
			s := S3(t)
			t.Parallel()
			o := newOldPlace(t, s)
			if result == "repair" {
				o.repairs()
			} else {
				o.shell("rm 00000002.history")
				o.run("")
				o.Wait()
				waitFor(t, o.Database, "INFO MP201", 1, patience)
				contains(t, o.Logs(), historyWrong, "The cause is no source")
				o.arrives(o.mark())
				o.Stop()
			}

			o.run(release3)
			o.Wait()
			o.rows()
			c, err := pgx.Connect(t.Context(), o.Inside())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close(t.Context())
			if problems, err := o.w.Verify(t.Context(), c); err != nil || len(problems) != 0 {
				t.Fatalf("writer rows: %v, %v", problems, err)
			}
			o.nextBackup()
			waitFor(t, o.Database, fullDone, 1, patience)
		})
	}
}
