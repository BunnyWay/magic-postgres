// Package collation tests the collation check with real volumes of the official
// images. The server that reads them has no network port.
package collation

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/collation"
	"github.com/BunnyWay/magic-postgres/test/docker"
)

const (
	alpine   = "postgres:19-alpine"
	bookworm = "postgres:19-bookworm"
	// trixie is the base of our image, so it has the same sort rules.
	trixie = "postgres:19-trixie"
)

func TestBaseImage(t *testing.T) {
	file, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(file), "\nFROM "+trixie+"\n") {
		t.Errorf("our image does not start from %s any more, so these tests prove nothing about it", trixie)
	}
}

var probe = sync.OnceValues(func() ([]byte, error) {
	folder, err := os.MkdirTemp("", "probe-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(folder)
	path := filepath.Join(folder, "probe")
	build := exec.Command("go", "build", "-ldflags=-s -w", "-o", path, "./probe")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if out, err := build.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%w\n%s", err, out)
	}
	return os.ReadFile(path)
})

type database struct {
	*docker.Container
	t *testing.T
}

// start runs an official image. A closed server has no network port.
func start(t *testing.T, image, volume, initdb string, closed bool) database {
	t.Helper()
	o := docker.Options{Image: image, Volumes: map[string]string{volume: "/var/lib/postgresql"},
		Env: map[string]string{"POSTGRES_PASSWORD": "test", "POSTGRES_INITDB_ARGS": initdb}}
	host := "127.0.0.1"
	if closed {
		program, err := probe()
		if err != nil {
			t.Fatal(err)
		}
		o.Args = []string{"postgres", "-c", "listen_addresses="}
		o.Files = map[string][]byte{"/probe": program}
		host = "/var/run/postgresql"
	}
	d := database{docker.Start(t, o), t}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		// During the creation, the official image has no network port.
		out, err := d.Exec("psql", "-h", host, "-U", "postgres", "-Atc", "select 1")
		if err == nil {
			break
		}
		if d.Stopped() || time.Now().After(deadline) {
			t.Fatalf("%s does not start: %v %s", image, err, out)
		}
	}
	if closed {
		if _, err := d.ExecRoot("chmod", "755", "/probe"); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// move creates a volume with one image, and opens it with our base.
func move(t *testing.T, from, initdb string, seed func(database)) database {
	t.Helper()
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	old := start(t, from, volume, initdb, false)
	seed(old)
	old.Stop()
	return start(t, trixie, volume, "", true)
}

func (d database) try(name, sql string) (string, error) {
	return d.Exec("psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", name, "-Atqc", sql)
}

func (d database) sql(name, sql string) string {
	d.t.Helper()
	out, err := d.try(name, sql)
	if err != nil {
		d.t.Fatalf("%s: %v", sql, err)
	}
	return out
}

func (d database) decide() (decision collation.Decision) {
	d.t.Helper()
	out, err := d.Exec("/probe")
	if err == nil {
		err = json.Unmarshal([]byte(out), &decision)
	}
	if err != nil {
		d.t.Fatal(err)
	}
	return decision
}

func (d database) open() collation.Decision {
	d.t.Helper()
	decision := d.decide()
	if decision.Verdict != collation.Open {
		d.t.Fatalf("a false refusal: %+v %+v", decision.Affected, decision.Unproven)
	}
	return decision
}

// damaged lists the btree indexes with the wrong order or without some rows.
func (d database) damaged(name string) []string {
	d.t.Helper()
	out := d.sql(name, `create extension if not exists amcheck;
		create function pg_temp.damaged() returns setof text language plpgsql as $$
		declare i record;
		begin
			for i in select c.oid, concat(c.relnamespace::regnamespace, '.', quote_ident(c.relname)) as name
				from pg_class c join pg_am a on a.oid = c.relam
				where a.amname = 'btree' and c.relkind = 'i' and c.oid >= 16384 order by 2
			loop
				begin
					perform bt_index_check(i.oid, true);
				exception when index_corrupted or data_corrupted then
					return next i.name;
				end;
			end loop;
		end $$;
		select pg_temp.damaged()`)
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// found counts the rows with the name B, with the index and without it.
func (d database) found() string {
	d.t.Helper()
	const count = "select count(*) from customers where name = 'B'"
	return d.sql("postgres", "set enable_seqscan = off; "+count) + " " +
		d.sql("postgres", "set enable_indexscan = off; set enable_indexonlyscan = off; set enable_bitmapscan = off; "+count)
}

const words = `unnest(array['a', 'B', 'b', 'A', 'z', 'ä', 'Z', 'a b', 'ab', 'a-c']) word`

const customers = `create table customers (id int generated always as identity primary key, name text, status text);
	insert into customers (name, status) select word, 'active' from ` + words + `;`

const textIndex = customers + `create index by_name on customers (name);`

// uses are the affected objects of each collation.
func uses(decision collation.Decision) map[string][]string {
	all := map[string][]string{}
	for _, a := range decision.Affected {
		name := a.Database + " " + string(a.State) + " " + a.Name
		for _, o := range a.Objects {
			all[name] = append(all[name], o.Name)
		}
	}
	return all
}

func TestAlpine(t *testing.T) {
	d := move(t, alpine, "", func(d database) {
		d.sql("postgres", "create extension citext; create extension pg_trgm")
		d.sql("postgres", textIndex+`
			create collation own (provider = libc, locale = 'en_US.utf8');
			create type pair as (word text, number int);
			create type span as range (subtype = text);
			create schema "Old Shop";
			create table more (id int, name text, code text collate "C", swedish text collate "sv-x-icu", own text collate own,
				document jsonb, pair pair, span span, list text[], any_case citext collate "C");
			insert into more select 1, word, word, word, word, to_jsonb(word), row(word, 1)::pair, span(word, null), array[word], word from `+words+`;

			create index bad_case on more (any_case);
			create index bad_document on more (document);
			create index bad_length on more (length(lower(name)));
			create index bad_list on more using gin (list);
			create index bad_own on more (own);
			create index bad_pair on more (pair);
			create index bad_span on more (span);
			create index bad_swedish on more (swedish);
			create index bad_words on more using gin (code gin_trgm_ops);
			create index bad_where on more (id) where name > 'm';
			create table "Old Shop"."T" (name text);
			create index "Bad One" on "Old Shop"."T" (name);

			create index good_code on more (code);
			create index good_document on more using gin (document);
			create index good_equal on more (id) where name = 'a';
			create index good_in on more (id) where name in ('a', 'b');
			create index good_include on more (id) include (name);
			create index good_null on more (id) where name is not null;`)
	})
	const versions = `select md5((select string_agg(d::text, ',' order by oid) from pg_database d) || (select string_agg(c::text, ',' order by oid) from pg_collation c))`
	before := d.sql("postgres", versions)

	// The danger is real, and Postgres says nothing.
	if d.found() != "0 1" {
		t.Errorf("the index and the table find %s rows, and this test needs damage", d.found())
	}
	if logs := d.Logs(); strings.Contains(logs, "collation version mismatch") {
		t.Error("Postgres has a warning now, so the reason for this check changed")
	}

	first := d.decide()
	if first.Verdict != collation.Refuse || len(first.Unproven) != 0 {
		t.Fatalf("%q %+v", first.Verdict, first.Unproven)
	}
	want := map[string][]string{
		"postgres missing ":                      {`"Old Shop"."Bad One"`, "public.bad_case", "public.bad_document", "public.bad_length", "public.bad_list", "public.bad_pair", "public.bad_span", "public.bad_where", "public.bad_words", "public.by_name"},
		"postgres missing public.own":            {"public.bad_own"},
		`postgres changed pg_catalog."sv-x-icu"`: {"public.bad_swedish"},
	}
	if got := uses(first); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("affected\n%v, want\n%v", got, want)
	}
	// Each index that is really damaged is in the list.
	reported := slices.Concat(slices.Collect(maps.Values(uses(first)))...)
	damaged := d.damaged("postgres")
	for _, index := range damaged {
		if !slices.Contains(reported, index) {
			t.Errorf("%s is damaged, and the check does not see it", index)
		}
	}
	for _, index := range []string{"public.bad_document", "public.bad_own", "public.bad_pair", "public.bad_span", "public.bad_where", "public.by_name"} {
		if !slices.Contains(damaged, index) {
			t.Errorf("%s is not damaged, so it does not prove the rule", index)
		}
	}

	// Nobody can connect from outside while the check runs, and it wrote nothing.
	if address, err := d.Address(); err != nil || connects(address) {
		t.Errorf("a client can connect: %s, %v", address, err)
	}
	if out := d.sql("postgres", "show listen_addresses"); out != "" {
		t.Errorf("Postgres listens on %q", out)
	}
	if d.sql("postgres", versions) != before {
		t.Error("the check changed a version")
	}

	// REINDEX repairs the data, but not the evidence. Postgres cannot refresh a
	// version that it never recorded.
	d.sql("postgres", "reindex database postgres")
	if d.found() != "1 1" || d.damaged("postgres") != nil {
		t.Errorf("after REINDEX: %s rows, damaged %v", d.found(), d.damaged("postgres"))
	}
	if d.decide().Verdict != collation.Refuse {
		t.Error("the check opens without a recorded version")
	}
	for _, refresh := range []string{"alter database postgres refresh collation version", "alter collation own refresh version"} {
		if _, err := d.try("postgres", refresh); err == nil || !strings.Contains(err.Error(), "invalid collation version change") {
			t.Errorf("%s: %v", refresh, err)
		}
	}
}

func connects(address string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, "postgres://postgres:test@"+address+"/postgres?sslmode=disable")
	if err != nil {
		return false
	}
	c.Close(ctx)
	return true
}

