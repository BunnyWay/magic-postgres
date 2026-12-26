package scale

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Some databases have no address, for example an app without an endpoint. For
// them, this file writes the steps of Load, WaitArchived, and Verify as scripts
// for psql. A script has the same queries, and only prints lines NAME=VALUE.
// ParseScan reads them.

// scriptHead stops at the first error. psql then shows only the code of the error,
// because its text can have data.
const scriptHead = `\set ON_ERROR_STOP on
\set QUIET on
\set VERBOSITY sqlstate
\pset pager off
\pset format unaligned
\pset fieldsep '='
\pset tuples_only on
set client_min_messages = error;
`

const scriptClock = `to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')`

func scriptTime(name string) string { return "select '" + name + "', " + scriptClock + ";\n" }

const (
	// scriptWaiting is how many change files wait for the archive.
	scriptWaiting = `(select count(*) from pg_ls_archive_statusdir() where name like '%.ready')`
	scriptWAL     = "select pg_current_wal_insert_lsn() as before \\gset\n"
	scriptWritten = "select 'wal_written', pg_wal_lsn_diff(pg_current_wal_insert_lsn(), :'before')::bigint;\n"
)

// waitWaiting waits until at most this many change files wait.
func waitWaiting(files int) string {
	return fmt.Sprintf(`do $$begin while %s > %d loop perform pg_sleep(0.2); end loop; end$$`, scriptWaiting, files)
}

func quoted(text string) string { return "'" + strings.ReplaceAll(text, "'", "''") + "'" }

// LoadScript writes the chunks from first to before last, and one chunk at a time.
// The first script also makes the tables, so it fails if they exist. After each
// chunk, it waits until at most waiting change files wait for the archive. So a slow
// archive makes the load slow, and does not fill the volume.
//
// With the last chunk, it also prints the manifest. The sums there are from the new
// rows, and not from a later read.
func LoadScript(l Layout, first, last, waiting int) (string, error) {
	if l.Version != LayoutVersion || first < 0 || last <= first || last > l.Chunks || waiting < 1 {
		return "", errors.New("the script needs some of the chunks of the layout, and a limit for the change files")
	}
	var b strings.Builder
	b.WriteString(scriptHead + scriptWAL + scriptTime("began"))
	if first == 0 {
		b.WriteString(scriptTables(l))
	}
	b.WriteString(scriptChunks(l, fmt.Sprintf("generate_series(%d::bigint, %d) chunk", first, last-1), "freeze", waitWaiting(waiting)))
	b.WriteString(scriptVacuum + scriptTime("ended") + scriptWritten)
	if last == l.Chunks {
		var sums []string
		for _, t := range tables {
			sums = append(sums, "max(rows || ':' || sum) filter (where tbl = '"+t.name+"')")
		}
		b.WriteString(scriptServer + "select 'chunk', concat_ws(' ', chunk, " + strings.Join(sums, ", ") + ") from magic_scale.chunks group by chunk order by chunk;\n")
	}
	b.WriteString("select 'complete', 'yes';\n")
	return b.String(), nil
}

// inParts makes a script for a program that starts it several times: one time with only
// first=on, then parts times at the same moment with only middle=on and a different part,
// and then one time with only last=on. The variables are those of psql.
func inParts(first, middle, last string) string {
	return scriptHead + "\\if :first\n" + first + "\\endif\n\\if :middle\n" + middle + "\\endif\n\\if :last\n" + last + "\\endif\n"
}

// onePart selects the chunks of one part.
const onePart = " where chunk % :parts = :part"

// loadWAL is for the time of LoadParts. A volume writes about 10 MB each second, so the
// written bytes decide the speed. With the 128 MB of the image, a checkpoint comes between
// a chunk and its vacuum, and the vacuum then writes the pages into the change files again.
const loadWAL = `alter system set max_wal_size = '1GB';
alter system set min_wal_size = '1GB';
select pg_reload_conf() \g /dev/null
`

const usualWAL = `alter system reset max_wal_size;
alter system reset min_wal_size;
select pg_reload_conf() \g /dev/null
`

// LoadParts makes the tables, and writes all chunks before last. See inParts. It is for a
// database without an archive, so it does not wait for one. It prints only the times.
func LoadParts(l Layout, last int) (string, error) {
	if l.Version != LayoutVersion || last < 1 || last > l.Chunks {
		return "", errors.New("the script needs some of the chunks of the layout")
	}
	// Only one vacuum of a table can run. The last one finds all that the others skip.
	return inParts(scriptTime("began")+loadWAL+scriptTables(l),
		scriptChunks(l, fmt.Sprintf("generate_series(0::bigint, %d) chunk", last-1)+onePart, "freeze, skip_locked"),
		scriptVacuum+usualWAL+scriptTime("ended")+"select 'complete', 'yes';\n"), nil
}

