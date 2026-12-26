package reliability

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// The track moves has one pod with three servers. The database first has the official image.
// The other two are normal servers of Postgres, for the import and the export. All see each
// other at 127.0.0.1, where the official image wants no password.

const (
	official19 = "docker.io/library/postgres:19-trixie@sha256:a3b48114862b375a73475637947e96ac529f8833eb805f85e9b3c7257e5f03e8"
	official18 = "docker.io/library/postgres:18-trixie@sha256:6ffe8a1f493d046f17c6ba72238347d9b9c63bf90d1dd385ecee394942eaf8bc"
	alpine     = "docker.io/library/postgres:19-alpine@sha256:6b82e2d3451fb17269ec8993e3aaad8e02f8d729c8c207a0a3cb83a3e938b6b8"
	old18      = "old"
	other19    = "other"
	alpine19   = "alpine" // Only in the track events.
	alpinePort = "5435"
)

// normalPorts are the ports of the two normal servers, in the order of the containers.
var normalPorts = []string{"5433", "5434"}

const (
	normal18 = "-h 127.0.0.1 -p 5433 -U postgres"
	normal19 = "-h 127.0.0.1 -p 5434 -U postgres"
	quiet    = "PGOPTIONS='-c client_min_messages=error' psql -Xqw -P pager=off -v ON_ERROR_STOP=1 "

	// normalScript asks at the network port, because the official image has none during its creation.
	normalScript = `for p in 5432 5433 5434; do psql -XAtqw -P pager=off -h 127.0.0.1 -p $p -U postgres -c "select 'port_$p=' || current_setting('server_version_num')::int / 10000"; done`
	textScript   = query + `"create table if not exists words (word text primary key)" -c "insert into words select 'Word ' || n from generate_series(1, 1000) n on conflict do nothing" -c "select 'words=' || count(*) from words"`
	// shapeScript has what is special about the volume, and reads all indexes completely.
	shapeScript = query + `"select 'segment_mb=' || setting::bigint / 1048576 from pg_settings where name = 'wal_segment_size'" -c "select 'work_mem=' || current_setting('work_mem')" ` +
		`-c "create extension if not exists amcheck" -c "select 'indexes=' || count(bt_index_check(c.oid, true)::text) from pg_class c join pg_am a on a.oid = c.relam where a.amname = 'btree' and c.relkind = 'i' and c.relpersistence = 'p'" ` +
		`-c "set enable_seqscan = off" -c "select 'found=' || count(*) from words where word = 'Word 500'"`

	shopSQL = `create table customers (id int generated always as identity primary key, name text not null, note jsonb); ` +
		`create index by_name on customers (name); create view long_names as select id from customers where length(name) > 10; ` +
		`create function twice(n int) returns int language sql as 'select n * 2'; ` +
		`insert into customers (name, note) select 'Name ' || n || ' ä', jsonb_build_object('n', n) from generate_series(1, 5000) n;`
	// sumSQL is the same text for the same content, also of the identity, the view, and the function.
	sumSQL = `select 'sum=' || md5(string_agg(id || name || note::text, ',' order by id) || (select last_value from customers_id_seq) || (select count(*) from long_names) || twice(21)) from customers`

	makeShop   = quiet + normal18 + ` -c 'drop database if exists shop' -c 'create database shop'; ` + quiet + normal18 + ` -d shop -f - >/dev/null <<'END'` + "\n" + shopSQL + "\nEND\n" + `echo made=yes`
	importShop = quiet + `-U postgres -c 'drop database if exists shop' -c 'create database shop'; pg_dump ` + normal18 + ` --load-via-partition-root shop | ` + quiet + `-U postgres -d shop >/dev/null; echo imported=yes`
	exportShop = quiet + normal19 + ` -c 'drop database if exists shop' -c 'create database shop'; pg_dump -U postgres shop | ` + quiet + normal19 + ` -d shop >/dev/null; echo exported=yes`

	lowScript = spaceScript + `if [ $free -lt $floor ]; then echo low=yes; else echo low=no; fi`
)

func sumScript(server string) string {
	return "psql -XAtqw -P pager=off -v ON_ERROR_STOP=1 " + server + " -d shop <<'END'\n" + sumSQL + "\nEND\n"
}