// Without an index, nothing is damaged. But Postgres cannot record the version,
// so the next start could not separate a new and correct index from an old one.
func TestAlpineWithoutTextIndex(t *testing.T) {
	d := move(t, alpine, "", func(d database) {
		d.sql("postgres", customers+`create index active on customers (id) where status = 'active';`)
	})
	decision := d.decide()
	var defaults []string
	for _, a := range decision.Affected {
		if a.OID == collation.DefaultOID && a.State == collation.Missing && len(a.Objects) == 0 {
			defaults = append(defaults, a.Database)
		}
	}
	if decision.Verdict != collation.Refuse || !slices.Equal(defaults, []string{"postgres", "template1"}) {
		t.Errorf("%q %+v", decision.Verdict, decision.Affected)
	}
	d.sql("postgres", "create index by_name on customers (name)")
	if damaged := d.damaged("postgres"); damaged != nil {
		t.Errorf("damaged: %v", damaged)
	}
	if got := uses(d.decide())["postgres missing "]; !slices.Equal(got, []string{"public.by_name"}) {
		t.Errorf("the check knows now which system built an index, so it can open this database: %v", got)
	}
}

// The locale C.UTF-8 sorts by character code, and Postgres records no version.
// But each system has its own list of capital letters.
func TestLetters(t *testing.T) {
	const seed = `create table customers (name text);
		insert into customers values ('Ⓐ'), ('b'), ('ⓑ'), ('B');
		create index small on customers (lower(name));`
	const found = `set enable_seqscan = off; select count(*) from customers where lower(name) = lower('Ⓐ')`
	for _, c := range []struct {
		name, image, rows string
		want              collation.Verdict
	}{
		{"Alpine", alpine, "0", collation.Refuse},
		{"Debian 12", bookworm, "1", collation.Refuse},
		{"Debian 13", trixie, "1", collation.Open},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := move(t, c.image, "--locale=C.UTF-8", func(d database) { d.sql("postgres", seed) })
			if got := d.sql("postgres", found); got != c.rows {
				t.Errorf("the index finds %s rows, want %s", got, c.rows)
			}
			if decision := d.decide(); decision.Verdict != c.want {
				t.Errorf("%q %+v", decision.Verdict, decision.Affected)
			}
		})
	}
}

