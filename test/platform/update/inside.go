package update

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/facts"
)

const (
	query = "psql -XAtqw -P pager=off -v ON_ERROR_STOP=1 -U postgres -d postgres"

	// readyScript gets no answer from the server of the first setup. That one has the
	// same socket for a moment, and its folder ends with ".creating".
	readyScript = query + ` -c "select 'ready=' || 42 where current_setting('data_directory') not like '%.creating'"`

	// startScript gives the start of process 1 in seconds. In gVisor, the time of /proc/1
	// is the time of the first look.
	startScript = `echo container=$(($(awk '$1 == "btime" { print $2 }' /proc/stat) + $(cut -d " " -f 22 /proc/1/stat) / $(getconf CLK_TCK))); `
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

// marks is the word of this tool. The scripts of the shared check for the outage keep the word that
// they had before, because the stand-in tells them apart by it.
const (
	marks       = base.Marks("update")
	outageMarks = base.Marks("reliability")
)

var (
	begin, framed = marks.Begin(), marks.Frame

	field = regexp.MustCompile(`^([a-z_0-9]+)=([0-9A-Za-z_.:-]{1,80})\z`)
)

func (d *Driver) head(container string) []string {
	return []string{"apps", "console", "--id", d.Book.App.ID, "--pod", d.Book.App.Pod, "--container", container,
		"--profile", d.spec.Profile, "--", "bash", "-c"}
}

// ask runs a fixed script in the database container, and askIn in each one. They want only NAME=VALUE lines,
// and the marks that prove a complete output. No error has the output.
func (d *Driver) ask(ctx context.Context, label, script string) (map[string]string, error) {
	return d.askIn(ctx, database, label, script)
}

func (d *Driver) askIn(ctx context.Context, container, label, script string) (map[string]string, error) {
	out, err := d.inside(ctx, container, marks, label, script)
	if err != nil {
		return nil, err
	}
	return d.values(label, out)
}

func (d *Driver) inside(ctx context.Context, container string, marks base.Marks, label, script string) (string, error) {
	args := append(d.head(container), marks.Frame(script))
	reply, err := d.Call(ctx, base.EmptyDir, d.Time.Call, args, strings.Join(args[:len(args)-1], " ")+" <"+label+">")
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	out, code, ok := marks.Read(reply)
	if !ok || code != "0" {
		return "", platform.Plain(label + ": the command did not end normally")
	}
	return out, nil
}

func (d *Driver) values(label, out string) (map[string]string, error) {
	values := map[string]string{}
	for line := range strings.Lines(out) {
		m := field.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if m == nil || values[m[1]] != "" || d.Leaks(line) {
			return nil, platform.Plain(label + ": the output has an unknown line")
		}
		values[m[1]] = m[2]
	}
	return values, nil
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
	got, err := d.ask(ctx, "facts", startScript+facts.Script)
	if err != nil {
		return Revision{}, err
	}
	if err := facts.Check(got, d.Book.Run, rows); err != nil {
		return Revision{}, base.Fatal{Err: err}
	}
	r := Revision{Digest: d.image.digest(), Pod: d.Book.App.Pod, Volume: d.Book.App.Volume, Build: got["build"], Version: got["version"],
		Catalog: got["catalog"], SystemID: got["system_id"], Rows: rows, Extensions: map[string]string{}}
	for _, name := range facts.Extensions {
		r.Extensions[name[4:]] = got[name]
	}
	r.Started, err = strconv.ParseInt(got["started"], 10, 64)
	var bad error
	r.Container, bad = strconv.ParseInt(got["container"], 10, 64)
	if err != nil || bad != nil || !hash.MatchString(r.Build) || !version.MatchString(r.Version) || !digits.MatchString(r.Catalog) ||
		!digits.MatchString(r.SystemID) {
		return Revision{}, base.Stop("the facts of the database are not complete")
	}
	return r, nil
}

// Ask the client about its own TCP connection to this start of Postgres.
const tlsScript = query + ` -c "select 'tls=' || ssl from pg_stat_ssl where pid = pg_backend_pid() and inet_client_addr() is not null"` +
	` -c "select 'started=' || (extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint"`

func (d *Driver) clientTLS(ctx context.Context, stage string, started int64) error {
	got, err := d.askIn(ctx, client, "client TLS", tlsScript)
	if err != nil {
		return err
	}
	if got["started"] != strconv.FormatInt(started, 10) || got["tls"] != "true" && got["tls"] != "false" {
		return base.Stop("the client has no TLS state for this database start")
	}
	if d.result.ClientTLS == nil {
		d.result.ClientTLS = map[string]bool{}
	}
	d.result.ClientTLS[stage] = got["tls"] == "true"
	if d.result.ClientTLS[stage] {
		return base.Stop("the private client uses TLS")
	}
	return nil
}