// scriptTables makes the tables. The two parts are one transaction, like in prepare.
func scriptTables(l Layout) string {
	layout, _ := json.Marshal(l) // It has only text and numbers.
	return fmt.Sprintf("begin;%s;\ninsert into magic_scale.layout values (%s::jsonb);\ncommit;\n", schema, quoted(string(layout)))
}

// scriptChunks writes each chunk in its own transaction, and then does the vacuum and the
// other commands.
func scriptChunks(l Layout, from, vacuum string, then ...string) string {
	var b strings.Builder
	columns := []string{"'begin'"}
	for _, t := range tables {
		fmt.Fprintf(&b, "prepare chunk_%s (bytea, bigint, bigint, int, text) as %s;\n", t.name, t.insertChunk())
		columns = append(columns, fmt.Sprintf(`format('execute chunk_%s (''\x%s'', %%s, %%s, %%s, ''%[1]s'')', chunk * %[3]d + 1, (chunk + 1) * %[3]d, chunk)`,
			t.name, hex.EncodeToString([]byte(l.Seed)), t.rows))
	}
	columns = append(columns, "'commit'")
	for _, t := range tables {
		columns = append(columns, "'vacuum ("+vacuum+") magic_scale."+t.name+"'")
	}
	for _, command := range then {
		columns = append(columns, quoted(command))
	}
	// psql runs each column as its own command, and stops at the first error.
	fmt.Fprintf(&b, "select %s\n  from %s order by chunk \\gexec\n", strings.Join(columns, ",\n  "), from)
	return b.String()
}

// scriptVacuum is the end of each load.
var scriptVacuum = func() (all string) {
	for _, t := range tables {
		all += "vacuum (freeze, analyze) magic_scale." + t.name + ";\n"
	}
	return all
}()

// scriptServer prints what describe and measure read.
var scriptServer = "select 'server', concat_ws('|', timeline, id, version) from (" + serverQuery + ") s (version, id, timeline);\n" +
	"select 'setting', name || '=' || value from (" + settingsQuery + ") s (name, value) order by name;\n" +
	"select 'usage', concat_ws(' ', size, data, wal) from (" + usageQuery + ") s (size, data, wal);\n"

// ArchivedScript waits until all changes until now are in the archive.
func ArchivedScript() string {
	return scriptHead + scriptTime("began") + `select 'waiting', ` + scriptWaiting + `;
select set_config('magic_scale.last', pg_walfile_name(pg_switch_wal() - 1), false) \g /dev/null
do $$begin
  loop
    perform pg_stat_clear_snapshot();
    exit when ` + scriptWaiting + ` = 0
      and ` + archived("current_setting('magic_scale.last')") + `;
    perform pg_sleep(0.2);
  end loop;
end$$;
` + scriptTime("ended") + `select 'failures', failed_count from pg_stat_archiver;
select 'complete', 'yes';
`
}

// CheckScript reads all rows through the primary keys, checks all indexes, and
// lists the orders. It changes nothing.
func CheckScript(l Layout) (string, error) {
	first, middle, last, err := checkSteps(l, "")
	return scriptHead + first + middle + last, err
}

// CheckParts has the same queries, but reads the chunks in several parts. See inParts.
// The lines of the chunks need a sort by their number.
func CheckParts(l Layout) (string, error) {
	first, middle, last, err := checkSteps(l, onePart)
	return inParts(first, middle, last), err
}

