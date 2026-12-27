package reliability

import (
	"context"
	"crypto/md5"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// notProven is in each plan and each result.
func notProven(t Track) []string {
	list := []string{
		"Automatic takeover: the image does not have it. An empty volume with a backup refuses to start without the approval of an operator.",
		"Fencing: a stopped app and a free volume do not prove that no old writer exists.",
		"A sudden loss of the container, the volume, or the computer.",
		"A clean stop: MP215 is only in the log, and the test does not read the log.",
	}
	switch t {
	case Persistence:
		return append(list, "The refusal of a second container or computer. The test sees MP208 only for a second start in the same container.")
	case S3Outage:
		return append(list, "A real outage of Bunny Storage. The test closes the name of S3 only in the container of its own app.",
			"A restore of the data from the outage.", "The webhook, and a volume that becomes full.")
	case Soak:
		return append(list[:3:3], "A growth that needs more than one day to show.",
			"A real outage of Bunny Storage. The test closes the name of S3 only in the container of its own app.",
			"A restore of the data.", "The load of a customer. The writes are small, and come from one connection.",
			"An event that the receiver got directly before its own restart: its list is in its memory.")
	case NoVolume:
		return append(list[:3:3], "The loss of the data without a volume. The test only looks for the warning.")
	case WrongFolder:
		return append(list[:3:3], "A volume in a wrong folder that has files or a database. The volume of the test is new.",
			"The correction of the folder in the dashboard.")
	case Events:
		return []string{
			"The event backups_kept: it needs an old backup that the image does not delete, or a failure of S3 in the short moment between a backup and the look at the old ones.",
			"The event deletion_wrong: it needs an unexpected state of S3 directly after a deletion.",
			"The event certificate_failed with MP612: it needs an authority. The run has it with MP607.",
			"A start by the platform: a loop in the container starts the image again after each end. The other tracks have the normal start.",
			"A real outage of Bunny Storage, a connection from outside, and a certificate from an authority.",
			"The facts in the body of an event: the run saves them, and does not compare them.",
		}
	case Moves:
		return []string{
			"The change from a volume that crashed: the platform stops the official image normally.",
			"Data from a managed service, large data, and an import without downtime.",
			"The webhook for MP316: the track events has it.",
		}
	default:
		return append(list, "The app of a customer. The same image stands in for it.", "Access from other apps, and TLS.")
	}
}

// The database ----------------------------------------------------------------

const (
	begin = "@reliability begin"
	// The command gets a terminal, so without pager=off psql waits for a key.
	query = "psql -XAtqw -P pager=off -v ON_ERROR_STOP=1 -U postgres -d postgres -c "
	// factsScript reads the identity of the database, its start, and all rows.
	factsScript = query + `"select 'system_id=' || system_identifier from pg_control_system()" -c "select 'started=' || (extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint" ` +
		`-c "select 'rows=' || count(*) from reliability" -c "select 'sum=' || md5(coalesce(string_agg(n || ':' || body, ',' order by n), '')) from reliability"`
	readyScript = query + `"select 'ready=' || 42"`
	// restartScript ends only the own container of the test, like a normal stop.
	restartScript = `[ "$(cat /proc/1/comm)" = tini ]; kill -TERM 1; echo asked=yes`
	// refuseScript starts the image a second time on the same volume.
	refuseScript = `code=0; out=$(timeout 30 magic-postgres postgres 2>&1) || code=$?; ` +
		`case $out in *"REFUSED MP208:"*) echo refusal=MP208;; *) echo refusal=none;; esac; echo code=$code`
)

func writeScript(run string, from, to int) string {
	return query + fmt.Sprintf(`"create table if not exists reliability (n int primary key, body text not null)" `+
		`-c "insert into reliability select n, md5('%s:' || n) from generate_series(%d, %d) n" -c "select 'written=' || %[3]d"`, run, from, to)
}

// sum calculates the rows again on this computer.
func sum(run string, rows int) string {
	all := make([]string, rows)
	for i := range all {
		all[i] = fmt.Sprintf("%d:%x", i+1, md5.Sum(fmt.Appendf(nil, "%s:%d", run, i+1)))
	}
	return fmt.Sprintf("%x", md5.Sum([]byte(strings.Join(all, ","))))
}

var (
	ended = regexp.MustCompile(`^@reliability exit=([0-9]{1,3})\z`)
	field = regexp.MustCompile(`^([a-z_0-9]+)=([0-9A-Za-z_.:-]{1,80})\z`)
)

func framed(script string) string {
	return fmt.Sprintf(`echo "%s"; (set -euo pipefail; %s); echo "@reliability exit=$?"`, begin, script)
}

// inside runs a fixed script in a container, and returns its output. The marks prove
// that the output is complete. The error never has the output.
func (d *Driver) inside(ctx context.Context, container, label, script string) (string, error) {
	text, err := d.long(ctx, d.Time.Call, container, label, script)
	if err != nil {
		return "", err
	}
	return text, nil
}

// maxCommand is the limit for one script. The CLI accepts less, so host.Process sends a long
// script in parts. This limit keeps the number of the parts small. A quote needs 4 characters.
const maxCommand = 3900

func tooLong(script string) bool { return len(script)+3*strings.Count(script, "'") > maxCommand }

// long is inside with a different time limit. After a command that did not end
// normally, it returns the output until there together with the error.
func (d *Driver) long(ctx context.Context, limit time.Duration, container, label, script string) (string, error) {
	if tooLong(framed(script)) {
		return "", stop(label + ": the command is too long")
	}
	args := append(d.head(container), framed(script))
	reply, err := d.call(ctx, emptyDir, limit, args, strings.Join(args[:len(args)-1], " ")+" <"+label+">")
	if err != nil {
		d.strange()
		return "", fmt.Errorf("%s: %w", label, err)
	}
	_, text, ok := strings.Cut(strings.ReplaceAll(string(reply.Out), "\r", ""), begin+"\n")
	all := text
	text = strings.TrimRight(text, "\n")
	last := strings.LastIndex(text, "\n") + 1
	code := ended.FindStringSubmatch(text[last:])
	if !ok || code == nil || code[1] == "0" && reply.Code != 0 {
		d.strange()
		return all, platform.Plain(label + ": the command did not end normally")
	}
	if code[1] != "0" {
		return all, platform.Plain(label + ": the command failed with the code " + code[1])
	}
	return text[:last], nil
}

func (d *Driver) strange() {
	if d.odd != nil {
		d.odd.Add(1)
	}
}

// strangeness adds the number to the facts of a step.
func (d *Driver) strangeness(facts map[string]string) {
	if d.odd != nil {
		facts["commands_not_normal"] = strconv.FormatInt(d.odd.Load(), 10)
	}
}

// ask wants only NAME=VALUE lines.
func (d *Driver) ask(ctx context.Context, container, label, script string) (map[string]string, error) {
	out, err := d.inside(ctx, container, label, script)
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for line := range strings.Lines(out) {
		m := field.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if m == nil || values[m[1]] != "" || d.leaks(line) {
			return nil, platform.Plain(label + ": the output has an unknown line")
		}
		values[m[1]] = m[2]
	}
	return values, nil
}

func (d *Driver) ready(ctx context.Context, container string) error {
	script := readyScript
	if container == client {
		script = "export PGPORT=5433; " + script
	}
	return d.until(ctx, d.Time.Ready, "answer of the database in "+container, func() (bool, error) {
		got, err := d.ask(ctx, container, "ready", script)
		return got["ready"] == "42", err
	})
}

// check compares all rows with the calculated sum.
func (d *Driver) check(ctx context.Context, rows int) (map[string]string, error) {
	got, err := d.ask(ctx, database, "facts", factsScript)
	if err != nil {
		return nil, err
	}
	if got["rows"] != strconv.Itoa(rows) || got["sum"] != sum(d.book.Run, rows) {
		return got, stop("ROWS ARE LOST OR CHANGED")
	}
	if got["system_id"] == "" || got["started"] == "" {
		return got, platform.Plain("the facts are not complete")
	}
	return got, nil
}

// write sends rows one time. After a lost answer, only the rows decide.
func (d *Driver) write(ctx context.Context, from, to int) (map[string]string, error) {
	_, sent := d.ask(ctx, database, "write", writeScript(d.book.Run, from, to))
	if _, ok := errors.AsType[fatal](sent); ok {
		return nil, sent
	}
	got, err := d.check(ctx, to)
	if err != nil {
		return nil, errors.Join(sent, err)
	}
	return got, nil
}

// again waits for a new start of the same database with the same rows.
func (d *Driver) again(ctx context.Context, before map[string]string, volume string, rows int) (got map[string]string, err error) {
	err = d.until(ctx, d.Time.Ready, "new start of the database", func() (bool, error) {
		if err := d.live(ctx); err != nil {
			return false, err
		}
		if got, err = d.check(ctx, rows); err != nil {
			return false, err
		}
		if got["system_id"] != before["system_id"] || d.book.App.Volume != volume {
			return false, stop("this is a different database or a different volume")
		}
		was, err1 := strconv.ParseInt(before["started"], 10, 64)
		is, err2 := strconv.ParseInt(got["started"], 10, 64)
		if err := errors.Join(err1, err2); err != nil {
			return false, stop("the start time is not a number")
		}
		return is > was, nil
	})
	if err != nil {
		return nil, err
	}
	got = maps.Clone(got)
	got["volume"], got["pod"] = d.book.App.Volume, d.book.App.Pod
	return got, nil
}

// The tests -------------------------------------------------------------------

const rowsEach = 500

func (d *Driver) persistence(ctx context.Context) error {
	var before map[string]string
	var volume string
	return d.parts(
		part{"Deploy one private app with an empty volume", func() (map[string]string, error) {
			if err := d.deploy(ctx, "", nil); err != nil {
				return nil, err
			}
			volume = d.book.App.Volume
			return map[string]string{"app": d.book.App.ID, "volume": volume}, d.ready(ctx, database)
		}},
		part{"Write rows", func() (got map[string]string, err error) {
			before, err = d.write(ctx, 1, rowsEach)
			return before, err
		}},
		part{"Restart the container with SIGTERM", func() (map[string]string, error) {
			// The connection can end first, so only the new start time is proof. Nobody
			// sends the signal a second time.
			if _, err := d.ask(ctx, database, "restart", restartScript); err != nil {
				if _, ok := errors.AsType[fatal](err); ok {
					return nil, err
				}
				d.Log("# No complete answer. The start time decides.")
			}
			got, err := d.again(ctx, before, volume, rowsEach)
			before = got
			return got, err
		}},
		part{"Write more rows after the restart", func() (map[string]string, error) { return d.write(ctx, rowsEach+1, 2*rowsEach) }},
		part{"Planned stop: no instance, and the same volume is free", func() (map[string]string, error) {
			return map[string]string{"volume": volume}, d.stopApp(ctx)
		}},
		part{"Planned start of the same app", func() (map[string]string, error) {
			if err := d.startApp(ctx); err != nil {
				return nil, err
			}
			got, err := d.again(ctx, before, volume, 2*rowsEach)
			os.RemoveAll(filepath.Join(d.dir, appDir)) // It has secrets, and nothing needs it now.
			return got, err
		}},
		part{"Write more rows after the start", func() (map[string]string, error) { return d.write(ctx, 2*rowsEach+1, 3*rowsEach) }},
		// Last, because the second start takes the socket of the console commands.
		part{"Refuse a second start on the volume in the same container", func() (map[string]string, error) {
			got, err := d.ask(ctx, database, "second start", refuseScript)
			if err != nil {
				return nil, err
			}
			if got["refusal"] != "MP208" || got["code"] != "1" {
				return nil, stop("the image did not refuse the second start with MP208")
			}
			_, err = d.check(ctx, 3*rowsEach)
			return got, err
		}},
	)
}

type part struct {
	name string
	do   func() (map[string]string, error)
}

func (d *Driver) parts(parts ...part) error {
	for _, p := range parts {
		if err := d.step(p.name, p.do); err != nil {
			return err
		}
	}
	return nil
}

// S3 --------------------------------------------------------------------------

const (
	statusScript = "magic-postgres status"
	backupScript = "magic-postgres backup now"
	mark         = "reliability-test"
	openScript   = `rm -f /tmp/hosts; sed -e '/# ` + mark + `$/d' -e 's/^#` + mark + `# //' /etc/hosts >/tmp/hosts; cat /tmp/hosts >/etc/hosts; echo hosts=normal`
	// walScript ends the current change file, and returns its name.
	walScript      = query + `"select 'wal=' || pg_walfile_name(pg_current_wal_insert_lsn())" -c "select 'switched=' || (pg_switch_wal() is not null)"`
	archivedScript = query + `"select 'archived=' || coalesce(last_archived_wal, 'none') from pg_stat_archiver"`
)

// closeScript leads the name of S3 to nowhere, only in this container. It also hides
// an older line for the name.
func closeScript(host string) string {
	return fmt.Sprintf(`{ echo '127.0.0.1 %[1]s # %[2]s'; echo '::1 %[1]s # %[2]s'; sed '/^#/!{/ *%[1]s/s/^/#%[2]s# /}' /etc/hosts; } >/tmp/hosts; cat /tmp/hosts >/etc/hosts; echo hosts=closed`, host, mark)
}

func reachScript(host, port string) string {
	return fmt.Sprintf(`if timeout 10 bash -c '</dev/tcp/%s/%s' 2>/dev/null; then echo s3=open; else echo s3=closed; fi`, host, port)
}

var (
	lastBackup = regexp.MustCompile(`(?m)^Last backup +[0-9]{8}-[0-9]{6}F`)
	lateFiles  = regexp.MustCompile(`(?m)^Changes +([0-9]+) files wait too long for S3`)
	calmFiles  = regexp.MustCompile(`(?m)^Changes +[0-9]+ files wait for S3$`)
	noGaps     = regexp.MustCompile(`(?m)^Gaps +none$`)
	request    = regexp.MustCompile(`(?m)^Your request +(waits since|the backup runs now|done at)?`)
	walFile    = regexp.MustCompile(`^[0-9A-F]{24}\z`)
	// newest and finished have the name of a backup.
	newest   = regexp.MustCompile(`(?m)^Last backup +(\S+), from `)
	finished = regexp.MustCompile(`(?m)^Your request +done at \S+: ([0-9]{8}-[0-9]{6}F(?:_[0-9]{8}-[0-9]{6}[DI])?)$`)
	safeNow  = regexp.MustCompile(`(?m)^Protection +Protected\.`)
)

func (d *Driver) status(ctx context.Context, what string, done func(string) (bool, error)) error {
	return d.until(ctx, d.Time.Ready, what, func() (bool, error) {
		out, err := d.inside(ctx, database, "status", statusScript)
		if err != nil {
			return false, err
		}
		return done(out)
	})
}

func (d *Driver) outage(ctx context.Context) error {
	var endpoint, key, wal string
	facts := func(k, v string) map[string]string { return map[string]string{k: v} }
	return d.parts(
		part{"Create one zone without a pull zone", func() (_ map[string]string, err error) {
			endpoint, key, err = d.zone(ctx)
			return facts("zone", d.book.Zone.ID), err
		}},
		part{"Deploy one private app with backups", func() (map[string]string, error) {
			err := d.deploy(ctx, endpoint, map[string]string{"SECRET_S3_SECRET_KEY": key})
			os.RemoveAll(filepath.Join(d.dir, appDir))
			if err == nil {
				err = d.ready(ctx, database)
			}
			if err == nil {
				err = d.status(ctx, "first backup", func(s string) (bool, error) { return lastBackup.MatchString(s) && calmFiles.MatchString(s), nil })
			}
			return facts("volume", d.book.App.Volume), err
		}},
		part{"Write rows", func() (map[string]string, error) { return d.write(ctx, 1, rowsEach) }},
		part{"Close S3 in the container", func() (map[string]string, error) {
			return facts("s3", "closed"), d.closeS3(ctx, endpoint)
		}},
		part{"Write rows during the outage", func() (map[string]string, error) {
			got, err := d.write(ctx, rowsEach+1, 2*rowsEach)
			if err != nil {
				return nil, err
			}
			wal, err = d.endFile(ctx)
			got["wal"] = wal
			return got, err
		}},
		part{"The status shows the outage, and writes continue", func() (map[string]string, error) {
			files := ""
			if err := d.status(ctx, "late change files in the status", func(s string) (bool, error) {
				m := lateFiles.FindStringSubmatch(s)
				if m != nil {
					files = m[1]
				}
				return m != nil, nil
			}); err != nil {
				return nil, err
			}
			got, err := d.write(ctx, 2*rowsEach+1, 3*rowsEach)
			if err == nil {
				got["files_wait"], err = files, d.reach(ctx, endpoint, "closed")
			}
			return got, err
		}},
		part{"Open S3. All change files arrive, without a gap", func() (map[string]string, error) {
			if err := d.openS3(ctx, endpoint); err != nil {
				return nil, err
			}
			archived, err := d.arrives(ctx, wal)
			if err != nil {
				return nil, err
			}
			return facts("archived", archived), d.status(ctx, "normal status", func(s string) (bool, error) {
				return calmFiles.MatchString(s) && noGaps.MatchString(s), nil
			})
		}},
		part{"Make a new backup after the outage", func() (map[string]string, error) {
			if _, err := d.backup(ctx); err != nil {
				return nil, err
			}
			return d.check(ctx, 3*rowsEach)
		}},
	)
}

// repeat tries a script again that can run more than one time, because a session of the console
// can close too early.
func (d *Driver) repeat(ctx context.Context, label, script string) (got map[string]string, err error) {
	return got, d.until(ctx, d.Time.Ready, "answer: "+label, func() (bool, error) {
		got, err = d.ask(ctx, database, label, script)
		return true, err
	})
}

func (d *Driver) reach(ctx context.Context, endpoint, want string) error {
	name, port := address(endpoint)
	got, err := d.repeat(ctx, "reach S3", reachScript(name, port))
	if err == nil && got["s3"] != want {
		err = stop("S3 is " + got["s3"] + " in the container, and not " + want)
	}
	return err
}

func (d *Driver) closeS3(ctx context.Context, endpoint string) error {
	if err := d.reach(ctx, endpoint, "open"); err != nil {
		return err
	}
	name, _ := address(endpoint)
	if _, err := d.repeat(ctx, "close S3", closeScript(name)); err != nil {
		return err
	}
	return d.reach(ctx, endpoint, "closed")
}

func (d *Driver) openS3(ctx context.Context, endpoint string) error {
	if _, err := d.repeat(ctx, "open S3", openScript); err != nil {
		return err
	}
	return d.reach(ctx, endpoint, "open")
}

// endFile ends the current change file, and returns its name.
func (d *Driver) endFile(ctx context.Context) (string, error) {
	got, err := d.ask(ctx, database, "end the change file", walScript)
	if err == nil && !walFile.MatchString(got["wal"]) {
		err = platform.Plain("the name of the change file is not known")
	}
	return got["wal"], err
}

// arrives waits until the change file is in S3, and returns the last one there.
func (d *Driver) arrives(ctx context.Context, wal string) (archived string, err error) {
	return archived, d.until(ctx, d.Time.Ready, "change file "+wal+" in S3", func() (bool, error) {
		got, err := d.ask(ctx, database, "archive", archivedScript)
		archived = got["archived"]
		return walFile.MatchString(archived) && archived >= wal, err
	})
}

// backup asks for a backup, waits for its end, and returns its name.
func (d *Driver) backup(ctx context.Context) (name string, err error) {
	if _, err := d.inside(ctx, database, "backup now", backupScript); err != nil {
		return "", err
	}
	err = d.status(ctx, "requested backup", func(s string) (bool, error) {
		switch m := request.FindStringSubmatch(s); {
		case m == nil:
			return false, platform.Plain("the status has no request")
		case m[1] == "":
			return false, stop("the requested backup failed")
		case m[1] != "done at":
			return false, nil
		}
		m := finished.FindStringSubmatch(s)
		if m == nil {
			return false, stop("the name of the requested backup is not known")
		}
		name = m[1]
		return true, nil
	})
	return name, err
}

// Zone creates the zone in the ledger of a different package, and returns its
// credentials. The folder dir has the form of this package, so Cleanup works there.
func (d *Driver) Zone(ctx context.Context, dir string, book *Ledger) (endpoint, key string, err error) {
	d.dir, d.book = dir, book
	return d.zone(ctx)
}

// Protected proves for the app of a different package that the backups work now: a new
// change file arrives, a new backup is complete, and the status shows "Protected".
func (d *Driver) Protected(ctx context.Context, dir string, book *Ledger) (map[string]string, error) {
	d.dir, d.book = dir, book
	before := ""
	if err := d.status(ctx, "first backup", func(s string) (bool, error) {
		m := newest.FindStringSubmatch(s)
		if m != nil {
			before = m[1]
		}
		return m != nil, nil
	}); err != nil {
		return nil, err
	}
	wal, err := d.endFile(ctx)
	if err != nil {
		return nil, err
	}
	archived, err := d.arrives(ctx, wal)
	if err != nil {
		return nil, err
	}
	name, err := d.backup(ctx)
	if err != nil {
		return nil, err
	}
	if name <= before { // The names have the time.
		return nil, stop("the requested backup is not a new one")
	}
	return map[string]string{"wal": wal, "archived": archived, "backup_before": before, "backup": name},
		d.status(ctx, "status Protected without a gap", func(s string) (bool, error) {
			return safeNow.MatchString(s) && calmFiles.MatchString(s) && noGaps.MatchString(s), nil
		})
}

// zone creates the zone of the run, and returns its credentials.
func (d *Driver) zone(ctx context.Context) (endpoint, key string, err error) {
	args, err := d.command(platform.CreateZone, d.book.Zone)
	if err != nil {
		return "", "", err
	}
	if err := d.create(ctx, d.book.Zone, emptyDir, args); err != nil {
		return "", "", err
	}
	if err := d.isolated(ctx); err != nil {
		return "", "", err
	}
	return d.credentials(ctx)
}

func address(endpoint string) (name, port string) {
	name, port, _ = strings.Cut(endpoint, ":")
	if port == "" {
		port = "443"
	}
	return name, port
}

// isolated proves the region of the zone, and that it has no pull zone.
func (d *Driver) isolated(ctx context.Context) error {
	reply, err := d.read(ctx, platform.ListZones, &Resource{})
	if err != nil {
		return err
	}
	var zones []struct {
		ID        jsontext.Value    `json:"Id"`
		Region    string            `json:"Region"`
		PullZones *[]jsontext.Value `json:"PullZones"`
	}
	if json.Unmarshal(reply.Out, &zones) != nil {
		return platform.Plain("the list of the zones does not have the known form")
	}
	for _, z := range zones {
		if strings.Trim(string(z.ID), `"`) == d.book.Zone.ID {
			if z.Region != region || z.PullZones == nil || len(*z.PullZones) > 0 {
				return platform.Plain("the zone has a different region, or there is no proof that it has no pull zone")
			}
			return nil
		}
	}
	return platform.Plain("the zone is not in the list")
}

var (
	usable    = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{8,200}\z`)
	localPort = regexp.MustCompile(`^` + regexp.QuoteMeta(s3Host) + `:[0-9]{1,5}\z`)
)

// credentials lets the CLI save the password in a private file, reads the file as
// text, and deletes it.
func (d *Driver) credentials(ctx context.Context) (endpoint, key string, err error) {
	path := filepath.Join(d.dir, keyDir)
	if err := os.Mkdir(path, 0o700); err != nil {
		return "", "", err
	}
	defer os.RemoveAll(path)
	file := filepath.Join(path, ".env")
	if err := os.WriteFile(file, nil, 0o600); err != nil { // The CLI keeps the mode.
		return "", "", err
	}
	if err := d.change(ctx, keyDir, []string{"storage", "zones", "credentials", d.book.Zone.ID, "--connection", "s3", "--save-env",
		"--profile", d.book.Config.Profile, "--output", "json"}); err != nil {
		return "", "", err
	}
	unknown := platform.Plain("the file .env does not have the known form for this zone")
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() > 64<<10 {
		return "", "", unknown
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return "", "", unknown
	}
	values := map[string]string{}
	for line := range strings.Lines(string(text)) {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		name, value, _ := strings.Cut(line, "=")
		if len(value) > 1 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		values[name] = value
	}
	if key = values[d.Shape.Secret]; !usable.MatchString(key) {
		return "", "", unknown
	}
	d.secrets = append(d.secrets, key)
	endpoint, https := strings.CutPrefix(values[d.Shape.Endpoint], "https://")
	local := d.Class != ClassPlatform && localPort.MatchString(endpoint)
	if !https || endpoint != s3Host && !local || len(values) != 4 || values[d.Shape.Bucket] != d.book.Zone.Name || values[d.Shape.Region] != strings.ToLower(region) {
		return "", "", unknown
	}
	return endpoint, key, nil
}

// Sidecar ---------------------------------------------------------------------

// login is a script for the second container. It never shows the text of psql.
func login(password string) string {
	return password + ` psql -XAtqw -P pager=off -h localhost -p 5432 -U postgres -d postgres -c "select 'system_id=' || system_identifier from pg_control_system()"`
}

func denied(password, text string) string {
	return `if out=$(LC_ALL=C ` + login(password) + ` 2>&1); then echo login=open; else case $out in *"` + text + `"*) echo login=denied;; *) echo login=unknown;; esac; fi`
}

const (
	goodLogin = `PGPASSWORD="$CLIENT_PASSWORD"`
	// addressScript tries the addresses of the pod, where Postgres must not listen.
	addressScript = `n=0; for ip in $(hostname -I); do n=$((n+1)); case $ip in *:*) continue;; esac; ` +
		`if timeout 5 bash -c "</dev/tcp/$ip/5432" 2>/dev/null; then echo address=open; exit 0; fi; done; [ $n -gt 0 ]; echo address=closed`
)

func (d *Driver) sidecar(ctx context.Context) error {
	var id string
	return d.parts(
		part{"Deploy one private app with two containers", func() (map[string]string, error) {
			err := d.deploy(ctx, "", nil)
			os.RemoveAll(filepath.Join(d.dir, appDir))
			for _, c := range []string{database, client} {
				if err == nil {
					err = d.ready(ctx, c)
				}
			}
			return map[string]string{"app": d.book.App.ID, "volume": d.book.App.Volume}, err
		}},
		part{"Write rows", func() (map[string]string, error) {
			got, err := d.write(ctx, 1, rowsEach)
			id = got["system_id"]
			return got, err
		}},
		part{"The second container logs in with the password", func() (map[string]string, error) {
			got, err := d.ask(ctx, client, "login", login(goodLogin))
			if err == nil && got["system_id"] != id {
				err = stop("the second container reached a different database")
			}
			return got, err
		}},
		part{"A wrong password and no password are refused", func() (map[string]string, error) {
			for label, script := range map[string]string{
				"wrong password": denied("PGPASSWORD=wrong", "password authentication failed"),
				"no password":    denied("PGPASSWORD=", "no password supplied"),
			} {
				got, err := d.ask(ctx, client, label, script)
				if err != nil {
					return nil, err
				}
				if got["login"] != "denied" {
					return nil, stop(label + ": the login is " + got["login"] + ", and not denied")
				}
			}
			return map[string]string{"login": "denied"}, nil
		}},
		part{"Postgres does not listen on the address of the pod", func() (map[string]string, error) {
			got, err := d.ask(ctx, client, "address of the pod", addressScript)
			if err == nil && got["address"] != "closed" {
				err = stop("Postgres listens on the address of the pod")
			}
			return got, err
		}},
		part{"The app still has no public endpoint", func() (map[string]string, error) {
			return map[string]string{"endpoints": "0", "checked_at": time.Now().UTC().Format("2006-01-02T15:04:05Z")}, d.live(ctx)
		}},
	)
}