// A volume with rules that cannot change, or that did not change, opens.
func TestNoFalseRefusal(t *testing.T) {
	for _, c := range []struct {
		name, image, initdb string
		pending             bool
	}{
		{name: "Debian", image: trixie},
		{name: "Debian builtin", image: trixie, initdb: "--locale-provider=builtin --builtin-locale=C.UTF-8"},
		{name: "Debian C with English letters", image: trixie, initdb: "--lc-collate=C"},
		// The ICU collations of each Alpine database are different, and unused.
		{name: "Alpine builtin", image: alpine, initdb: "--locale-provider=builtin --builtin-locale=C.UTF-8", pending: true},
		{name: "Alpine C", image: alpine, initdb: "--locale=C", pending: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := move(t, c.image, c.initdb, func(d database) {
				// The trigger fails for the check, if the check lets it run.
				d.sql("postgres", textIndex+`
					create function stop() returns event_trigger language plpgsql as $$ begin
						if current_setting('default_transaction_read_only') = 'on' then raise exception 'the trigger ran'; end if;
					end $$;
					create event trigger stop on login execute function stop();`)
			})
			decision := d.open()
			if (len(decision.Pending) > 0) != c.pending {
				t.Errorf("%d pending", len(decision.Pending))
			}
			for _, s := range decision.Pending {
				if s.Provider != collation.ICU {
					t.Errorf("pending: %+v", s)
				}
			}
			if damaged := d.damaged("postgres"); damaged != nil || d.found() != "1 1" {
				t.Errorf("damaged %v, rows %s", damaged, d.found())
			}
		})
	}
}

