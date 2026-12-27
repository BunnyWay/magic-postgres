// Package facts has the rows, the extensions, and the indexes that show if a database kept
// everything. A tool runs the scripts, and gives their values to Check.
package facts

import (
	"crypto/md5"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

const (
	query = "psql -XAtqw -P pager=off -v ON_ERROR_STOP=1 -U postgres -d postgres"

	// InstallScript installs extensions with data and an index. Nothing updates
	// them later, because an older image cannot undo that.
	InstallScript = query +
		` -c "create extension amcheck"` +
		` -c "create extension vector" -c "create table update_vector as select n, array[n, 1000 - n, 7]::vector as v from generate_series(1, 1000) n"` +
		` -c "alter table update_vector alter v type vector(3)" -c "create index on update_vector using hnsw (v vector_l2_ops)"` +
		` -c "create extension postgis" -c "create table update_postgis as select n, st_setsrid(st_makepoint(n / 100.0, 50), 4326) as place from generate_series(1, 1000) n"` +
		` -c "create index on update_postgis using gist (place)"` +
		` -c "create extension pg_trgm" -c "create table update_trgm as select n, 'word ' || n as w from generate_series(1, 1000) n"` +
		` -c "create index on update_trgm using gin (w gin_trgm_ops)"` +
		` -c "create extension hstore" -c "create table update_hstore as select n, hstore('key', n::text) as h from generate_series(1, 1000) n"` +
		` -c "create index on update_hstore using gin (h)"` +
		` -c "select 'installed=' || 5"`

	// Script changes nothing. build is the sum of the program and of all
	// packages, so it shows which image really runs.
	Script = `build=$({ sha256sum <"$(command -v magic-postgres)"; dpkg-query -W; } | sha256sum); echo "build=${build%% *}"; ` + query +
		` -c "set enable_seqscan = off"` +
		` -c "select 'version=' || current_setting('server_version_num')"` +
		` -c "select 'system_id=' || system_identifier from pg_control_system()"` +
		` -c "select 'catalog=' || catalog_version_no from pg_control_system()"` +
		` -c "select 'started=' || (extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint"` +
		` -c "select 'rows=' || count(*) from update_rows"` +
		` -c "select 'sum=' || md5(coalesce(string_agg(n || ':' || body, ',' order by n), '')) from update_rows"` +
		` -c "select 'ext_' || extname || '=' || extversion from pg_extension where extname in ('amcheck', 'vector', 'postgis', 'pg_trgm', 'hstore') order by 1"` +
		` -c "select 'ask_vector=' || (select n from update_vector order by v <-> '[500,500,7]' limit 1)"` +
		` -c "select 'ask_postgis=' || string_agg(n::text, '-' order by n) from update_postgis where place && st_makeenvelope(4.985, 49, 5.015, 51, 4326)"` +
		` -c "select 'ask_trgm=' || string_agg(n::text, '-' order by n) from update_trgm where w like '%rd 99%'"` +
		` -c "select 'ask_hstore=' || string_agg(n::text, '-') from update_hstore where h @> 'key=>500'"` +
		` -c "select 'indexes=' || count(bt_index_check(c.oid, true)::text) from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam` +
		` where a.amname = 'btree' and c.relpersistence = 'p' and i.indisvalid and i.indisready"`
)

// Answers has the known answers of the extensions.
var Answers = map[string]string{
	"ask_vector": "500", "ask_postgis": "499-500-501", "ask_hstore": "500",
	"ask_trgm": "99-990-991-992-993-994-995-996-997-998-999",
}

// Extensions has the names of the extensions in the values.
var Extensions = []string{"ext_amcheck", "ext_vector", "ext_postgis", "ext_pg_trgm", "ext_hstore"}

// WriteScript adds rows that everybody can calculate again.
func WriteScript(run string, from, to int) string {
	// A notice about an existing table would be an unknown line.
	return query + fmt.Sprintf(` -c "set client_min_messages = warning" -c "create table if not exists update_rows (n int primary key, body text not null)"`+
		` -c "create index if not exists update_rows_body on update_rows (body)"`+
		` -c "insert into update_rows select n, md5('%s:' || n) from generate_series(%d, %d) n" -c "select 'written=' || %[3]d"`, run, from, to)
}

// Sum calculates the rows again on this computer.
func Sum(run string, rows int) string {
	all := make([]string, rows)
	for i := range all {
		all[i] = fmt.Sprintf("%d:%x", i+1, md5.Sum(fmt.Appendf(nil, "%s:%d", run, i+1)))
	}
	return fmt.Sprintf("%x", md5.Sum([]byte(strings.Join(all, ","))))
}

var digits = regexp.MustCompile(`^[0-9]{1,20}\z`)

// Names are the lines of Script.
var Names = append([]string{"build", "version", "system_id", "catalog", "started", "rows", "sum", "indexes",
	"ask_vector", "ask_postgis", "ask_trgm", "ask_hstore"}, Extensions...)

// Check compares an answer of Script with the rows of WriteScript and the data
// of InstallScript.
func Check(got map[string]string, run string, rows int) error {
	if got["rows"] != strconv.Itoa(rows) || got["sum"] != Sum(run, rows) {
		return platform.Plain("ROWS ARE LOST OR CHANGED")
	}
	for name, want := range Answers {
		if got[name] != want {
			return platform.Plain(name + ": the extension does not give the known answer")
		}
	}
	for _, name := range Extensions {
		if got[name] == "" {
			return platform.Plain(name[4:] + ": the extension is missing")
		}
	}
	if !digits.MatchString(got["indexes"]) || got["indexes"] == "0" {
		return platform.Plain("no index has a good check")
	}
	return nil
}
