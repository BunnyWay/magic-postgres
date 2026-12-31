package replica

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/load"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

const (
	// mostUsed is the limit for the primary volume in percent. The image protects a quarter of 1 GB.
	mostUsed = 75
	// walBytes is the WAL of one script. The messages use no space in a table.
	walBytes = 16_000_000

	walScript    = sql + `select count(pg_logical_emit_message(false, 'faults', repeat('x', 1000000))) from generate_series(1, 16)"`
	spaceScript  = `df -B1 --output=avail,size "$PGDATA" | awk 'NR == 2 { print "free=" $1; print "size=" $2 }'`
	senderScript = sql + `select 'active=' || active from pg_replication_slots where slot_name = 'magic_postgres_replica'"`
	startScript  = sql + `select 'started=' || extract(epoch from pg_postmaster_start_time())"`
	// The replica never writes this file again after the copy.
	copyScript     = `stat -c 'copy=%.9Y' "$PGDATA.replica/data/PG_VERSION"`
	positionScript = sql + `select 'position=' || pg_current_wal_lsn()"`
	replayScript   = sql + `select 'replayed=' || (pg_last_wal_replay_lsn() >= '%s')"`
)

// rowsScript reads the numbers of all orders, and one sum of all rows in the tables of the test.
var rowsScript = func() string {
	var tables []string
	for _, name := range []string{"orders", "accounts", "documents", "files", "events"} {
		tables = append(tables, "select hashtextextended(t::text, 0) h from magic_scale."+name+" t")
	}
	return sql + `select 'standby=' || pg_is_in_recovery()" -c "select 'sum=' || sum(h) from (` + strings.Join(tables, " union all ") +
		`) a" -c "select 'orders=' || coalesce(string_agg(n::text, ' ' order by n), 'none') from magic_scale.orders"`
}()

func statusLine(text string) *regexp.Regexp { return regexp.MustCompile(`(?m)^` + text + `$`) }

// Lines of the status. The first group is a number of bytes.
var (
	apart    = statusLine(`Replica +not connected`)
	current  = statusLine(`Replica lag +current`)
	behind   = statusLine(`Replica lag +([1-9][0-9]{7,}) bytes`) // From 10 MB on, so it is after walScript.
	unknown  = statusLine(`Replica lag +not known`)
	retained = statusLine(`Retained WAL +([0-9]+) bytes`)
	limit    = statusLine(`WAL limit +([1-9][0-9]*) bytes`)

	follows   = statusLine(`Primary +connected`)
	alone     = statusLine(`Primary +not connected`)
	needsCopy = statusLine(`Primary +not connected\. This replica needs a new copy\. See MP527 in the log\.`)

	position = regexp.MustCompile(`^[0-9A-F]{1,8}/[0-9A-F]{1,8}\z`)
)

type lines = []*regexp.Regexp

// trial is the case faults. r is the replica that must follow the primary now.
type trial struct {
	p, r *app
	l    *load.Load
	s    *result
}

// shows waits until the status of an app has all lines, and returns the numbers in them.
func (a *app) shows(ctx context.Context, what string, want lines) (got map[*regexp.Regexp]int64, err error) {
	err = a.database().Status(ctx, what, func(out string) (bool, error) {
		got = map[*regexp.Regexp]int64{}
		for _, line := range want {
			m := line.FindStringSubmatch(out)
			if m == nil {
				return false, nil
			}
			if len(m) > 1 {
				n, err := strconv.ParseInt(m[1], 10, 64)
				if err != nil {
					return false, err
				}
				got[line] = n
			}
		}
		return true, nil
	})
	return got, err
}

// wal returns the retained WAL and its limit from the status of the primary.
func (t *trial) wal(ctx context.Context, what string, more ...*regexp.Regexp) (kept, most int64, err error) {
	got, err := t.p.shows(ctx, what+" on the primary", append(lines{running, retained, limit}, more...))
	if err == nil && got[retained] > got[limit] {
		err = base.Stop("the primary retains more WAL than its limit")
	}
	return got[retained], got[limit], err
}