// Here Postgres recorded a version, so its own commands can make the check open
// the database. But they do not repair everything, so the image does not run
// them: a stored value keeps the old rules, and the check does not see it.
func TestOlderDebian(t *testing.T) {
	d := move(t, bookworm, "", func(d database) {
		d.sql("postgres", textIndex+`create index by_swedish on customers (name collate "sv-x-icu");
			create table stored (name text, small text generated always as (lower(name)) stored);
			insert into stored (name) values (chr(7305));`)
	})
	decision := d.decide()
	want := map[string][]string{
		"postgres changed ":                      {"public.by_name"},
		`postgres changed pg_catalog."sv-x-icu"`: {"public.by_swedish"},
	}
	if got := uses(decision); decision.Verdict != collation.Refuse || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("affected\n%v, want\n%v", got, want)
	}
	d.sql("postgres", "reindex database postgres")
	d.sql("postgres", `alter database postgres refresh collation version`)
	d.sql("postgres", `alter collation "sv-x-icu" refresh version`)
	d.sql("template1", `alter database template1 refresh collation version`)
	d.open()
	if got := d.sql("postgres", "select count(*) from stored where small <> lower(name)"); got != "1" {
		t.Errorf("%s stored values are wrong. With 0, an automatic repair is possible", got)
	}
}

// REINDEX does not move a row to a different part of a table.
func TestSplitTable(t *testing.T) {
	d := move(t, alpine, "", func(d database) {
		d.sql("postgres", `create table customers (name text) partition by range (name);
			create table low partition of customers for values from (minvalue) to ('a');
			create table high partition of customers for values from ('a') to (maxvalue);
			insert into customers select word from `+words)
	})
	decision := d.decide()
	if got := uses(decision)["postgres missing "]; decision.Verdict != collation.Refuse || !slices.Equal(got, []string{"public.customers"}) {
		t.Errorf("%q %+v", decision.Verdict, decision.Affected)
	}
	d.sql("postgres", "reindex database postgres")
	if d.found() != "0 0" || d.sql("postgres", "select count(*) from low where name = 'B'") != "1" {
		t.Error("the split table finds its row, so this test needs a different word")
	}
}

func TestNoEvidence(t *testing.T) {
	d := move(t, alpine, "", func(d database) {
		d.sql("postgres", "create database closed allow_connections false")
		d.sql("postgres", "create database swedish template template0 locale 'sv_SE.utf8'")
		// Postgres leaves this after an interrupted "drop database".
		d.sql("postgres", "create database half")
		d.sql("postgres", "update pg_database set datconnlimit = -2 where datname = 'half'")
	})
	decision := d.decide()
	var names []string
	for _, u := range decision.Unproven {
		names = append(names, u.Database)
	}
	if decision.Verdict != collation.Refuse || !slices.Equal(names, []string{"closed", "swedish"}) {
		t.Errorf("%q %+v %+v", decision.Verdict, decision.Unproven, decision.Affected)
	}
}
