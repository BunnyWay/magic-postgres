// Package restore tests the parts of the restore with the real pgBackRest and
// the real Postgres. The S3 stand-in is the only part that is not real.
//
// It does not test the image, because the image cannot restore yet.
package restore

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/test/check"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// schema has one object of each kind that customers use most.
const schema = `
	create role shop login password 'shop-password';
	create type state as enum ('open', 'paid');
	create table customers (id int primary key, name text not null unique);
	create sequence numbers;
	create table orders (id int primary key default nextval('numbers'), customer int not null references customers, state state not null default 'open', note text, total numeric(10, 2) check (total >= 0));
	create index orders_note on orders (note);
	create view paid as select * from orders where state = 'paid';
	create function total(c int) returns numeric language sql as 'select sum(total) from orders where customer = c';
	create function stamp() returns trigger language plpgsql as 'begin new.note := new.note || ''!''; return new; end';
	create trigger stamp before insert on orders for each row execute function stamp();
	create materialized view sums as select customer, sum(total) from orders group by customer;
	alter table orders enable row level security;
	create policy own on orders to shop using (customer = 1);
	grant select on paid to shop;
	insert into customers select n, 'customer ' || n from generate_series(1, 1000) n;`

// fill writes some megabytes of changes in many transactions.
func fill(d *server, times int) {
	d.t.Helper()
	for range times {
		d.sql(`insert into orders (customer, note, total) select n, repeat(md5(random()::text), 20), n from generate_series(1, 1000) n`)
	}
}

const (
	// sum depends on each row.
	sum = "select count(*) || ' ' || coalesce(sum(hashtextextended(o::text, 0)::numeric), 0) from orders o"
	now = "select clock_timestamp() at time zone 'UTC'"
)