// space refuses a primary volume that is almost full.
func (t *trial) space(ctx context.Context) (string, error) {
	got, err := t.p.database().Repeat(ctx, "free space", spaceScript)
	if err != nil {
		return "", err
	}
	free, bad := strconv.ParseInt(got["free"], 10, 64)
	size, err := strconv.ParseInt(got["size"], 10, 64)
	if bad != nil || err != nil || size <= 0 || free < 0 || free > size {
		return "", base.Stop("the free space of the primary is not known")
	}
	used := 100 - 100*float64(free)/float64(size)
	t.s.Used = max(t.s.Used, used)
	if used > mostUsed {
		return "", base.Stop(fmt.Sprintf("the primary volume is %.0f percent full", used))
	}
	return got["free"], nil
}

// both reads the status in both apps and the free space of the primary.
func (t *trial) both(ctx context.Context, what string, primary, replica lines) (map[string]string, error) {
	kept, most, err := t.wal(ctx, what, primary...)
	if err != nil {
		return nil, err
	}
	if _, err := t.r.shows(ctx, what+" on the replica", append(lines{running, role}, replica...)); err != nil {
		return nil, err
	}
	free, err := t.space(ctx)
	return map[string]string{"primary_free_bytes": free, "retained_wal_bytes": fmt.Sprint(kept), "wal_limit_bytes": fmt.Sprint(most)}, err
}

func (a *app) copied(ctx context.Context) (string, error) {
	got, err := a.database().Repeat(ctx, "time of the copy", copyScript)
	if err == nil && got["copy"] == "" {
		err = base.Stop("the time of the copy is not known")
	}
	return got["copy"], err
}

// rows waits until the replica replays all changes of this moment. Then no confirmed order can be missing.
func (t *trial) rows(ctx context.Context) (map[string]string, error) {
	p, r := t.p.database(), t.r.database()
	at, err := p.Repeat(ctx, "position", positionScript)
	if err != nil {
		return nil, err
	}
	if !position.MatchString(at["position"]) {
		return nil, base.Stop("the position of the primary is not known")
	}
	if err := r.Until(ctx, "position of the primary on the replica", func() (bool, error) {
		got, err := r.Values(ctx, "replay", fmt.Sprintf(replayScript, at["position"]))
		return got["replayed"] == "true", err
	}); err != nil {
		return nil, err
	}
	want, err := p.Repeat(ctx, "rows of the primary", rowsScript)
	if err != nil {
		return nil, err
	}
	got, err := r.Repeat(ctx, "rows of the replica", rowsScript)
	if err != nil {
		return nil, err
	}
	if want["standby"] != "false" || got["standby"] != "true" {
		return nil, base.Stop("the two apps are not one primary and one standby")
	}
	found := map[int64]bool{}
	for _, text := range strings.Fields(got["orders"]) {
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, base.Stop("the orders of the replica are not known")
		}
		found[n] = true
	}
	journal, err := scale.ReadJournal(filepath.Join(t.p.Dir, load.OrdersFile))
	if err != nil {
		return nil, err
	}
	loss := journal.Compare(found, time.Time{})
	if len(loss.Problems) > 0 {
		return nil, base.Stop("ROWS ARE LOST: " + strings.Join(loss.Problems, "; "))
	}
	if want["sum"] == "" || want["sum"] != got["sum"] {
		return nil, base.Stop("the rows of the replica differ from the primary")
	}
	return load.Facts(loss)
}

