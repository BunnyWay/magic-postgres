package restore

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/restore"
)

// TestGap loses one change file in S3, but keeps the later ones. This is what
// parallel uploads leave behind when the volume goes away.
func TestGap(t *testing.T) {
	t.Parallel()
	d := source(t, newS3(t))
	d.sql(schema)
	d.tool("backup", "--type=full")
	fill(d, 4)
	time.Sleep(20 * time.Millisecond)
	mark := moment(t, d.sql(now))
	atMark := d.sql(sum)
	time.Sleep(20 * time.Millisecond)
	// The commit after the moment is in a file before the gap.
	fill(d, 4)
	d.uploaded()
	file := d.sql("select pg_walfile_name(pg_current_wal_lsn())")
	fill(d, 4)
	end := moment(t, d.sql(now))
	fill(d, 1)
	d.uploaded()
	last := d.sql(sum)
	d.Kill()

	// broken returns the storage without the file, and a function that brings the
	// file back.
	broken := func(t *testing.T) (*store, func()) {
		s := clone(t, d.s3)
		key, ok := change(s, file)
		if !ok {
			t.Fatal(file + " is not in S3")
		}
		content, _ := s.Read(key)
		s.Delete(key)
		return s, func() { s.Write(key, content) }
	}

	t.Run("newest", func(t *testing.T) {
		t.Parallel()
		// All files arrived in the same seconds, and this must not matter.
		s, _ := broken(t)
		before := s.Objects()
		to := target(t, s, readKey)
		r := to.restore(setup{Pause: 50 * time.Millisecond})
		refused(t, r, restore.ReasonGap)
		if !strings.Contains(r.Error, file) || strings.Count(r.Log, "GAP "+file) != 1 || strings.Contains(r.Log, "PROGRESS") {
			t.Errorf("%s\n%s", r.Error, r.Log)
		}
		if out, err := to.ExecRoot("find", root, "-name", "*.restoring"); err != nil || out != "" {
			t.Errorf("the volume changed: %v %s", err, out)
		}
		if !maps.Equal(before, s.Objects()) {
			t.Error("S3 changed")
		}
	})
	t.Run("the file is only late", func(t *testing.T) {
		t.Parallel()
		s, arrive := broken(t)
		to := target(t, s, readKey)
		wait := to.begin(setup{Pause: 2 * time.Second})
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if log, _ := to.ExecRoot("cat", "/harness.log"); strings.Contains(log, "GAP "+file) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the restore does not see the gap")
			}
		}
		arrive()
		good(t, wait())
		to.serve("-c", "max_prepared_transactions=5")
		if got := to.sql(sum); got != last {
			t.Errorf("the database has %s, want %s", got, last)
		}
	})
	t.Run("moment before it", func(t *testing.T) {
		t.Parallel()
		s, _ := broken(t)
		to := target(t, s, readKey)
		r := to.restore(setup{Request: restore.Request{Target: mark}})
		good(t, r)
		if g := r.Result.Plan.Gap; g == nil || g.Missing != file || !r.Evidence.StoppedBefore.After(mark) {
			t.Errorf("%+v\n%+v", g, r.Evidence)
		}
		to.serve("-c", "max_prepared_transactions=5")
		if got := to.sql(sum); got != atMark {
			t.Errorf("the database has %s, want %s", got, atMark)
		}
	})
	t.Run("moment after it", func(t *testing.T) {
		t.Parallel()
		// The times of the files do not show this, so Postgres finds it.
		s, _ := broken(t)
		r := target(t, s, readKey).restore(setup{Request: restore.Request{Target: end}})
		refused(t, r, restore.ReasonGap)
		if !strings.Contains(r.Error, file) || !strings.Contains(r.Log, "recovery ended before configured recovery target was reached") {
			t.Errorf("%s\n%s", r.Error, r.Log)
		}
	})
}