func checkSteps(l Layout, which string) (first, middle, last string, _ error) {
	if l.Version != LayoutVersion || l.Chunks < 1 {
		return "", "", "", errors.New("the script needs a layout")
	}
	const keys = "set enable_seqscan = off;\n"
	var sums, outside []string
	for _, t := range tables {
		sums = append(sums, fmt.Sprintf("(select concat_ws(':', %s) from magic_scale.%s t where id between chunk * %d + 1 and (chunk + 1) * %[3]d)", chunkDigest, t.name, t.rows))
		outside = append(outside, fmt.Sprintf("(select count(*) from magic_scale.%s where id < 1 or id > %d)", t.name, int64(l.Chunks)*t.rows))
	}
	first = scriptTime("began") + scriptServer
	middle = keys + fmt.Sprintf("select 'chunk', concat_ws(' ', chunk, %s)\n  from generate_series(0::bigint, %d) chunk%s order by chunk;\n", strings.Join(sums, ",\n  "), l.Chunks-1, which)
	last = keys + fmt.Sprintf("select 'outside', %s;\n", strings.Join(outside, " + ")) + `reset enable_seqscan;
begin;
create extension if not exists amcheck;
create temp view all_indexes as select indexrelid, indisprimary, indisvalid and indisready as good
  from pg_index join pg_class c on c.oid = indrelid where relnamespace = 'magic_scale'::regnamespace;
select 'indexes', concat_ws(' ', count(*), count(*) filter (where not good)) from all_indexes;
select bt_index_check(indexrelid, not indisprimary) from all_indexes where good \g /dev/null
rollback;
select 'orders', coalesce(string_agg(concat_ws('-', first, nullif(last, first)), ' ' order by first), '') from (select min(n) as first, max(n) as last
  from (select n, n - row_number() over (order by n) as run from magic_scale.orders) o group by run) runs;
select 'wrong', (select count(*) from magic_scale.orders where not ` + orderIsCorrect + `) || ' ' || (` + wrongAccounts + `);
` + scriptTime("ended") + "select 'complete', 'yes';\n"
	return first, middle, last, nil
}

// OrderScript writes one order. The variable n of psql has its number. The last line
// comes only after the commit.
func OrderScript() string {
	return scriptHead + strings.ReplaceAll(addOrder, "$1", ":n") + ";\nselect 'confirmed', :n;\n"
}

// BatchScript writes the orders from first to last on one connection, with a pause
// after each one. It prints confirmed=N directly after each commit.
func BatchScript(first, last int64, pause time.Duration) string {
	return scriptHead + "prepare next_order (bigint) as " + addOrder + ";\n" +
		fmt.Sprintf(`select format('execute next_order (%%s)', n), format('select ''confirmed'', %%s', n), 'do $$begin perform pg_sleep(%g); end$$'
  from generate_series(%d::bigint, %d) n order by n \gexec
`, pause.Seconds(), first, last)
}

// Scan is the output of a script. A part that the script does not print is empty.
type Scan struct {
	Began, Ended time.Time
	// WAL is how many bytes of changes the script wrote.
	WAL Bytes
	// Waiting and Failures are about the archive.
	Waiting, Failures int

	server         Server
	usage          Usage
	digests        []Digest
	checked        bool // The output is from CheckScript.
	outside        int
	indexes, wrong [2]int // all and not valid ones; orders and accounts
	orders         map[int64]bool
}

// maxOrders limits one range in the output, so a damaged one does not fill the memory.
const maxOrders = 100_000_000

var chunkLine = regexp.MustCompile(`^([0-9]{1,6}) ([0-9]{1,9}):(-?[0-9]{1,40}) ([0-9]{1,9}):(-?[0-9]{1,40}) ([0-9]{1,9}):(-?[0-9]{1,40})\z`)