// caughtUp proves the stream, the status and all rows. Another copy is only correct for a new app.
func (t *trial) caughtUp(ctx context.Context, copied string) (map[string]string, error) {
	if _, err := t.p.stream(ctx); err != nil {
		return nil, err
	}
	facts, err := t.rows(ctx)
	if err != nil {
		return nil, err
	}
	state, err := t.both(ctx, "a current replica", lines{connected, current}, lines{follows, current})
	if err != nil {
		return nil, err
	}
	maps.Copy(facts, state)
	if now, err := t.r.copied(ctx); err != nil {
		return nil, err
	} else if copied != "" && now != copied {
		return nil, base.Stop("the replica made a new copy")
	}
	return facts, nil
}

// leave removes the endpoint of the primary. Both apps continue, and get no message about the cut.
func (t *trial) leave(ctx context.Context) error {
	if err := t.p.Change(ctx, base.EmptyDir, t.p.Time.Change, t.p.args(cut)); err != nil {
		return err
	}
	_, err := t.both(ctx, "the cut", lines{apart}, lines{alone})
	return err
}

// join adds the endpoint again. A different address fails the run, because the replica cannot find it.
func (t *trial) join(ctx context.Context) error {
	if err := t.p.Change(ctx, base.EmptyDir, t.p.Time.Change, t.p.args(join)); err != nil {
		return err
	}
	return t.p.observe(ctx, "")
}

// again restarts one app. A restart can keep the name of the pod, so the start time of PostgreSQL is the proof.
func (t *trial) again(ctx context.Context, a *app) error {
	before, err := a.database().Repeat(ctx, "start time", startScript)
	if err != nil {
		return err
	}
	if err := a.Change(ctx, base.EmptyDir, a.Time.Change, a.args(restart)); err != nil {
		return err
	}
	// The restart can be complete before these orders, so they prove no write during the restart.
	if a != t.p {
		if err := order(ctx, t.l); err != nil {
			return err
		}
	}
	if err := a.Until(ctx, a.Time.Ready, "new start of PostgreSQL", func() (bool, error) {
		if err := a.observe(ctx, ""); err != nil {
			return false, err
		}
		now, err := a.database().Values(ctx, "start time", startScript)
		return now["started"] != "" && now["started"] != before["started"], err
	}); err != nil {
		return err
	}
	return order(ctx, t.l)
}

// exceed writes WAL during a cut until the primary drops the slot at the limit. It starts after the end of the old
// sender. The run does not test the limit before that.
func (t *trial) exceed(ctx context.Context) (map[string]string, error) {
	if err := t.p.Until(ctx, t.p.Time.Ready, "end of the old sender", func() (bool, error) {
		got, err := t.p.database().Values(ctx, "sender", senderScript)
		return got["active"] == "false", err
	}); err != nil {
		return nil, err
	}
	before, err := t.p.codes(ctx, "MP506")
	if err != nil {
		return nil, err
	}
	var written, largest int64
	for dropped := false; !dropped; {
		if _, err := t.p.inside(ctx, t.p.Time.Change, "changes", walScript); err != nil {
			return nil, err
		}
		written += walBytes
		kept, most, err := t.wal(ctx, "the retained WAL")
		if err != nil {
			return nil, err
		}
		largest = max(largest, kept)
		if _, err := t.space(ctx); err != nil {
			return nil, err
		}
		after, err := t.p.codes(ctx, "MP506")
		if err != nil {
			return nil, err
		}
		if dropped = after > before; !dropped && written > 4*most {
			return nil, base.Stop("no MP506 after four times the WAL limit")
		}
	}
	if err := order(ctx, t.l); err != nil {
		return nil, err
	}
	for _, code := range []string{"MP314", "MP507"} { // Both show that the volume is almost full.
		if n, err := t.p.codes(ctx, code); err != nil || n > 0 {
			return nil, base.Stop("the log of the primary has " + code + ", or is not readable")
		}
	}
	return map[string]string{"written_wal_bytes": fmt.Sprint(written), "largest_retained_wal_bytes": fmt.Sprint(largest)}, nil
}

