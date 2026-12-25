package image

import (
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// sameS3 copies the content of S3, so that each case can break it.
func sameS3(t *testing.T, s *s3.Server) *s3.Server {
	t.Helper()
	c := S3(t)
	for key := range s.Objects() {
		if content, ok := s.Read(key); ok {
			c.Write(key, content)
		}
	}
	return c
}

// changesAfter selects the requests for change files after the first n.
func changesAfter(n int32) func(*http.Request) bool {
	var hits atomic.Int32
	return func(r *http.Request) bool {
		return r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/0000000100000000/") && hits.Add(1) > n
	}
}

// noDatabase fails the test if a volume has a database with its name.
func noDatabase(t *testing.T, volume string) {
	t.Helper()
	if snapshot := Snapshot(t, volume); strings.Contains(snapshot, "docker/PG_VERSION") {
		t.Errorf("the volume has a database:\n%.2000s", snapshot)
	}
}

func waitForFault(t *testing.T, s *s3.Server) {
	t.Helper()
	for deadline := time.Now().Add(40 * time.Second); s.Affected() == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the restore does not get to the fault")
		}
	}
}

// TestRestoreFailures has each case where a restore must not give a database,
// and the cases where it must continue.
func TestRestoreFailures(t *testing.T) {
	good := S3(t)
	t.Parallel()
	d := Start(t, restorer(t, good, docker.Volume(t), "BACKUP_INTERVAL", "5s"))
	waitFor(t, d, fullDone, 1, time.Minute)
	time.Sleep(time.Second)
	d.Query("create table numbers (n int, text text)")
	var moment string
	for i := range 6 {
		d.Query("insert into numbers select n, repeat(md5(random()::text), 10) from generate_series(1, 5000) n")
		if i == 0 {
			moment = now(d)
		}
	}
	lose(t, d)
	end := time.Now().UTC().Format(time.RFC3339Nano)
	complete := func(t *testing.T, d *Database) {
		t.Helper()
		if got := d.Query("select count(*)::text from numbers"); got != "30000" {
			t.Errorf("%s rows", got)
		}
	}

	t.Run("killed, and then stopped", func(t *testing.T) {
		t.Parallel()
		s, volume := sameS3(t, good), docker.Volume(t)
		o := approved(t, restorer(t, s, volume))
		s.SetFaults(s3.Fault{Delay: time.Second, Match: changesAfter(3)})
		d := Run(t, o)
		waitForFault(t, s)
		d.Kill()
		noDatabase(t, volume)
		// S3 is empty now. The rest of the restore still says that there was a
		// database.
		contains(t, Refused(t, restorer(t, S3(t), volume)), "REFUSED MP405")
		s.SetFaults(s3.Fault{Delay: time.Second, Match: changesAfter(3)})
		d = Run(t, o)
		waitForFault(t, s)
		d.Signal("TERM")
		if code := d.Container.Wait(15 * time.Second); code != 0 {
			t.Errorf("exit code %d", code)
		}
		contains(t, d.Logs(), "INFO MP412")
		noDatabase(t, volume)
		s.SetFaults()
		d = Start(t, o)
		complete(t, d)
		d.Stop()
		if strings.Contains(Snapshot(t, volume), ".restoring") {
			t.Error("the rest of the restore is still there")
		}
	})

	t.Run("S3 stops for some seconds", func(t *testing.T) {
		t.Parallel()
		s := sameS3(t, good)
		o := approved(t, restorer(t, s, docker.Volume(t)))
		after, began := changesAfter(3), atomic.Int64{}
		s.SetFaults(s3.Fault{Cut: true, Match: func(r *http.Request) bool {
			if began.Load() == 0 && !after(r) {
				return false
			}
			began.CompareAndSwap(0, time.Now().UnixNano())
			return time.Since(time.Unix(0, began.Load())) < 8*time.Second
		}})
		d := Run(t, o)
		// The default of the tool for one question is 1 minute.
		waitFor(t, d, "INFO MP201", 1, 3*time.Minute)
		if s.Affected() == 0 {
			t.Error("no request failed, so this test proves nothing")
		}
		complete(t, d)
	})

	t.Run("a different restore begins", func(t *testing.T) {
		t.Parallel()
		s, volume := sameS3(t, good), docker.Volume(t)
		o := approved(t, restorer(t, s, volume))
		s.SetFaults(s3.Fault{Delay: 500 * time.Millisecond, Match: changesAfter(3)})
		d := Run(t, o)
		waitForFault(t, s)
		// This is what the claim of a second approved volume leaves in S3.
		content, _ := s.Read(record("shop"))
		id := regexp.MustCompile(`"id": "[A-Z2-7]{26}"`)
		other := id.ReplaceAll(content, []byte(`"id": "ABCDEFGHIJKLMNOPQRSTUVWXYZ"`))
		if bytes.Equal(content, other) {
			t.Fatalf("no open request in the record: %s", content)
		}
		s.Write(record("shop"), other)
		if code := d.Container.Wait(time.Minute); code != 1 {
			t.Errorf("exit code %d", code)
		}
		contains(t, d.Logs(), "ERROR MP408", "does not own")
		noDatabase(t, volume)
		if now, _ := s.Read(record("shop")); !bytes.Equal(now, other) {
			t.Errorf("the restore changed the record of the other one: %s", now)
		}
	})

	// refuses expects that there is no database, and that the backups do not
	// change. An approved request also writes its record.
	refuses := func(name string, operator bool, change func(s *s3.Server), env []string, texts ...string) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, volume := sameS3(t, good), docker.Volume(t)
			change(s)
			backups := func() map[string]string {
				all := s.Objects()
				delete(all, record("shop"))
				return all
			}
			before, o := backups(), restorer(t, s, volume, env...)
			if operator {
				o = approved(t, o)
			}
			contains(t, Refused(t, o), texts...)
			noDatabase(t, volume)
			if !maps.Equal(before, backups()) {
				t.Error("the backups changed")
			}
		})
	}
	nothing := func(*s3.Server) {}
	refuses("change file damaged before the upload", true, func(s *s3.Server) {
		// The checksum in the name is correct, so only Postgres can see it.
		key := middleFile(t, s)
		content, _ := s.Read(key)
		r, err := gzip.NewReader(bytes.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		plain, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		plain[len(plain)/2] ^= 0xff
		var packed bytes.Buffer
		w := gzip.NewWriter(&packed)
		w.Write(plain)
		w.Close()
		s.Delete(key)
		s.Write(fmt.Sprintf("%s-%x.gz", key[:strings.LastIndex(key, "-")], sha1.Sum(plain)), packed.Bytes())
	}, nil, "ERROR MP408", "did not get to the last change file")
	refuses("automatic restore is off", false, nothing, []string{"AUTO_RESTORE", "off"}, "REFUSED MP402")
	// Only Postgres finds the end of the changes, so the volume offers an approval.
	refuses("moment after the end", true, nothing, []string{"RESTORE_TO", end}, "ERROR MP408", "the backups end before this moment")
	// Here, the volume offers no approval, and tells why.
	refuses("source without a backup", false, nothing, []string{"BACKUP_NAME", "copy", "RESTORE_FROM", "other"}, "REFUSED MP420", "There is no approval", "no backup")
	refuses("copy to a used place", false, nothing, []string{"RESTORE_FROM", "other"}, "REFUSED MP420", "There is no approval", "this place is in use")
	refuses("damaged record", false, func(s *s3.Server) { s.Write(record("shop"), []byte(`{`)) }, nil, "REFUSED MP420", "There is no approval", "record")

	t.Run("upload interrupted by the loss", func(t *testing.T) {
		t.Parallel()
		// All files arrived in some seconds, so this is what parallel uploads
		// leave behind. The later files prove that changes are missing.
		s, volume := sameS3(t, good), docker.Volume(t)
		key := middleFile(t, s)
		s.Delete(key)
		_, file, _ := strings.Cut(key, "/0000000100000000/")
		file, _, _ = strings.Cut(file, "-")
		before := s.Objects()
		d := Run(t, restorer(t, s, volume))
		// This is the real limit of the image, and not a shorter one.
		if code := d.Container.Wait(4 * time.Minute); code != 1 {
			t.Errorf("exit code %d", code)
		}
		contains(t, d.Logs(), "WARNING MP414", "REFUSED MP415", "The first missing change file is "+file, "The last known safe point is the end of ")
		if log := d.Logs(); strings.Contains(log, restored) || strings.Contains(log, "restored log file") {
			t.Error("the restore began")
		}
		noDatabase(t, volume)
		if strings.Contains(Snapshot(t, volume), ".restoring") {
			t.Error("the volume changed")
		}
		if !maps.Equal(before, s.Objects()) {
			t.Error("S3 changed")
		}
		// A moment before the gap is the explicit way out. Postgres proves it.
		d = Start(t, approved(t, restorer(t, s, volume, "RESTORE_TO", moment)))
		contains(t, d.Logs(), restored, "The change file "+file+" is missing in S3. The moment is before it.")
		if got := d.Query("select count(*)::text from numbers"); got != "5000" {
			t.Errorf("%s rows", got)
		}
	})

	t.Run("upload arrives late", func(t *testing.T) {
		t.Parallel()
		s := sameS3(t, good)
		o := approved(t, restorer(t, s, docker.Volume(t)))
		key := middleFile(t, s)
		content, _ := s.Read(key)
		s.Delete(key)
		d := Run(t, o)
		waitFor(t, d, "WARNING MP414", 1, 30*time.Second)
		s.Write(key, content)
		waitFor(t, d, "INFO MP201", 1, time.Minute)
		d.Wait()
		complete(t, d)
	})

	t.Run("damaged in S3", func(t *testing.T) {
		t.Parallel()
		// The tool sees this damage. It can be a bad connection too, so Postgres
		// waits 10 minutes, and never opens the database. TestRestore in
		// test/restore has the end of this time.
		s, volume := sameS3(t, good), docker.Volume(t)
		o := approved(t, restorer(t, s, volume))
		key := middleFile(t, s)
		content, _ := s.Read(key)
		content = bytes.Clone(content)
		content[len(content)/2] ^= 0xff
		s.Write(key, content)
		d := Run(t, o)
		waitFor(t, d, "ERROR: [", 3, time.Minute)
		noDatabase(t, volume)
		if log := d.Logs(); strings.Contains(log, "archive recovery complete") || strings.Contains(log, restored) {
			t.Error("the restore did not wait")
		}
		d.Stop()
		contains(t, d.Logs(), "INFO MP412")
	})

	t.Run("record without a backup", func(t *testing.T) {
		t.Parallel()
		s, volume := S3(t), docker.Volume(t)
		s.Write(record("shop"), []byte(`{"version":1,"place":"test-zone/shop","consumed":[],"adopted":"ABCDEFGHIJKLMNOPQRSTUVWXYZ"}`))
		contains(t, Refused(t, restorer(t, s, volume)), "REFUSED MP413")
		noDatabase(t, volume)
	})
}

// middleFile returns a change file that a replay needs after the backup.
func middleFile(t *testing.T, s *s3.Server) string {
	var all []string
	for key := range s.Objects() {
		if strings.Contains(key, "/0000000100000000/") && !strings.HasSuffix(key, "/") && !strings.HasSuffix(key, ".backup") {
			all = append(all, key)
		}
	}
	if slices.Sort(all); len(all) < 9 {
		t.Fatalf("only %d change files", len(all))
	}
	return all[len(all)*2/3]
}