func (d *Driver) moves(ctx context.Context) error {
	d.Time.Poll = min(d.Time.Poll, 3*time.Second)
	var before map[string]string
	var volume, sum string
	// moved copies the database, and compares the copy with the original.
	moved := func(label, script, server string) func() (map[string]string, error) {
		return func() (map[string]string, error) {
			if _, err := d.repeat(ctx, label, script); err != nil {
				return nil, err
			}
			got, err := d.repeat(ctx, "sum of the shop", sumScript(server))
			if sum == "" {
				sum = got["sum"]
			}
			if err == nil && (got["sum"] == "" || got["sum"] != sum) {
				err = stop("THE COPY OF THE DATABASE IS DIFFERENT")
			}
			return got, err
		}
	}
	// warnings waits for the number of messages in the log.
	warnings := func(code string, want int) error {
		return d.until(ctx, d.Time.Ready, code+" in the log", func() (bool, error) {
			n, err := d.says(ctx, d.book.App, code)
			if err == nil && n > want {
				return false, stop("the log has " + code + " more than " + strconv.Itoa(want) + " time")
			}
			return n == want, err
		})
	}
	return d.parts(
		part{"Deploy the official image of Postgres 19 with an empty volume", func() (map[string]string, error) {
			if err := d.deploy(ctx, "", nil); err != nil {
				return nil, err
			}
			volume = d.book.App.Volume
			return map[string]string{"app": d.book.App.ID, "volume": volume}, d.until(ctx, d.Time.Ready, "answer of three servers", func() (bool, error) {
				got, err := d.ask(ctx, database, "three servers", normalScript)
				return got["port_5432"] == "19" && got["port_5433"] == "18" && got["port_5434"] == "19", err
			})
		}},
		part{"Write rows with the official image", func() (got map[string]string, err error) {
			if before, err = d.write(ctx, 1, rowsEach); err != nil {
				return nil, err
			}
			got, err = d.repeat(ctx, "write words", textScript)
			return got, err
		}},
		part{"Change the image. The same volume continues", func() (map[string]string, error) {
			if err := d.startApp(ctx); err != nil {
				return nil, err
			}
			os.RemoveAll(filepath.Join(d.dir, appDir)) // It has secrets, and nothing needs it now.
			got, err := d.again(ctx, before, volume, rowsEach)
			if err != nil {
				return nil, err
			}
			shape, err := d.repeat(ctx, "indexes and settings", shapeScript)
			if err == nil && (shape["segment_mb"] != "16" || shape["work_mem"] != "9MB" || shape["found"] != "1") {
				err = stop("the database does not have the change files of the official image, the setting, or a row of the index")
			}
			if err != nil {
				return nil, err
			}
			maps.Copy(got, shape)
			return got, warnings("MP217", 1)
		}},
		part{"Write more rows", func() (map[string]string, error) { return d.write(ctx, rowsEach+1, 2*rowsEach) }},
		part{"Make a database in Postgres 18", moved("make the shop", makeShop, normal18)},
		part{"Import it with pg_dump", moved("import", importShop, "-U postgres")},
		part{"Export it with pg_dump to a normal Postgres 19", moved("export", exportShop, normal19)},
		part{"Without backups, the log warns about an almost full volume", func() (map[string]string, error) {
			if err := warnings("MP316", 0); err != nil {
				return nil, err
			}
			got, err := d.repeat(ctx, "fill the volume", fillScript)
			if err != nil {
				return nil, err
			}
			if low, err := d.repeat(ctx, "free space", lowScript); err != nil || low["low"] != "yes" {
				return nil, platform.Plain("the volume is not almost full")
			}
			if err := warnings("MP316", 1); err != nil {
				return nil, err
			}
			if _, err := d.write(ctx, 2*rowsEach+1, 3*rowsEach); err != nil {
				return nil, err
			}
			// The image looks each second, and must not repeat the warning. A log line can be late.
			d.wait(ctx, d.pace.settle)
			if err := warnings("MP316", 1); err != nil {
				return nil, err
			}
			_, err = d.repeat(ctx, "free the volume", freeScript)
			return got, err
		}},
	)
}
