package update

import (
	"context"
	"crypto/md5"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

const (
	begin = "@update begin"
	query = "psql -XAtqw -P pager=off -v ON_ERROR_STOP=1 -U postgres -d postgres"

	// readyScript gets no answer from the server of the first setup. That one has the
	// same socket for a moment, and its folder ends with ".creating".
	readyScript = query + ` -c "select 'ready=' || 42 where current_setting('data_directory') not like '%.creating'"`

	// ExtensionScript installs extensions with data and an index. Nothing updates
	// them later, because an older image cannot undo that.
	ExtensionScript = query +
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

	// startScript gives the start of process 1 in seconds. In gVisor, the time of /proc/1
	// is the time of the first look.
	startScript = `echo container=$(($(awk '$1 == "btime" { print $2 }' /proc/stat) + $(cut -d " " -f 22 /proc/1/stat) / $(getconf CLK_TCK))); `

	// FactsScript changes nothing. build is the sum of the program and of all
	// packages, so it shows which image really runs.
	FactsScript = `build=$({ sha256sum <"$(command -v magic-postgres)"; dpkg-query -W; } | sha256sum); echo "build=${build%% *}"; ` + query +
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

// beatScript is the app in the same pod. Each half a second it opens a connection with
// the password, and writes a row with the time and the start of Postgres. The rows are
// on the volume, so they stay when the platform replaces the pod. The app itself keeps a list
// of the rows that Postgres confirmed. This list is not on the volume.
const beatScript = `while :; do row=$(psql -XAtq -c "create table if not exists update_beats (at timestamptz not null, started bigint not null)"` +
	` -c "insert into update_beats values (clock_timestamp(), (extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint)` +
	` returning started || ' ' || (extract(epoch from at) * 1000000)::bigint" 2>/dev/null) && echo "$row" >>/tmp/confirmed; sleep 0.5; done`

// confirmedScript reads the list of the app: the number of the rows of one start of Postgres,
// the last one, and the sum of all.
func confirmedScript(started int64) string {
	return fmt.Sprintf(`rows=$(awk -v s=%d '$1 == s && NF == 2 { print $2 }' /tmp/confirmed); last=$(tail -n 1 <<<"$rows"); sum=$(md5sum <<<"$rows"); `+
		`echo "confirmed=$(grep -c . <<<"$rows")"; echo "last=${last:-0}"; echo "sum=${sum%%%% *}"`, started)
}

// keptScript calculates the same from the database, up to the last confirmed row. A row whose
// answer was lost in the crash is later, so it cannot hide a lost one.
func keptScript(started int64, last string) string {
	return query + fmt.Sprintf(` -c "with b as (select (extract(epoch from at) * 1000000)::bigint as us from update_beats where started = %d)`+
		` select 'kept=' || count(*) || chr(10) || 'sum=' || coalesce(md5(string_agg(us::text, chr(10) order by us) || chr(10)), 'none') from b where us <= %s"`, started, last)
}

// aliveScript tells if the app wrote a short time ago.
const aliveScript = query + ` -c "select 'alive=' || (count(*) > 0) from update_beats where at > clock_timestamp() - interval '10 seconds'"`

// downtimeScript returns the time between the last row of one start of Postgres and the
// first row of a later one. A start between them counts as downtime.
func downtimeScript(before, after int64) string {
	return query + fmt.Sprintf(` -c "select 'downtime_us=' || coalesce(((extract(epoch from (select min(at) from update_beats where started = %d)`+
		` - (select max(at) from update_beats where started = %d))) * 1000000)::bigint::text, 'none')"`, after, before)
}

// alive waits until the app in the same pod writes.
func (d *Driver) alive(ctx context.Context) error {
	return d.until(ctx, d.Time.Ready, "row from the app in the same pod", func() error {
		got, err := d.ask(ctx, "app", aliveScript)
		if err == nil && got["alive"] != "true" {
			err = platform.Plain("the app wrote nothing for 10 seconds")
		}
		return err
	})
}

// downtime is the time without a confirmed row of the app, in seconds.
func (d *Driver) downtime(ctx context.Context, before, after Revision) (float64, error) {
	got, err := d.ask(ctx, "downtime", downtimeScript(before.Started, after.Started))
	if err != nil {
		return 0, err
	}
	us, err := strconv.ParseInt(got["downtime_us"], 10, 64)
	if err != nil || us <= 0 {
		return 0, platform.Plain("the app has no row from before and after the change")
	}
	return float64(us) / 1e6, nil
}

// answers are the known answers of the extensions.
var answers = map[string]string{
	"ask_vector": "500", "ask_postgis": "499-500-501", "ask_hstore": "500",
	"ask_trgm": "99-990-991-992-993-994-995-996-997-998-999",
}

var extensions = []string{"ext_amcheck", "ext_vector", "ext_postgis", "ext_pg_trgm", "ext_hstore"}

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

var (
	ended = regexp.MustCompile(`^@update exit=([0-9]{1,3})\z`)
	field = regexp.MustCompile(`^([a-z_0-9]+)=([0-9A-Za-z_.:-]{1,80})\z`)
)

func framed(script string) string {
	return fmt.Sprintf(`echo "%s"; (set -euo pipefail; %s); echo "@update exit=$?"`, begin, script)
}

func (d *Driver) head(container string) []string {
	return []string{"apps", "console", "--id", d.book.App.ID, "--pod", d.book.App.Pod, "--container", container,
		"--profile", d.spec.Profile, "--", "bash", "-c"}
}

// ask runs a fixed script in the database container, and askIn in each one. They want only NAME=VALUE lines,
// and the marks that prove a complete output. No error has the output.
func (d *Driver) ask(ctx context.Context, label, script string) (map[string]string, error) {
	return d.askIn(ctx, database, label, script)
}

func (d *Driver) askIn(ctx context.Context, container, label, script string) (map[string]string, error) {
	args := append(d.head(container), framed(script))
	reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args[:len(args)-1], " ")+" <"+label+">")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	_, text, ok := strings.Cut(strings.ReplaceAll(string(reply.Out), "\r", ""), begin+"\n")
	text = strings.TrimRight(text, "\n")
	last := strings.LastIndex(text, "\n") + 1
	code := ended.FindStringSubmatch(text[last:])
	if !ok || code == nil || code[1] != "0" || reply.Code != 0 {
		return nil, platform.Plain(label + ": the command did not end normally")
	}
	values := map[string]string{}
	for line := range strings.Lines(text[:last]) {
		m := field.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if m == nil || values[m[1]] != "" || d.leaks(line) {
			return nil, platform.Plain(label + ": the output has an unknown line")
		}
		values[m[1]] = m[2]
	}
	return values, nil
}