// ParseScan reads the complete output of a script. Each unknown line is an error,
// and the error never shows it.
func ParseScan(text string) (s Scan, _ error) {
	numbers := func(value string, into ...*int) bool {
		parts := strings.Fields(value)
		for i, part := range parts {
			n, err := strconv.Atoi(part)
			if err != nil || n < 0 || i >= len(into) {
				return false
			}
			*into[i] = n
		}
		return len(parts) == len(into)
	}
	seen, number := map[string]bool{}, 0
	for l := range strings.Lines(text) {
		number++
		name, value, ok := strings.Cut(strings.TrimSuffix(l, "\n"), "=")
		ok = ok && !seen["complete"] && (!seen[name] || name == "chunk" || name == "setting")
		seen[name] = true
		var err error
		switch name {
		case "began":
			s.Began, err = time.Parse(time.RFC3339, value)
		case "ended":
			s.Ended, err = time.Parse(time.RFC3339, value)
		case "wal_written":
			var n int
			ok = ok && numbers(value, &n)
			s.WAL = Bytes(n)
		case "waiting":
			ok = ok && numbers(value, &s.Waiting)
		case "failures":
			ok = ok && numbers(value, &s.Failures)
		case "server":
			parts := strings.SplitN(value, "|", 3)
			if len(parts) != 3 || parts[1] == "" {
				ok = false
				break
			}
			s.server.Timeline, err = strconv.Atoi(parts[0])
			s.server.SystemID, s.server.Version = parts[1], parts[2]
		case "setting":
			setting, value, found := strings.Cut(value, "=")
			if s.server.Settings == nil {
				s.server.Settings = map[string]string{}
			}
			s.server.Settings[setting], ok = value, ok && found
		case "usage":
			var size, data, wal int
			ok = ok && numbers(value, &size, &data, &wal)
			s.usage = Usage{Size: Bytes(size), Data: Bytes(data), WAL: Bytes(wal)}
		case "chunk":
			m := chunkLine.FindStringSubmatch(value)
			if m == nil {
				ok = false
				break
			}
			chunk, _ := strconv.Atoi(m[1])
			for i, t := range tables {
				rows, _ := strconv.ParseInt(m[2+2*i], 10, 64)
				s.digests = append(s.digests, Digest{Chunk: chunk, Table: t.name, Rows: rows, Sum: m[3+2*i]})
			}
		case "outside":
			s.checked = true
			ok = ok && numbers(value, &s.outside)
		case "indexes":
			ok = ok && numbers(value, &s.indexes[0], &s.indexes[1])
		case "wrong":
			ok = ok && numbers(value, &s.wrong[0], &s.wrong[1])
		case "orders":
			s.orders = map[int64]bool{}
			// A part is one order, or a range like 1-600.
			for _, part := range strings.Fields(value) {
				from, to, ranged := strings.Cut(part, "-")
				first, bad := strconv.ParseInt(from, 10, 64)
				last := first
				if ranged && bad == nil {
					last, bad = strconv.ParseInt(to, 10, 64)
				}
				if bad != nil || last < first || last-first >= maxOrders {
					ok = false
					break
				}
				for n := first; n <= last; n++ {
					s.orders[n] = true
				}
			}
		case "complete":
			ok = ok && value == "yes"
		default:
			ok = false
		}
		if !ok || err != nil {
			return Scan{}, fmt.Errorf("line %d of the output does not have the known form", number)
		}
	}
	if !seen["complete"] || !seen["began"] || !seen["ended"] || s.Ended.Before(s.Began) {
		return Scan{}, errors.New("the output is not complete")
	}
	if s.checked && (!seen["indexes"] || !seen["orders"] || !seen["wrong"] || !seen["server"] || !seen["usage"]) {
		return Scan{}, errors.New("the output of the check is not complete")
	}
	return s, nil
}

// Manifest returns the manifest from the script of the last chunk.
func (s Scan) Manifest(run string, l Layout) (Manifest, error) {
	m := Manifest{Run: run, Layout: l, Server: s.server, Data: s.usage.Data, Digests: s.digests}
	if s.checked {
		return m, errors.New("a check gives no manifest, because it reads the rows again")
	}
	return m, m.complete()
}

// Result compares the output of CheckScript with the manifest, like Verify.
func (s Scan) Result(m Manifest, source *Result) (r Result, _ error) {
	if err := m.complete(); err != nil {
		return r, err
	}
	if !s.checked {
		return r, errors.New("the output is not from a check")
	}
	r = Result{Server: s.server, Size: s.usage.Size, Data: s.usage.Data, Manifest: m.Sum()}
	if s.server.SystemID != m.Server.SystemID {
		r.Problems = append(r.Problems, "this is a different database, and not the source or a copy of it")
	}
	if source != nil {
		r.Problems = append(r.Problems, notRestored(source.Server, s.server)...)
	}
	for i, want := range m.Digests {
		got := Digest{Chunk: want.Chunk, Table: want.Table}
		if i < len(s.digests) {
			got = s.digests[i]
		}
		r.Problems = append(r.Problems, got.differs(want)...)
	}
	if len(s.digests) != len(m.Digests) {
		r.Problems = append(r.Problems, "the check has a different number of chunks")
	}
	if s.outside > 0 {
		r.Problems = append(r.Problems, fmt.Sprintf("the tables have %d unknown rows", s.outside))
	}
	// Each table has a primary key, and "events" has one more index.
	if want := strings.Count(schema, "primary key") + strings.Count(schema, "create index"); s.indexes != [2]int{want, 0} {
		r.Problems = append(r.Problems, fmt.Sprintf("%d of %d indexes are not valid, and %d are necessary", s.indexes[1], s.indexes[0], want))
	}
	return r, nil
}

// Orders compares the orders in the output of CheckScript with the journal. If the
// journal has no volume loss, then each missing order is a problem.
func (s Scan) Orders(j Journal, backup time.Time) Loss {
	return j.compareAll(s.orders, s.wrong[0], s.wrong[1], backup)
}

// Lacks returns the orders that were confirmed before the moment, but are not in the output
// of CheckScript.
func (s Scan) Lacks(j Journal, until time.Time) (missing []int64) {
	for _, o := range j.Orders {
		if !o.Confirmed.IsZero() && o.Confirmed.Before(until) && !s.orders[o.N] {
			missing = append(missing, o.N)
		}
	}
	return missing
}
