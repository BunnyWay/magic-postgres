package check

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/reference"
	"github.com/BunnyWay/magic-postgres/test/s3"
	"github.com/BunnyWay/magic-postgres/test/writer"
)

// setup starts a reference database with extensions, extra objects, and a
// writer, and returns a target that passes the check.
func setup(t *testing.T) (*reference.Database, *s3.Server, Target) {
	t.Helper()
	docker.Need(t)
	t.Parallel()
	s := reference.NewS3(t)
	d := reference.Start(t, s)
	sql(t, d.DSN(), `create role shop login password 'shop-password'`)
	sql(t, d.DSN(), `create database shop owner shop`)
	sql(t, d.DSN(), `create sequence orders; select nextval('orders') from generate_series(1, 100);
		create unlogged table cache as select 1 as n;
		create table orders_2026 as select n, md5(n::text) as code from generate_series(1, 5000) n;
		create index orders_code on orders_2026 (code);
		create view newest as select max(n) from orders_2026;
		grant select on orders_2026 to shop`)
	if err := PrepareExtensions(t.Context(), d.DSN(), "plpgsql", "hstore", "pg_trgm"); err != nil {
		t.Fatal(err)
	}
	w, err := writer.Start(t.Context(), d.DSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Stop)
	return d, s, Target{
		Admin:    d.DSN(),
		Writer:   w,
		Logins:   map[string]string{"outside": d.DSN()},
		Uploaded: func(file string) bool { return uploaded(s, file) },
		Restore:  func() (string, error) { return reference.Restore(t, s).DSN(), nil },
		Webhook:  NewWebhook(t),
		Owners:   func() (int, error) { return 1, nil },
	}
}

func uploaded(s *s3.Server, file string) bool {
	for key := range s.Objects() {
		if strings.Contains(key, "/archive/") && strings.Contains(key, "/"+file+"-") {
			return true
		}
	}
	return false
}

func sql(t *testing.T, dsn, text string) {
	t.Helper()
	c, err := connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(t.Context())
	if _, err := c.Exec(t.Context(), text); err != nil {
		t.Fatal(err)
	}
}

// expect compares the problems with a list of "part: text" fragments.
func expect(t *testing.T, got []Problem, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("got %d problems, want %d:\n%v", len(got), len(want), got)
		return
	}
	for _, w := range want {
		if !slices.ContainsFunc(got, func(p Problem) bool { return strings.Contains(p.String(), w) }) {
			t.Errorf("no problem %q in:\n%v", w, got)
		}
	}
}

// TestGoodDatabase shows that a database that works passes all parts, also
// after a crash and after a volume loss.
func TestGoodDatabase(t *testing.T) {
	d, s, target := setup(t)
	time.Sleep(time.Second)
	d.Kill()
	d.Restart()
	d.Wait()
	target.Writer.MoveTo(d.DSN())
	time.Sleep(3 * time.Second)

	d.Kill()
	target.Writer.VolumeLost()
	copied := reference.Takeover(t, s)
	target.Admin = copied.DSN()
	target.Logins["outside"] = copied.DSN()
	target.Writer.MoveTo(copied.DSN())
	time.Sleep(time.Second)
	Check(t, target)
}

// TestDamagedDatabase damages one database in many ways, and shows that each
// part finds its damage.
func TestDamagedDatabase(t *testing.T) {
	d, s, target := setup(t)
	time.Sleep(time.Second)
	target.Writer.Stop()

	// The index does not get this row, so index and table are different.
	sql(t, d.DSN(), `set allow_system_table_mods = on;
		update pg_index set indisready = false where indexrelid = 'orders_code'::regclass`)
	sql(t, d.DSN(), `insert into orders_2026 values (0, 'not in the index')`)
	sql(t, d.DSN(), `set allow_system_table_mods = on;
		update pg_index set indisready = true where indexrelid = 'orders_code'::regclass`)
	sql(t, d.DSN(), `delete from `+writer.Table+` where n = 10`)
	sql(t, d.DSN(), `update check_hstore set n = 501 where n = 500`)
	sql(t, d.DSN(), `create extension citext; set allow_system_table_mods = on;
		update pg_extension set extname = 'unknown' where extname = 'citext'`)

	target.Logins["inside"] = strings.Replace(d.DSN(), "reference-password", "wrong", 1)
	target.Owners = func() (int, error) { return 2, nil }
	target.Expected = []string{"backup failed"}
	if _, err := http.Post(strings.Replace(target.Webhook.URL, "host.docker.internal", "localhost", 1),
		"application/json", strings.NewReader(`{"event": "restore started"}`)); err != nil {
		t.Fatal(err)
	}
	// S3 does not answer: no upload, and no restore.
	s.SetFaults(s3.Outage())
	target.uploadLimit = 3 * time.Second
	target.Restore = func() (string, error) { return "", errors.New("no backup") }

	expect(t, Run(t.Context(), target),
		"login: inside",
		"confirmed rows: 1 rows were confirmed, but are missing",
		"tables and indexes: postgres: orders_code has 1 damages",
		"extensions: hstore gives a wrong answer",
		"extensions: unknown has no question",
		"upload: a new row is not in S3",
		"restore: no backup",
		"one owner: 2 instances",
		`alerts: "backup failed" did not arrive`,
		`alerts: "restore started" arrived`,
	)
}

// TestDifferentCopy shows that the check finds each difference between the
// database and its restored copy.
func TestDifferentCopy(t *testing.T) {
	_, s, target := setup(t)
	target.Restore = func() (string, error) {
		dsn := reference.Restore(t, s).DSN()
		sql(t, dsn, `update orders_2026 set code = 'x' where n = 7`)
		sql(t, dsn, `select setval('orders', 50)`)
		sql(t, dsn, `alter role shop password 'other'`)
		sql(t, dsn, `create or replace function check_plpgsql(n int) returns int language plpgsql as 'begin return 42; end'`)
		sql(t, strings.TrimSuffix(dsn, "postgres")+"shop", `create table extra ()`)
		return dsn, nil
	}
	var text []string
	for _, p := range Run(t.Context(), target) {
		if p.Part != Restored {
			t.Errorf("unexpected: %s", p)
		}
		text = append(text, p.Text)
	}
	all := strings.Join(text, "\n")
	for _, want := range []string{
		"postgres.public.orders_2026 is different",
		"sequence postgres.orders goes back",
		"pg_authid is different",
		"postgres.pg_proc is different",
		"shop.public.extra exists only in the restored copy",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("no problem %q in:\n%s", want, all)
		}
	}
}

// TestMissingPart shows that a part cannot disappear without a reason.
func TestMissingPart(t *testing.T) {
	_, _, target := setup(t)
	target.Uploaded, target.Restore, target.Owners = nil, nil, nil
	target.Without = map[Part]string{Owner: "the reference has no owner", Alerts: "wrong: it has a webhook"}
	expect(t, Run(t.Context(), target),
		"upload: not checked",
		"restore: not checked",
		"alerts: the target has this part",
	)
}
