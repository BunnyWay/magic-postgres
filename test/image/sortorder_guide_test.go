package image

import (
	"os"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/docker"
)

// TestSortOrderGuide follows docs/sort-order.md with the objects that REINDEX
// and REFRESH do not repair.
func TestSortOrderGuide(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	guide, err := os.ReadFile("../../docs/sort-order.md")
	if err != nil {
		t.Fatal(err)
	}
	const option = "--load-via-partition-root"
	if !strings.Contains(string(guide), "pg_dump -U postgres "+option) {
		t.Errorf("the guide does not use %s", option)
	}
	for name, c := range map[string]struct {
		tag string
		// moves tells if this system puts "B" after "a", and our image does not.
		moves bool
	}{
		"Alpine":    {"19-alpine", false},
		"Debian 12": {"19-bookworm", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			volume := docker.Volume(t)
			old := Official(t, c.tag, volume, nil)
			// Each old system has a different small letter for one of these.
			sql(t, old, "postgres", seed+`
				create table stored (name text, small text generated always as (lower(name)) stored);
				insert into stored (name) values ('Ⓐ'), (chr(7305));
				create materialized view smaller as select name, lower(name) as small from stored;
				create table parts (name text) partition by range (name);
				create table low partition of parts for values from (minvalue) to ('a');
				create table high partition of parts for values from ('a') to (maxvalue);
				insert into parts values ('B'), ('b');`)
			dump := func(options ...string) []byte {
				t.Helper()
				out, err := old.Exec(append([]string{"pg_dump", "-U", "postgres"}, append(options, "postgres")...)...)
				if err != nil {
					t.Fatal(err)
				}
				return []byte(out + "\n")
			}
			good, plain := dump(option), dump()
			old.Stop()
			contains(t, Refused(t, Options{Volume: volume}), "REFUSED MP220", "pg_dump")

			d := Start(t, Options{Volume: docker.Volume(t), Files: map[string][]byte{"/good.sql": good, "/plain.sql": plain}})
			load := func(database, file string) (string, error) {
				return d.Exec("psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", database, "-f", file)
			}
			if out, err := load("postgres", "/good.sql"); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			for question, want := range map[string]string{
				"select count(*) from stored where small = lower(name)":                              "2",
				"select count(*) from smaller where small = lower(name)":                             "2",
				"select count(*) from parts where name = 'B'":                                        "1",
				"set enable_seqscan = off; select count(*) from customers where name = 'B'":          "1",
				"select string_agg(tableoid::regclass || ':' || name, ' ' order by name) from parts": "low:B high:b",
			} {
				if got := sql(t, d.Container, "postgres", question); got != want {
					t.Errorf("%s: %s, want %s", question, got, want)
				}
			}
			// This proves when the option is necessary.
			sql(t, d.Container, "postgres", "create database plain")
			out, err := load("plain", "/plain.sql")
			if failed := err != nil && strings.Contains(err.Error(), "violates partition constraint"); failed != c.moves {
				t.Errorf("an import without %s: %v %s", option, err, out)
			}
			sql(t, d.Container, "postgres", "drop database plain")
			d.Stop()
			d.Restart()
			StandardCheck(t, d, nil)
		})
	}
}

// TestRefreshHidesStoredValues shows why REINDEX and REFRESH are not a repair.
// The check then opens the database, but a stored value is still wrong.
func TestRefreshHidesStoredValues(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	old := Official(t, "19-bookworm", volume, nil)
	sql(t, old, "postgres", `create table stored (name text, small text generated always as (lower(name)) stored);
		insert into stored (name) values (chr(7305));`)
	old.Stop()
	contains(t, Refused(t, Options{Volume: volume}), "REFUSED MP220", "the default sort order has version 2.36")

	// The person ignores the guide, and uses the plain image of Debian 13.
	other := Official(t, "19-trixie", volume, nil)
	sql(t, other, "postgres", "reindex database postgres")
	for _, database := range []string{"postgres", "template1"} {
		sql(t, other, database, "alter database "+database+" refresh collation version")
	}
	other.Stop()

	d := Start(t, Options{Volume: volume})
	if got := d.Query("select count(*)::text from stored where small <> lower(name)"); got != "1" {
		t.Errorf("%s stored values are wrong. With 0, the guide is wrong", got)
	}
}