// old proves that a replica behind the limit asks for a new copy, and keeps its old one for reads. rows has the
// answer of rowsScript from before the cut.
func (t *trial) old(ctx context.Context, a *app, copied string, rows map[string]string) error {
	if _, err := a.shows(ctx, "status line for a new copy", lines{running, role, needsCopy}); err != nil {
		return err
	}
	if err := a.waitCode(ctx, "MP527", 0); err != nil {
		return err
	}
	if now, err := a.copied(ctx); err != nil || now != copied {
		return base.Stop("the old replica does not keep its copy")
	}
	got, err := a.database().Repeat(ctx, "rows of the old replica", rowsScript)
	if err != nil {
		return err
	}
	if !maps.Equal(got, rows) {
		return base.Stop("the old replica does not have exactly its old rows")
	}
	return nil
}

// faults does all steps in a fixed order. The ledgers of the primary and of both replicas are open at the end.
func (d driver) faults(ctx context.Context, root string, p, r *app, l *load.Load, key, secret string, s *result) error {
	t := &trial{p: p, r: r, l: l, s: s}
	var copied string
	var before map[string]string
	for _, x := range []struct {
		name string
		do   func() (map[string]string, error)
	}{
		{"first copy", func() (facts map[string]string, err error) {
			if _, err = d.follow(ctx, p, r, l, key, secret, s); err != nil {
				return nil, err
			}
			if facts, err = t.caughtUp(ctx, ""); err == nil {
				copied, err = r.copied(ctx)
			}
			return facts, err
		}},
		{"disconnection shorter than the WAL limit", func() (map[string]string, error) {
			if err := t.leave(ctx); err != nil {
				return nil, err
			}
			if err := order(ctx, l); err != nil {
				return nil, err
			}
			if _, err := p.inside(ctx, p.Time.Change, "changes", walScript); err != nil {
				return nil, err
			}
			return t.both(ctx, "the lag", lines{apart, behind}, lines{alone, unknown})
		}},
		{"catch-up", func() (map[string]string, error) {
			if err := t.join(ctx); err != nil {
				return nil, err
			}
			return t.caughtUp(ctx, copied)
		}},
		{"restart of the replica", func() (map[string]string, error) {
			if err := t.again(ctx, r); err != nil {
				return nil, err
			}
			return t.caughtUp(ctx, copied)
		}},
		{"restart of the primary", func() (map[string]string, error) {
			if err := t.again(ctx, p); err != nil {
				return nil, err
			}
			return t.caughtUp(ctx, copied)
		}},
		{"replica behind the WAL limit", func() (facts map[string]string, err error) {
			if before, err = r.database().Repeat(ctx, "rows before the cut", rowsScript); err != nil {
				return nil, err
			}
			if err := t.leave(ctx); err != nil {
				return nil, err
			}
			wal, err := t.exceed(ctx)
			if err != nil {
				return nil, err
			}
			if err := t.join(ctx); err != nil {
				return nil, err
			}
			if err := t.old(ctx, r, copied, before); err != nil {
				return nil, err
			}
			if facts, err = t.both(ctx, "the lost replica", lines{apart}, lines{needsCopy}); err == nil {
				maps.Copy(facts, wal)
			}
			return facts, err
		}},
		{"new copy in a new app", func() (facts map[string]string, err error) {
			c := r.Book.Config
			err = d.copy(ctx, root, c, s, func(ctx context.Context, n *app) error {
				if _, err := d.follow(ctx, p, n, l, key, secret, s); err != nil {
					return err
				}
				t.r = n
				if facts, err = t.caughtUp(ctx, ""); err != nil {
					return err
				}
				// The old replica must not take the place of the new one.
				if err := t.old(ctx, r, copied, before); err != nil {
					return err
				}
				s.Fresh, s.NewCopy = c.Region, true
				return nil
			})
			return facts, err
		}},
	} {
		if err := p.Step(x.name, x.do); err != nil {
			return err
		}
	}
	return nil
}
