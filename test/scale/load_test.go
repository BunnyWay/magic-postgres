package scale

import (
	"bytes"
	"compress/flate"
	"context"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/reference"
)

func database(t *testing.T) *reference.Database {
	t.Helper()
	docker.Need(t)
	t.Parallel()
	return reference.Start(t, reference.NewS3(t))
}

func connect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	c, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}

func load(t *testing.T, dsn string, l Layout, workers int) Manifest {
	t.Helper()
	m, err := Load(t.Context(), dsn, l, workers, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func problems(t *testing.T, dsn string, m Manifest) []string {
	t.Helper()
	r, err := Verify(t.Context(), dsn, m, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r.Problems
}

// firstChunk is the data of the seed "magic". If it changes, LayoutVersion must
// change too: old manifests are then useless.
var firstChunk = []Digest{
	{Chunk: 0, Table: "documents", Rows: 17000, Sum: "-1053422430260787998940"},
	{Chunk: 0, Table: "files", Rows: 300, Sum: "11282263200183091752"},
	{Chunk: 0, Table: "events", Rows: 16500, Sum: "-273631121232563357316"},
}

// TestLoad checks size, content, and repeatability.
func TestLoad(t *testing.T) {
	d := database(t)
	l := Layout{Version: LayoutVersion, Seed: "magic", Chunks: 3}
	m := load(t, d.DSN(), l, 2)
	if !reflect.DeepEqual(m.Digests[:3], firstChunk) {
		t.Errorf("the data of the first chunk changed: %+v", m.Digests[:3])
	}
	if len(m.Digests) != 9 || m.Server.SystemID == "" || m.Server.Timeline != 1 {
		t.Errorf("manifest %+v", m)
	}
	if got := problems(t, d.DSN(), m); len(got) != 0 {
		t.Errorf("problems: %q", got)
	}

	c := connect(t, d.DSN())
	if ratio := float64(m.Data) / float64(l.Size()); ratio < 0.97 || ratio > 1.03 {
		t.Errorf("the size is %v, and the layout says %v", m.Data, l.Size())
	}
	// The size is a measurement, and the orders do not count.
	if _, err := c.Exec(t.Context(), "insert into magic_scale.orders select -n, 0, 0, repeat('x', 500) from generate_series(1, 20000) n"); err != nil {
		t.Fatal(err)
	}
	if u, err := Measure(t.Context(), d.DSN()); err != nil || u.Size-u.Data < 10e6 || u.Data > m.Data+1e6 || u.Data < m.Data-1e6 || u.WAL < m.Data {
		t.Errorf("%+v, %v", u, err)
	}
	for _, table := range []string{"documents", "files"} {
		var body []byte
		if err := c.QueryRow(t.Context(), "select string_agg(body, ''::bytea) from (select body from magic_scale."+table+" limit 100)").Scan(&body); err != nil {
			t.Fatal(err)
		}
		var small bytes.Buffer
		w, _ := flate.NewWriter(&small, flate.BestCompression)
		w.Write(body)
		w.Close()
		if small.Len() < len(body)*98/100 {
			t.Errorf("%s: %d bytes compress to %d", table, len(body), small.Len())
		}
	}

	again := load(t, d.DSN(), l, 1)
	again.Data = m.Data
	if !reflect.DeepEqual(again, m) {
		t.Error("a second load of the same data changes the manifest")
	}
	l.Seed = "other"
	if _, err := Load(t.Context(), d.DSN(), l, 1, nil); err == nil || !strings.Contains(err.Error(), "different data") {
		t.Errorf("a different seed on the same database: %v", err)
	}
}

// TestResume stops a load, breaks the connections of the next one, and gets the
// same data as a load without a problem.
func TestResume(t *testing.T) {
	d := database(t)
	l := Layout{Version: LayoutVersion, Seed: "magic", Chunks: 4}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := Load(ctx, d.DSN(), l, 1, func(done, all int) { cancel() }); err == nil {
		t.Fatal("a stopped load returns no error")
	}
	c := connect(t, d.DSN())
	var before int
	if err := c.QueryRow(t.Context(), "select count(distinct chunk) from magic_scale.chunks").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before < 1 || before >= l.Chunks {
		t.Fatalf("%d chunks after the stop", before)
	}

	var steps, killed atomic.Int32
	m, err := Load(t.Context(), d.DSN(), l, 1, func(done, all int) {
		if steps.Add(1) == 1 {
			var n int32
			c.QueryRow(t.Context(), `select count(pg_terminate_backend(pid)) from pg_stat_activity
				where backend_type = 'client backend' and pid <> pg_backend_pid()`).Scan(&n)
			killed.Store(n)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if killed.Load() == 0 {
		t.Error("the test broke no connection")
	}
	if got := int(steps.Load()); got != l.Chunks-before {
		t.Errorf("the second load wrote %d chunks, and %d were missing", got, l.Chunks-before)
	}
	if !reflect.DeepEqual(m.Digests[:3], firstChunk) {
		t.Errorf("first chunk %+v", m.Digests[:3])
	}
	if got := problems(t, d.DSN(), m); len(got) != 0 {
		t.Errorf("problems: %q", got)
	}
}

// TestDamage shows that the verification finds each kind of damage.
func TestDamage(t *testing.T) {
	d := database(t)
	m := load(t, d.DSN(), Layout{Version: LayoutVersion, Seed: "magic", Chunks: 2}, 2)
	c := connect(t, d.DSN())
	for sql, want := range map[string]string{
		"delete from magic_scale.documents where id = 20000":                                                "chunk 1 of documents",
		"update magic_scale.documents set body = set_byte(body, 500, get_byte(body, 500) # 1) where id = 5": "chunk 0 of documents",
		"update magic_scale.files set body = set_byte(body, 31999, get_byte(body, 31999) # 1) where id = 9": "chunk 0 of files",
		"update magic_scale.events set amount = amount + 1 where id = 16501":                                "chunk 1 of events",
		"insert into magic_scale.events values (0, 1, 1, 'extra')":                                          "events has 1 unknown rows",
		"drop table magic_scale.files":                                                                      "files",
	} {
		tx, err := c.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
		// The check of the open transaction sees the damage, and a rollback
		// repairs it.
		got, err := verifyData(t.Context(), &session{conn: c}, m, nil)
		if err != nil {
			got = append(got, err.Error())
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !strings.Contains(got[0], want) {
			t.Errorf("%s: got %q", sql, got)
		}
	}
	if got := problems(t, d.DSN(), m); len(got) != 0 {
		t.Errorf("problems after the rollbacks: %q", got)
	}

	// The source is not a restored copy, even if its data is correct.
	source, err := Verify(t.Context(), d.DSN(), m, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Verify(t.Context(), d.DSN(), m, &source, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Problems, "\n"); !strings.Contains(got, "not a restored copy") {
		t.Errorf("the source passes as a restored copy: %q", got)
	}
	m.Server.SystemID = "1"
	if got := strings.Join(problems(t, d.DSN(), m), "\n"); !strings.Contains(got, "different database") {
		t.Errorf("a different database passes: %q", got)
	}

	// The index loses a row, and the table keeps it.
	exec := func(sql string) {
		if _, err := c.Exec(t.Context(), "set allow_system_table_mods = on; "+sql); err != nil {
			t.Fatal(err)
		}
	}
	m.Server.SystemID = r.Server.SystemID
	exec(`update pg_index set indisready = false where indexrelid = 'magic_scale.events_code'::regclass`)
	exec(`update magic_scale.events set amount = amount where id = 1`)
	exec(`update pg_index set indisready = true where indexrelid = 'magic_scale.events_code'::regclass`)
	if got := strings.Join(problems(t, d.DSN(), m), "\n"); !strings.Contains(got, "events_code") {
		t.Errorf("a damaged index passes: %q", got)
	}
}

// TestForeignData shows that a load never touches a database in use.
func TestForeignData(t *testing.T) {
	d := database(t)
	c := connect(t, d.DSN())
	l := Layout{Version: LayoutVersion, Seed: "magic", Chunks: 1}
	for _, step := range []struct{ create, drop, want string }{
		{"create table customers (id int)", "drop table customers", "public.customers"},
		{"create database shop", "drop database shop", "shop"},
	} {
		if _, err := c.Exec(t.Context(), step.create); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(t.Context(), d.DSN(), l, 1, nil); err == nil || !strings.Contains(err.Error(), step.want) {
			t.Errorf("%s: %v", step.create, err)
		}
		if _, err := c.Exec(t.Context(), step.drop); err != nil {
			t.Fatal(err)
		}
	}
	var exists bool
	if err := c.QueryRow(t.Context(), "select to_regnamespace('magic_scale') is not null").Scan(&exists); err != nil || exists {
		t.Errorf("a refused load left something behind (%v)", err)
	}
}