func moment(t *testing.T, text string) time.Time {
	t.Helper()
	at, err := time.Parse("2006-01-02 15:04:05.999999", text)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func TestRestore(t *testing.T) {
	t.Parallel()
	d := source(t, newS3(t))
	if got := d.sql("select 1"); got != "1" {
		t.Fatal(got)
	}
	if got, _ := d.Exec("pgbackrest", "version"); got != version {
		t.Fatalf("the reference image has %s, and the adapters know %s", got, version)
	}
	d.sql(schema)
	fill(d, 2)
	d.tool("backup", "--type=full")
	fill(d, 25)
	// The transaction waits in the backup and in the changes.
	d.sql("begin; insert into customers values (5000, 'prepared'); prepare transaction 'later'")
	before := d.sql(sum)
	time.Sleep(20 * time.Millisecond)
	mark := moment(t, d.sql(now))
	time.Sleep(20 * time.Millisecond)
	d.sql("delete from orders where id % 2 = 0")
	d.sql("drop view paid")
	fill(d, 2)
	d.uploaded()
	last := d.sql(sum)
	end := moment(t, d.sql(now))
	frozen := clone(t, d.s3)

	t.Run("newest", func(t *testing.T) {
		t.Parallel()
		var r report
		check.Check(t, check.Target{Admin: d.dsn(), Logins: map[string]string{"outside": d.dsn()},
			Uploaded: func(file string) bool { return inS3(d.s3, file) },
			Restore: func() (string, error) {
				// The source still works, and nobody may write to the own place
				// during a restore. So this is a copy of S3.
				s := clone(t, d.s3)
				to := target(t, s, readKey)
				content := s.Objects()
				if r = to.restore(setup{}); r.Error != "" {
					return "", fmt.Errorf("%s (%s)\n%s", r.Error, r.Cause, r.Log)
				}
				for key, tag := range content {
					if s.Objects()[key] != tag {
						t.Errorf("the restore changed %s", key)
					}
				}
				to.serve("-c", "max_prepared_transactions=5")
				if got := to.sql("select gid from pg_prepared_xacts"); got != "later" {
					t.Errorf("prepared transactions: %q", got)
				}
				return to.dsn(), nil
			},
			Without: map[check.Part]string{check.Rows: "no writer", check.Owner: "no owner", check.Alerts: "no alerts"},
		})
		good(t, r)
		p, e := r.Result.Plan, r.Evidence
		// Each change file must be in the log, from the first to the last, with
		// no file missing.
		first, end := number(t, p.First), number(t, p.End)
		if end-first < 20 {
			t.Errorf("only %d change files, so this test proves little", end-first+1)
		}
		seen := map[int64]bool{}
		for _, f := range r.Files {
			seen[number(t, f)] = true
		}
		for n := first; n <= end; n++ {
			if !seen[n] {
				t.Errorf("the log does not have the change file %d", n)
			}
		}
		if number(t, e.LastFile) != end || !e.ReadAll || e.Timeline != 2 || e.TargetTimeline != "current" || !e.TargetTime.IsZero() || !e.CleanStop {
			t.Errorf("%+v\n%+v", p, e)
		}
		if !strings.Contains(r.Log, fmt.Sprintf("PROGRESS replay %d/%d", end-first+1, end-first+1)) && !strings.Contains(r.Log, "PROGRESS replay") {
			t.Error("no progress")
		}
		if n := strings.Count(r.Log, "FATAL:"); n > 3 {
			t.Errorf("the program asks too often: %d lines in the log", n)
		}
		t.Logf("%d change files in %.1f s", len(r.Files), r.Seconds)
	})

	t.Run("moment", func(t *testing.T) {
		t.Parallel()
		to := target(t, frozen, readKey)
		r := to.restore(setup{Request: restore.Request{Target: mark}})
		good(t, r)
		if e := r.Evidence; !e.TargetTime.Equal(mark) || !e.StoppedBefore.After(mark) || !e.LastCommit.Before(mark) || e.LastCommit.IsZero() || e.Timeline != 2 {
			t.Errorf("%+v", e)
		}
		to.serve("-c", "max_prepared_transactions=5")
		if got := to.sql(sum); got != before {
			t.Errorf("the database has %s, and had %s at the moment", got, before)
		}
		if got := to.sql("select count(*) from paid"); got != "0" {
			t.Errorf("the view: %s", got)
		}
	})

	t.Run("copy to a new place", func(t *testing.T) {
		t.Parallel()
		to := target(t, frozen, readKey)
		copied := restore.Place{Endpoint: shop.Endpoint, Bucket: zone, Name: "copy"}
		r := to.restore(setup{Own: copied, OwnConfig: "/etc/copy.conf", Source: shop, SourceConfig: configFile,
			Request: restore.Request{Source: &shop, Target: mark}})
		good(t, r)
		if s := r.Result.Status; !s.Held || s.Copy == "" {
			t.Errorf("%+v", s)
		}
		to.serve("-c", "max_prepared_transactions=5")
		if got := to.sql(sum); got != before {
			t.Errorf("the copy has %s, want %s", got, before)
		}
	})

	t.Run("moment not reached", func(t *testing.T) {
		t.Parallel()
		r := target(t, frozen, readKey).restore(setup{Request: restore.Request{Target: end}})
		refused(t, r, restore.ReasonTooNew)
		if !strings.Contains(r.Log, "recovery ended before configured recovery target was reached") {
			t.Error("Postgres did not decide this")
		}
	})

	t.Run("S3 stops in the download", func(t *testing.T) {
		t.Parallel()
		s := clone(t, frozen)
		to := target(t, s, readKey)
		var hits atomic.Int32
		s.SetFaults(s3.Fault{Cut: true, Match: func(r *http.Request) bool {
			return strings.Contains(r.URL.Path, "/bundle/") && hits.Add(1) > 0
		}})
		wait := to.begin(setup{})
		r := wait()
		refused(t, r, restore.ReasonTool)
		if s.Affected() == 0 {
			t.Error("no request failed, so this test proves nothing")
		}
		// The next start begins again, in the same volume.
		s.SetFaults()
		good(t, to.restore(setup{}))
		to.serve("-c", "max_prepared_transactions=5")
		if got := to.sql(sum); got != last {
			t.Errorf("the database has %s, want %s", got, last)
		}
	})

	// changes selects the change files after the first n.
	changes := func(n int32) func(*http.Request) bool {
		var hits atomic.Int32
		return func(r *http.Request) bool {
			return hits.Load() >= n || r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/0000000100000000/") && hits.Add(1) >= n
		}
	}

	t.Run("S3 stops for some seconds in the replay", func(t *testing.T) {
		t.Parallel()
		s := clone(t, frozen)
		to := target(t, s, readKey)
		after, began := changes(8), atomic.Int64{}
		s.SetFaults(s3.Fault{Cut: true, Match: func(r *http.Request) bool {
			if !after(r) {
				return false
			}
			began.CompareAndSwap(0, time.Now().UnixNano())
			return time.Since(time.Unix(0, began.Load())) < 8*time.Second
		}})
		r := to.restore(setup{Patience: time.Minute})
		good(t, r)
		if s.Affected() == 0 || r.Seconds < 8 {
			t.Errorf("%d requests failed, and the replay took %.1f s, so this test proves nothing", s.Affected(), r.Seconds)
		}
		to.serve("-c", "max_prepared_transactions=5")
		if got := to.sql(sum); got != last {
			t.Errorf("the database has %s, want %s", got, last)
		}
	})

	t.Run("S3 stops in the replay", func(t *testing.T) {
		t.Parallel()
		s := clone(t, frozen)
		to := target(t, s, readKey)
		s.SetFaults(s3.Fault{Cut: true, Match: changes(8)})
		r := to.restore(setup{Patience: time.Second})
		refused(t, r, restore.ReasonReplay)
		if strings.Contains(r.Log, "archive recovery complete") {
			t.Error("Postgres opened the database without the rest of the changes")
		}
		s.SetFaults()
		good(t, to.restore(setup{}))
		to.serve("-c", "max_prepared_transactions=5")
		if got := to.sql(sum); got != last {
			t.Errorf("the database has %s, want %s", got, last)
		}
	})

	t.Run("damaged change file", func(t *testing.T) {
		t.Parallel()
		s := clone(t, frozen)
		key, content := middle(t, s)
		s.Write(key, damage(content))
		refused(t, target(t, s, readKey).restore(setup{Patience: time.Second}), restore.ReasonReplay)
	})

	t.Run("change file damaged before the upload", func(t *testing.T) {
		t.Parallel()
		// The checksum in the name is correct, so only Postgres can see it.
		s := clone(t, frozen)
		cut(t, s, true)
		r := target(t, s, readKey).restore(setup{Patience: time.Second})
		refused(t, r, restore.ReasonEvidence)
	})

	t.Run("the last change file ends inside a record", func(t *testing.T) {
		t.Parallel()
		// The same file as above, without the damage.
		s := clone(t, frozen)
		cut(t, s, false)
		to := target(t, s, readKey)
		r := to.restore(setup{})
		good(t, r)
		if r.Evidence.LastFile != r.Result.Plan.End {
			t.Errorf("%+v\n%+v", r.Result.Plan, r.Evidence)
		}
		to.serve("-c", "max_prepared_transactions=5")
		if got := to.sql("select count(*) from orders"); got == "0" {
			t.Error("no rows")
		}
	})

	t.Run("the container stops in the replay", func(t *testing.T) {
		t.Parallel()
		s := clone(t, frozen)
		to := target(t, s, readKey)
		s.SetFaults(s3.Fault{Delay: time.Second, Match: changes(8)})
		wait := to.begin(setup{Patience: time.Minute})
		for deadline := time.Now().Add(40 * time.Second); s.Affected() == 0; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("no replay")
			}
		}
		if _, err := to.ExecRoot("pkill", "-TERM", "harness"); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		refused(t, wait(), "")
		if d := time.Since(began); d > 8*time.Second {
			t.Errorf("the stop takes %v", d)
		}
	})

	t.Run("why the image has its own fetch command", func(t *testing.T) {
		t.Parallel()
		s := clone(t, frozen)
		to := target(t, s, readKey)
		// S3 refuses the key now. The tool does not try again after this, so the
		// test is short. An outage gives the same exit code.
		s.SetFaults(s3.Fault{Status: http.StatusForbidden, Match: changes(8)})
		// These are only the two tools, without our program.
		out, err := to.ExecRoot("bash", "-c", `install -d -o postgres -g postgres -m 700 /x; cd /
			gosu postgres pgbackrest --stanza=main --pg1-path=/x --type=default --target-timeline=1 restore || exit 9
			gosu postgres timeout 60 postgres -D /x -c listen_addresses= -c hot_standby=off -c archive_mode=off -c max_prepared_transactions=5 > /x.log 2>&1 &
			for i in $(seq 500); do grep -m1 "ready to accept connections" /x.log && break; sleep .1; done
			grep -c "restored log file" /x.log; pkill -INT -o -x postgres; wait`)
		if err != nil || !strings.Contains(out, "ready to accept connections") {
			t.Errorf("Postgres does not open an incomplete database now. Is the own command still necessary? %v %s", err, out)
		}
	})
}

func number(t *testing.T, file string) int64 {
	t.Helper()
	high, err1 := strconv.ParseInt(file[8:16], 16, 64)
	low, err2 := strconv.ParseInt(file[16:], 16, 64)
	if err1 != nil || err2 != nil {
		t.Fatal(file)
	}
	return high<<12 | low
}