// FactNames are the lines of FactsScript.
var FactNames = append([]string{"build", "version", "system_id", "catalog", "started", "rows", "sum", "indexes",
	"ask_vector", "ask_postgis", "ask_trgm", "ask_hstore"}, extensions...)

// CheckFacts compares an answer of FactsScript with the rows of WriteScript and the data
// of ExtensionScript.
func CheckFacts(got map[string]string, run string, rows int) error {
	if got["rows"] != strconv.Itoa(rows) || got["sum"] != Sum(run, rows) {
		return platform.Plain("ROWS ARE LOST OR CHANGED")
	}
	for name, want := range answers {
		if got[name] != want {
			return platform.Plain(name + ": the extension does not give the known answer")
		}
	}
	for _, name := range extensions {
		if got[name] == "" {
			return platform.Plain(name[4:] + ": the extension is missing")
		}
	}
	if !digits.MatchString(got["indexes"]) || got["indexes"] == "0" {
		return platform.Plain("no index has a good check")
	}
	return nil
}

// Revision is what runs at one moment, seen by the platform and in the container.
type Revision struct {
	Digest string `json:"digest"`
	Pod    string `json:"pod"`
	Volume string `json:"volume"`
	// Build is the sum of the program and the packages in the running container.
	Build    string `json:"build"`
	Version  string `json:"server_version_num"`
	Catalog  string `json:"catalog_version"`
	SystemID string `json:"system_id"`
	// Started is the start of Postgres in microseconds, from the clock of the server.
	Started int64 `json:"started_us"`
	// Container is the start of the container, in seconds.
	Container  int64             `json:"container_started"`
	Rows       int               `json:"rows"`
	Extensions map[string]string `json:"extensions"`
}

func (r Revision) major() string { return r.Version[:len(r.Version)-4] }

var (
	version = regexp.MustCompile(`^[0-9]{6}\z`)
	hash    = regexp.MustCompile(`^[0-9a-f]{64}\z`)
	digits  = regexp.MustCompile(`^[0-9]{1,20}\z`)
)

// look reads the revision, and compares the rows and the extensions with the known
// values. Wrong data ends the test.
func (d *Driver) look(ctx context.Context, rows int) (Revision, error) {
	got, err := d.ask(ctx, "facts", startScript+FactsScript)
	if err != nil {
		return Revision{}, err
	}
	if err := CheckFacts(got, d.book.Run, rows); err != nil {
		return Revision{}, fatal{err}
	}
	r := Revision{Digest: d.image.digest(), Pod: d.book.App.Pod, Volume: d.book.App.Volume, Build: got["build"], Version: got["version"],
		Catalog: got["catalog"], SystemID: got["system_id"], Rows: rows, Extensions: map[string]string{}}
	for _, name := range extensions {
		r.Extensions[name[4:]] = got[name]
	}
	r.Started, err = strconv.ParseInt(got["started"], 10, 64)
	var bad error
	r.Container, bad = strconv.ParseInt(got["container"], 10, 64)
	if err != nil || bad != nil || !hash.MatchString(r.Build) || !version.MatchString(r.Version) || !digits.MatchString(r.Catalog) ||
		!digits.MatchString(r.SystemID) {
		return Revision{}, stop("the facts of the database are not complete")
	}
	return r, nil
}
