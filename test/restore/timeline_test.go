package restore

import (
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// TestUploadedAfterFailures loses S3 until Postgres stops its tries. Then no
// other change wakes Postgres, so "uploaded" must do it.
func TestUploadedAfterFailures(t *testing.T) {
	t.Parallel()
	s := newS3(t)
	d := source(t, s)
	d.sql("alter system set autovacuum = off")
	d.sql("select pg_reload_conf()")
	d.sql(schema)
	d.uploaded()
	s.SetFaults(s3.Outage())
	back := make(chan struct{})
	go func() {
		defer close(back)
		defer s.SetFaults()
		for t.Context().Err() == nil {
			if got, err := d.ask("select failed_count >= 3 from pg_stat_archiver"); err != nil || got == "t" {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	d.uploaded()
	<-back
	if got := d.sql("select failed_count >= 3 from pg_stat_archiver"); got != "t" {
		t.Error("the uploads did not fail")
	}
}

// apart is a little more than the time that the engine needs between a moment
// and the begin of a timeline. The test really waits, so all times are those of
// Postgres and of S3.
const apart = 63 * time.Second

// TestTimelines loses the volume, and restores from a place with two timelines.
// The backups are encrypted, and so are the files with the history.
func TestTimelines(t *testing.T) {
	t.Parallel()
	s := newS3(t)
	s.pass = "customer passphrase"
	d := source(t, s)
	d.sql(schema)
	d.tool("backup", "--type=full")
	fill(d, 2)
	mark := func(d *server) (at time.Time, state string) {
		time.Sleep(20 * time.Millisecond)
		at, state = moment(t, d.sql(now)), d.sql(sum)
		time.Sleep(20 * time.Millisecond)
		return at, state
	}
	first, atFirst := mark(d)
	d.sql("delete from orders where id <= 500")
	d.uploaded()
	d.Kill()

	// The second instance continues the backups, on timeline 2.
	second := target(t, s, writeKey)
	good(t, second.restore(setup{}))
	time.Sleep(time.Until(first.Add(apart)))
	second.serve(archiving...)
	fill(second, 1)
	near, _ := mark(second)
	fill(second, 1)
	second.uploaded()
	time.Sleep(time.Until(near.Add(apart)))
	later, atLater := mark(second)
	fill(second, 1)
	second.uploaded()
	last := second.sql(sum)
	second.Kill()

	run := func(name string, o setup, look func(*testing.T, *server, report)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to := target(t, s, readKey)
			look(t, to, to.restore(o))
		})
	}
	has := func(t *testing.T, to *server, r report, timeline uint32, target, want string) {
		t.Helper()
		good(t, r)
		if p, e := r.Result.Plan, r.Evidence; p.Timeline != timeline || p.Highest != 2 || e.Timeline != 3 || e.TargetTimeline != target {
			t.Errorf("%+v\n%+v", p, e)
		}
		to.serve("-c", "max_prepared_transactions=5")
		if got := to.sql(sum); got != want {
			t.Errorf("the database has %s, want %s", got, want)
		}
	}
	to := func(at time.Time) setup { return setup{Request: restore.Request{Target: at}} }
	run("newest follows the second one", setup{}, func(t *testing.T, to *server, r report) { has(t, to, r, 2, "2", last) })
	run("moment on the first one", to(first), func(t *testing.T, to *server, r report) { has(t, to, r, 1, "current", atFirst) })
	run("moment on the second one", to(later), func(t *testing.T, to *server, r report) { has(t, to, r, 2, "2", atLater) })
	// The clocks of S3 and of Postgres can differ, so nobody can tell which
	// timeline is correct here.
	run("moment near the begin of the second one", to(near), func(t *testing.T, to *server, r report) { refused(t, r, restore.ReasonUnclear) })
	wrong := setup{}
	wrong.Change.Timeline = 1
	run("the tool follows the wrong one", wrong, func(t *testing.T, to *server, r report) { refused(t, r, restore.ReasonEvidence) })
	// The tool then stops at the same moment, so only the timeline is different.
	other := to(first)
	other.Change.Timeline = 2
	run("moment on the wrong one", other, func(t *testing.T, to *server, r report) { refused(t, r, restore.ReasonEvidence) })
	missing := setup{}
	missing.Change.Timeline = 7
	run("the tool does not find one", missing, func(t *testing.T, to *server, r report) { refused(t, r, restore.ReasonTool) })
}
