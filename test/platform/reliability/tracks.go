package reliability

import (
	"cmp"
	"context"
	"crypto/md5"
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
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/outage"
)

// notProven is in each plan and each result.
func notProven(c Config) []string {
	list := []string{
		"Automatic takeover: the image does not have it. An empty volume with a backup refuses to start without the approval of an operator.",
		"Fencing: a stopped app and a free volume do not prove that no old writer exists.",
		"A sudden loss of the container, the volume, or the computer.",
		"A clean stop: MP215 is only in the log, and the test does not read the log.",
	}
	switch c.Track {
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
		list = append(list[:3:3], "The correction of the folder in the dashboard.")
		if c.Case != "" {
			return append(list, "Files that a customer wrote: a command in the container fills the volume before the image starts.")
		}
		return append(list, "A volume in a wrong folder that has files or a database: the cases database and files have it.")
	case Events:
		if c.deletes() {
			list = []string{
				"The age of the backups. A local container made them with a wrong clock. Only the deletion has the correct clock.",
				"A deletion after 14 real days, with constant writes, or with many files.",
			}
			switch c.Case {
			case AfterRestore:
				list = append(list, "The restore on the platform. The image did it in the local container, with an approval. After a new restore, the image deletes nothing for 14 days.")
			case AfterInterruption:
				list = append(list, "The interruption on the platform. The image died in the local container, in the middle of its deletion.",
					"The deletion after the next backup. TestProduct in test/platform/retention has it, with a stand-in for S3.")
			case LostFile:
				list = append(list, "A loss of a file by Bunny Storage. A command in the container deletes the file while the backup tool waits.")
			}
			return list
		}
		return []string{
			"The events backups_kept and deletion_wrong. The cases after-interruption and lost-file have them.",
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
		return append(list, "The app of a customer. The same image stands in for it.", "Access from other apps, and a connection from outside.")
	}
}

// The database ----------------------------------------------------------------

// marks is the word of this tool around the output of each script.
const marks = base.Marks("reliability")

var begin, framed = marks.Begin(), marks.Frame

const (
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

var field = regexp.MustCompile(`^([a-z_0-9]+)=([0-9A-Za-z_.:-]{1,80})\z`)

// inside runs a fixed script in a container, and returns its output. The marks prove
// that the output is complete. The error never has the output.
func (d *Driver) inside(ctx context.Context, container, label, script string) (string, error) {
	text, err := d.long(ctx, d.Time.Call, container, label, script)
	if err != nil {
		return "", err
	}
	return text, nil
}

// maxCommand is the limit for one script. The CLI accepts less, so base.Process sends a long
// script in parts. This limit keeps the number of the parts small. A quote needs 4 characters.
const maxCommand = 3900

func tooLong(script string) bool { return len(script)+3*strings.Count(script, "'") > maxCommand }

// long is inside with a different time limit. After a command that did not end
// normally, it returns the output until there together with the error.
func (d *Driver) long(ctx context.Context, limit time.Duration, container, label, script string) (string, error) {
	if tooLong(framed(script)) {
		return "", stop(label + ": the command is too long")
	}
	out, ended, err := d.Inside(ctx, d.owner(container), container, marks, limit, label, script)
	if !ended && d.odd != nil {
		d.odd.Add(1)
	}
	return out, err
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
		if m == nil || values[m[1]] != "" || d.Leaks(line) {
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
	return d.Until(ctx, d.Time.Ready, "answer of the database in "+container, func() (bool, error) {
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
	if got["rows"] != strconv.Itoa(rows) || got["sum"] != sum(d.Book.Run, rows) {
		return got, stop("ROWS ARE LOST OR CHANGED")
	}
	if got["system_id"] == "" || got["started"] == "" {
		return got, platform.Plain("the facts are not complete")
	}
	return got, nil
}

// write sends rows one time. After a lost answer, only the rows decide.
func (d *Driver) write(ctx context.Context, from, to int) (map[string]string, error) {
	_, sent := d.ask(ctx, database, "write", writeScript(d.Book.Run, from, to))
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
	err = d.Until(ctx, d.Time.Ready, "new start of the database", func() (bool, error) {
		if err := d.live(ctx); err != nil {
			return false, err
		}
		if got, err = d.check(ctx, rows); err != nil {
			return false, err
		}
		if got["system_id"] != before["system_id"] || d.Book.App.Volume != volume {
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
	got["volume"], got["pod"] = d.Book.App.Volume, d.Book.App.Pod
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
			volume = d.Book.App.Volume
			return map[string]string{"app": d.Book.App.ID, "volume": volume}, d.ready(ctx, database)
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
		if p.do == nil { // The case does not have it.
			continue
		}
		if err := d.step(p.name, p.do); err != nil {
			return err
		}
	}
	return nil
}

// S3 --------------------------------------------------------------------------

// The outage is a shared check with the tool update. These are its short names.
const (
	statusScript = outage.StatusScript
	backupScript = outage.BackupScript
	openScript   = outage.OpenScript
	walScript    = outage.EndFileScript
)

var (
	closeScript, reachScript, address = outage.CloseScript, outage.ReachScript, outage.Address

	lateFiles, calmFiles, noGaps, safeNow = outage.LateFiles, outage.CalmFiles, outage.NoGaps, outage.SafeNow

	lastBackup = regexp.MustCompile(`(?m)^Last backup +[0-9]{8}-[0-9]{6}F`)
)

func (d *Driver) s3() outage.Database {
	return outage.Database{
		Text: func(ctx context.Context, label, script string) (string, error) {
			return d.inside(ctx, database, label, script)
		},
		Values: func(ctx context.Context, label, script string) (map[string]string, error) {
			return d.ask(ctx, database, label, script)
		},
		Until: func(ctx context.Context, what string, look func() (bool, error)) error {
			return d.Until(ctx, d.Time.Ready, what, look)
		},
	}
}

func (d *Driver) repeat(ctx context.Context, label, script string) (map[string]string, error) {
	return d.s3().Repeat(ctx, label, script)
}

func (d *Driver) status(ctx context.Context, what string, done func(string) (bool, error)) error {
	return d.s3().Status(ctx, what, done)
}

func (d *Driver) reach(ctx context.Context, endpoint, want string) error {
	return d.s3().Reach(ctx, endpoint, want)
}

func (d *Driver) closeS3(ctx context.Context, endpoint string) error {
	return d.s3().Close(ctx, endpoint)
}

func (d *Driver) openS3(ctx context.Context, endpoint string) error {
	return d.s3().Open(ctx, endpoint)
}

func (d *Driver) endFile(ctx context.Context) (string, error) { return d.s3().EndFile(ctx) }

func (d *Driver) arrives(ctx context.Context, wal string) (string, error) {
	return d.s3().Arrives(ctx, wal)
}

func (d *Driver) backup(ctx context.Context) (string, error) { return d.s3().Backup(ctx) }

func (d *Driver) outage(ctx context.Context) error {
	var endpoint, key, wal string
	facts := func(k, v string) map[string]string { return map[string]string{k: v} }
	return d.parts(
		part{"Create one zone without a pull zone", func() (_ map[string]string, err error) {
			endpoint, key, err = d.NewZone(ctx)
			return facts("zone", d.Book.Zone.ID), err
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
			return facts("volume", d.Book.App.Volume), err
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

// Sidecar ---------------------------------------------------------------------

// inApp connects from the second container. A script never shows its errors.
const inApp = ` psql -XAtqw -P pager=off -h localhost -p 5432 -U postgres -d postgres -c `

func login(password string) string {
	return password + inApp + `"select 'system_id=' || system_identifier from pg_control_system()"`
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

// States of a connection in the app. Postgres itself tells the first two.
const (
	withTLS    = "tls"
	withoutTLS = "no-tls"
	hasNoTLS   = "server-has-no-tls"
	needsTLS   = "server-needs-tls"
)

// stateScript asks for the real state of a connection with this sslmode.
func stateScript(mode string) string {
	return `if out=$(LC_ALL=C PGSSLMODE=` + mode + ` ` + goodLogin + inApp + `"select case when ssl then '` + withTLS + `' else '` + withoutTLS + `' end from pg_stat_ssl where pid = pg_backend_pid()" 2>&1); ` +
		`then echo "state=$out"; else case $out in *"server does not support SSL"*) echo state=` + hasNoTLS + `;; *", no encryption"*) echo state=` + needsTLS + `;; *) echo state=unknown;; esac; fi`
}

// states records both states before it compares them, so a failed step has both too.
func (d *Driver) states(ctx context.Context) (map[string]string, error) {
	facts, problems := map[string]string{}, []error{}
	want := map[string]string{"require": hasNoTLS, "disable": withoutTLS}
	if d.Book.Config.Case == PublicPort {
		want = map[string]string{"require": withTLS, "disable": needsTLS}
	}
	for _, mode := range []string{"require", "disable"} {
		got, err := d.ask(ctx, client, "sslmode="+mode, stateScript(mode))
		if err != nil {
			return facts, err
		}
		state := cmp.Or(got["state"], "missing")
		if facts["sslmode_"+mode] = state; state != want[mode] {
			problems = append(problems, stop("sslmode="+mode+": the state is "+state+", and not "+want[mode]))
		}
	}
	return facts, errors.Join(problems...)
}

func (d *Driver) sidecar(ctx context.Context) error {
	var id string
	address := part{"Postgres does not listen on the address of the pod", func() (map[string]string, error) {
		got, err := d.ask(ctx, client, "address of the pod", addressScript)
		if err == nil && got["address"] != "closed" {
			err = stop("Postgres listens on the address of the pod")
		}
		return got, err
	}}
	end, endpoints := "The app still has no public endpoint", "0"
	if d.Book.Config.Case == PublicPort { // Then Postgres listens on all addresses.
		address, end, endpoints = part{}, "Still only port 5432 is public", "1"
	}
	return d.parts(
		part{"Deploy one private app with two containers", func() (map[string]string, error) {
			err := d.deploy(ctx, "", nil)
			os.RemoveAll(filepath.Join(d.dir, appDir))
			for _, c := range []string{database, client} {
				if err == nil {
					err = d.ready(ctx, c)
				}
			}
			return map[string]string{"app": d.Book.App.ID, "volume": d.Book.App.Volume}, err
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
		part{"The state of TLS in the app is the planned one", func() (map[string]string, error) { return d.states(ctx) }},
		address,
		part{end, func() (map[string]string, error) {
			return map[string]string{"endpoints": endpoints, "checked_at": time.Now().UTC().Format("2006-01-02T15:04:05Z")}, d.live(ctx)
		}},
	)
}
