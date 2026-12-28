package reliability

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/check"
	"github.com/BunnyWay/magic-postgres/test/platform"
)

// The track events has one app. A loop in its container starts the image, and waits after
// each end. So the test can change the volume or the settings between two starts, and the
// platform does not wait longer after each end. The files of the loop are in /tmp.

// eventsCommand sends only the first line of each message to the log of the platform. The complete
// log in /tmp has the approvals and the generated password. It closes S3 before the first start. The platform replaces $(NAME) in a command,
// so it must not have this form.
func eventsCommand(endpoint string) []string {
	name, _ := address(endpoint)
	return []string{"tini", "--", "bash", "-c", closeScript(name) + `; touch /tmp/settings; while :; do ` +
		`if [ -e /tmp/hold ]; then sleep 0.5; continue; fi; : >/tmp/log; ` +
		`(set -a; . /tmp/settings; exec magic-postgres postgres) > >(tee -a /tmp/log | grep --line-buffered -E "^\[magic\] [A-Z]+ MP[0-9]+: ") 2>&1 & p=$!; echo $p >/tmp/pid; ` +
		`c=0; wait $p || c=$?; sleep 1; echo $c >/tmp/code; touch /tmp/hold; done`}
}

const (
	volumeRoot = "/var/lib/postgresql"
	// stopScript ends the image like the platform. It can repeat.
	stopScript  = `[ -e /tmp/hold ] || kill -TERM $(cat /tmp/pid); echo asked=yes`
	crashScript = `[ -e /tmp/hold ] || kill -KILL $(head -n 1 $PGDATA/postmaster.pid); echo crashed=yes`
	// emptyVolume deletes the database of the test.
	emptyVolume = `find ` + volumeRoot + ` -mindepth 1 -maxdepth 1 ! -name lost+found -exec rm -rf {} +`
	// alpineVolume copies the files of a server with the Alpine image. Its indexes have a different order.
	alpineVolume = `PGOPTIONS='-c client_min_messages=error' psql -Xqw -P pager=off -v ON_ERROR_STOP=1 -h 127.0.0.1 -p ` + alpinePort + ` -U postgres -c "drop table if exists customers" ` +
		`-c "create table customers (name text)" -c "create index by_name on customers (name)"; ` + emptyVolume + `; ` +
		`install -d -o postgres -g postgres -m 700 $PGDATA; gosu postgres pg_basebackup -h 127.0.0.1 -p ` + alpinePort + ` -U postgres -D $PGDATA -c fast`
	orderScript = `grep -q 'public\.by_name' /tmp/log; if grep -q ' MP201: ' /tmp/log; then echo database=open; else echo database=closed; fi`
	// intervalScript reads what BACKUP_INTERVAL changes.
	intervalScript = query + `"select 'interval=' || setting from pg_settings where name = 'archive_timeout'"`

	// takeApproval reads the approval from the log. It never leaves the container.
	takeApproval = `grep -oE 'RESTORE_APPROVAL=[A-Za-z0-9_/-]+' /tmp/log | head -n 1 >/tmp/approval; [ -s /tmp/approval ]`
	// begunScript waits for the begin of a restore, and then acts until the image ends.
	begunScript = `for i in $(seq 450); do if grep -q ' MP406: ' /tmp/log; then break; fi; sleep 0.1; done; `
	breakScript = begunScript + `for i in $(seq 300); do if [ -e /tmp/hold ]; then break; fi; pkill -KILL -x pgbackrest || true; sleep 0.1; done; echo broken=yes`
	haltScript  = begunScript + stopScript
	// noSettings removes each setting of the app.
	noSettings = `unset POSTGRES_PASSWORD BACKUPS BACKUP_NAME BACKUP_PASSPHRASE BACKUP_INTERVAL S3_ENDPOINT S3_BUCKET S3_SECRET_KEY WEBHOOK_URL`

	// The volume in MB, and the free space that the image protects. See internal/backup/space.go.
	spaceScript = `v=` + volumeRoot + `; free=$(($(stat -f -c '%a * %S' $v) / 1048576)); total=$(($(stat -f -c '%b * %S' $v) / 1048576)); ` +
		`floor=$((total / 10 > 256 ? total / 10 : 256)); if [ $floor -gt $((total / 4)) ]; then floor=$((total / 4)); fi; `
	// fillScript leaves three quarters of the protected space free.
	fillScript = spaceScript + `n=$((free - floor * 3 / 4)); if [ $n -gt 0 ]; then fallocate -l $((n * 1048576)) $v/filler; fi; ` +
		`echo total_mb=$total; echo free_mb=$(($(stat -f -c '%a * %S' $v) / 1048576))`
	freeScript = `rm -f ` + volumeRoot + `/filler; echo filler=gone`
	loadScript = query + `"select 'load=' || count(pg_logical_emit_message(false, 'load', repeat('x', 1000000))::text) from generate_series(1, 90)"`

	certificates = `rm -rf /tmp/tls; mkdir /tmp/tls; cd /tmp/tls; make() { openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes ` +
		`-subj /CN=db.example.com -addext subjectAltName=DNS:db.example.com -not_after $(date -u -d "+$2 seconds" +%Y%m%d%H%M%SZ) -keyout $1.key -out $1.pem 2>/dev/null; }; ` +
		`make short 100; make long 86400; cp short.pem server.pem; cp short.key server.key`
	// wrongPair gives the image a certificate that does not fit the key.
	wrongPair = `for i in $(seq 450); do if grep -q ' MP201: ' /tmp/log; then break; fi; sleep 0.1; done; cp /tmp/tls/long.pem /tmp/tls/server.pem; echo pair=wrong`
	rightPair = `cp /tmp/tls/long.key /tmp/tls/server.key; echo pair=right`

	// generatedScript uses the generated password from the log, and a wrong one.
	generatedScript = `u=$(grep -oE 'postgres://[^ ]+' /tmp/log | head -n 1); [ -n "$u" ]; psql -XAtqw -P pager=off "$u" -c "select 'login=good'"; ` +
		`if out=$(LC_ALL=C PGPASSWORD=wrong psql -XAtqw -h localhost -U postgres -c 'select 1' 2>&1); then echo wrong=open; else case $out in *"password authentication failed"*) echo wrong=denied;; *) echo wrong=unknown;; esac; fi`
	namesScript = `psql -XAtqw -P pager=off -U shop -d orders -c "select 'user=' || current_user" -c "select 'database=' || current_database()"`
)

// phaseScript changes the volume and the settings, and starts the image again. settings is
// for double quotes. A second call for the same phase does nothing.
func phaseScript(name, before, settings string) string {
	return fmt.Sprintf(`if [ "$(cat /tmp/phase 2>/dev/null || true)" != %[1]s ]; then [ -e /tmp/hold ]; %[2]s; echo "%[3]s" >/tmp/settings; : >/tmp/log; echo %[1]s >/tmp/phase; rm -f /tmp/hold; fi; echo phase=%[1]s`,
		name, before, settings)
}

// imageScript tells if the image ended, and which of the codes its log has since its start.
func imageScript(codes []string) string {
	return `if [ -e /tmp/hold ]; then echo code=$(cat /tmp/code); else echo code=runs; fi; for c in ` + strings.Join(codes, " ") +
		`; do if grep -qE "^\[magic\] [A-Z]+ $c: " /tmp/log; then echo seen_$(echo $c | tr A-Z a-z)=yes; fi; done`
}

const runs = "runs"

// logged waits until the log has all codes, and the image runs, or ended with the exit code.
func (s *soaking) logged(ctx context.Context, code string, codes ...string) error {
	return s.Until(ctx, s.Time.Ready, "code "+code+" with "+strings.Join(codes, ", ")+" in the log", func() (bool, error) {
		got, err := s.ask(ctx, database, "look at the image", imageScript(codes))
		if err == nil && code == runs && got["code"] != runs {
			return false, stop("the image ended with the code " + got["code"])
		}
		return got["code"] == code && !slices.ContainsFunc(codes, func(c string) bool { return got["seen_"+strings.ToLower(c)] != "yes" }), err
	})
}

// restart stops the image if it runs, and starts it again.
func (s *soaking) restart(ctx context.Context, name, before, settings, code string, codes ...string) error {
	if _, err := s.repeat(ctx, "stop the image", stopScript); err != nil {
		return err
	}
	if err := s.Until(ctx, s.Time.Ready, "end of the image", func() (bool, error) {
		got, err := s.ask(ctx, database, "look at the image", imageScript([]string{starts}))
		return got["code"] != runs, err
	}); err != nil {
		return err
	}
	if _, err := s.repeat(ctx, "phase "+name, phaseScript(name, before, settings)); err != nil {
		return err
	}
	if code == "" { // The caller looks.
		return nil
	}
	return s.logged(ctx, code, codes...)
}

// hears waits for events after the first known ones. Each one is NAME CODE.
func (s *soaking) hears(ctx context.Context, known int, want ...string) (map[string]string, error) {
	facts := map[string]string{}
	return facts, s.Until(ctx, s.Time.Ready, "events "+strings.Join(want, ", "), func() (bool, error) {
		if err := s.collect(ctx); err != nil {
			return false, err
		}
		missing := []string{}
		for _, w := range want {
			name, code, _ := strings.Cut(w, " ")
			if s.arrived(known, name, code) {
				facts[name] = code
			} else {
				missing = append(missing, w)
			}
		}
		if len(missing) > 0 {
			return false, platform.Plain("these events did not arrive yet: " + strings.Join(missing, ", "))
		}
		return true, nil
	})
}

// prepareExtensions installs all extensions with their test data. Some of them are a part of
// an earlier one, so the order of the names is good. Each command can repeat after a lost answer,
// because a part is one transaction.
func (s *soaking) prepareExtensions(ctx context.Context) error {
	for part := range slices.Chunk(check.ExtensionNames(), 8) {
		text := "\\set ON_ERROR_STOP on\nset client_min_messages = error;\nbegin;\n"
		for _, name := range part {
			prepare, _ := check.ExtensionSQL(name)
			text += prepare
		}
		done := `select 'installed=' || count(*) from pg_extension where extname in ('` + strings.Join(part, "', '") + "');\n"
		if err := s.Until(ctx, s.Time.Ready, "extensions "+part[0]+" to "+part[len(part)-1], func() (bool, error) {
			out, err := s.orders().SQL(ctx, s.Time.Change, "installed extensions", "\\pset format unaligned\n\\pset tuples_only on\n"+done)
			if err != nil || strings.Contains(out, fmt.Sprintf("installed=%d\n", len(part))) {
				return err == nil, err
			}
			_, err = s.orders().SQL(ctx, s.Time.Change, "install extensions", text+"commit;\n")
			return false, err
		}); err != nil {
			return err
		}
	}
	return nil
}

// askExtensions asks each extension its question, without table scans.
func (s *soaking) askExtensions(ctx context.Context) (map[string]string, error) {
	names := check.ExtensionNames()
	good := 0
	for part := range slices.Chunk(names, 12) {
		text := "\\set ON_ERROR_STOP off\n\\pset format unaligned\n\\pset tuples_only on\nset enable_seqscan = off;\n"
		for _, name := range part {
			_, correct := check.ExtensionSQL(name)
			text += "select 'answer=" + name + "=' || " + correct + "::text;\n"
		}
		var out string
		if err := s.Until(ctx, s.Time.Ready, "answers of the extensions", func() (_ bool, err error) {
			out, err = s.orders().SQL(ctx, s.Time.Change, "questions to the extensions", text)
			return true, err
		}); err != nil {
			return nil, err
		}
		for _, name := range part {
			if !strings.Contains(out, "answer="+name+"=true\n") {
				return nil, stop("the extension " + name + " does not give the known answer")
			}
			good++
		}
	}
	// The image must have no extension without a question.
	out, err := s.orders().SQL(ctx, s.Time.Call, "available extensions", "\\pset format unaligned\n\\pset tuples_only on\nselect 'available=' || count(*) from pg_available_extensions where name !~ '^postgis.*-3$';\n")
	if err == nil && !strings.Contains(out, fmt.Sprintf("available=%d\n", len(names))) {
		err = stop("the image has a different number of extensions than the list of the questions")
	}
	return map[string]string{"extensions": strconv.Itoa(good)}, err
}

func (d *Driver) allEvents(ctx context.Context) error {
	d.Time.Poll = min(d.Time.Poll, 3*time.Second)
	s := &soaking{Driver: d}
	var endpoint, key, url string
	var before map[string]string
	const settle = 3 * rowsEach
	facts := func(k, v string) map[string]string { return map[string]string{k: v} }
	// same proves the database after a new start.
	same := func(rows int) (map[string]string, error) {
		if err := d.ready(ctx, database); err != nil {
			return nil, err
		}
		got, err := d.check(ctx, rows)
		if err == nil && got["system_id"] != before["system_id"] {
			err = stop("this is a different database")
		}
		return got, err
	}
	refused := func(name, before, settings, code, event string) part {
		return part{"The image refuses: " + name, func() (map[string]string, error) {
			known := len(s.events)
			if err := s.restart(ctx, name, before, settings, "1", code); err != nil {
				return nil, err
			}
			return s.hears(ctx, known, event+" "+code)
		}}
	}
	return d.parts(
		part{"Create one zone without a pull zone", func() (_ map[string]string, err error) {
			endpoint, key, err = d.NewZone(ctx)
			return facts("zone", d.Book.Zone.ID), err
		}},
		part{"Start the receiver of the webhook", func() (_ map[string]string, err error) {
			url, err = d.receive(ctx)
			return facts("app", d.Book.Hook.ID), err
		}},
		part{"The first start waits, because S3 is closed", func() (map[string]string, error) {
			err := d.deploy(ctx, endpoint, map[string]string{"SECRET_S3_SECRET_KEY": key, "SECRET_WEBHOOK_URL": url})
			os.RemoveAll(filepath.Join(d.dir, appDir))
			if err != nil {
				return nil, err
			}
			return s.hears(ctx, 0, "start_waits MP305")
		}},
		part{"S3 opens, and the start continues", func() (map[string]string, error) {
			known := len(s.events)
			if err := d.openS3(ctx, endpoint); err != nil {
				return nil, err
			}
			got, err := s.hears(ctx, known, "database_ready MP201")
			if err != nil {
				return nil, err
			}
			return got, d.status(ctx, "first backup", func(s string) (bool, error) { return lastBackup.MatchString(s) && calmFiles.MatchString(s), nil })
		}},
		part{"The receiver gets the test of the webhook", func() (map[string]string, error) { return s.testWebhook(ctx) }},
		part{"Write rows", func() (got map[string]string, err error) {
			if got, err = d.repeat(ctx, "interval of the changes", intervalScript); err == nil && got["interval"] != "5" {
				err = stop("the database does not use BACKUP_INTERVAL")
			}
			if err != nil {
				return nil, err
			}
			before, err = d.write(ctx, 1, rowsEach)
			return before, err
		}},
		part{"Install all extensions, and ask each one", func() (map[string]string, error) {
			if err := s.prepareExtensions(ctx); err != nil {
				return nil, err
			}
			return s.askExtensions(ctx)
		}},
		part{"Postgres crashes", func() (map[string]string, error) {
			known := len(s.events)
			if _, err := d.repeat(ctx, "crash", crashScript); err != nil {
				return nil, err
			}
			if err := s.logged(ctx, "1", "MP212"); err != nil {
				return nil, err
			}
			return s.hears(ctx, known, "database_stopped MP212")
		}},
		part{"After the crash, each extension gives its answer again", func() (map[string]string, error) {
			if err := s.restart(ctx, "after-the-crash", "true", "", runs, starts); err != nil {
				return nil, err
			}
			if _, err := same(rowsEach); err != nil {
				return nil, err
			}
			return s.askExtensions(ctx)
		}},
		part{"S3 closes, and the volume becomes almost full", func() (map[string]string, error) {
			known := len(s.events)
			if err := d.closeS3(ctx, endpoint); err != nil {
				return nil, err
			}
			if _, err := d.inside(ctx, database, "backup now", backupScript); err != nil {
				return nil, err
			}
			// Without a new row, no change waits for S3.
			if _, err := d.write(ctx, rowsEach+1, 2*rowsEach); err != nil {
				return nil, err
			}
			if _, err := d.endFile(ctx); err != nil {
				return nil, err
			}
			if _, err := s.hears(ctx, known, "backup_failed MP309", "changes_wait MP311"); err != nil {
				return nil, err
			}
			if _, err := s.long(ctx, d.Time.Change, database, "90 MB of changes", loadScript); err != nil {
				return nil, err
			}
			space, err := d.repeat(ctx, "fill the volume", fillScript)
			if err != nil {
				return nil, err
			}
			got, err := s.hears(ctx, known, "backup_failed MP309", "changes_wait MP311", "volume_almost_full MP316", "changes_dropped MP314")
			if err != nil {
				return nil, err
			}
			got["total_mb"], got["free_mb"] = space["total_mb"], space["free_mb"]
			_, err = d.write(ctx, 2*rowsEach+1, settle) // Postgres still writes.
			return got, err
		}},
		part{"S3 opens, and a new full backup closes the gap", func() (map[string]string, error) {
			known := len(s.events)
			if _, err := d.repeat(ctx, "free the volume", freeScript); err != nil {
				return nil, err
			}
			if err := d.openS3(ctx, endpoint); err != nil {
				return nil, err
			}
			if _, err := d.endFile(ctx); err != nil {
				return nil, err
			}
			got, err := s.hears(ctx, known, "changes_missing MP313", "backup_done MP308", "gap_closed MP315")
			if err != nil {
				return nil, err
			}
			// The changes stop to wait when the image gives them up, so this can come earlier.
			if !s.arrived(0, "changes_arrive", "MP312") {
				if _, err := s.hears(ctx, 0, "changes_arrive MP312"); err != nil {
					return nil, err
				}
			}
			got["changes_arrive"] = "MP312"
			return got, d.status(ctx, "status Protected without a gap", func(s string) (bool, error) { return safeNow.MatchString(s) && calmFiles.MatchString(s), nil })
		}},
		part{"A wrong certificate, the end of the old one, and a new one", func() (map[string]string, error) {
			known := len(s.events)
			if err := s.restart(ctx, "certificates", certificates, "ALLOWED_IPS=192.0.2.1\nTLS_CERTIFICATE_FILE=/tmp/tls/server.pem\nTLS_KEY_FILE=/tmp/tls/server.key", ""); err != nil {
				return nil, err
			}
			if _, err := d.repeat(ctx, "wrong pair", wrongPair); err != nil {
				return nil, err
			}
			if _, err := s.hears(ctx, known, "certificate_failed MP607", "outside_closed MP606"); err != nil {
				return nil, err
			}
			if _, err := d.repeat(ctx, "right pair", rightPair); err != nil {
				return nil, err
			}
			got, err := s.hears(ctx, known, "certificate_failed MP607", "outside_closed MP606", "certificate_new MP608")
			if err != nil {
				return nil, err
			}
			got["endpoints"] = "0"
			return got, d.live(ctx)
		}},
		refused("old-version", `cp $PGDATA/PG_VERSION /tmp/version; echo 18 >$PGDATA/PG_VERSION`, "", "MP203", "start_refused"),
		refused("missing-user", `cp /tmp/version $PGDATA/PG_VERSION`, "POSTGRES_USER=missing", "MP602", "start_failed"),
		part{"The same volume starts again", func() (map[string]string, error) {
			if err := s.restart(ctx, "same-volume", "true", "", runs, starts); err != nil {
				return nil, err
			}
			if _, err := same(settle); err != nil {
				return nil, err
			}
			if _, err := d.write(ctx, settle+1, settle+rowsEach); err != nil {
				return nil, err
			}
			wal, err := d.endFile(ctx)
			if err != nil {
				return nil, err
			}
			archived, err := d.arrives(ctx, wal)
			return facts("archived", archived), err
		}},
		refused("restore-is-off", emptyVolume, "AUTO_RESTORE=off", "MP402", "start_refused"),
		refused("approval-is-missing", "true", "", "MP420", "start_refused"),
		part{"The restore fails, because its tool dies", func() (map[string]string, error) {
			known := len(s.events)
			if err := s.restart(ctx, "failed-restore", takeApproval, "$(cat /tmp/approval)", ""); err != nil {
				return nil, err
			}
			if _, err := s.long(ctx, d.Time.Change, database, "kill the restore tool", breakScript); err != nil {
				return nil, err
			}
			return s.hears(ctx, known, "restore_started MP406", "restore_failed MP408")
		}},
		refused("approval-again", "true", "", "MP420", "start_refused"),
		part{"The container stops during the restore", func() (map[string]string, error) {
			known := len(s.events)
			if err := s.restart(ctx, "stopped-restore", takeApproval, "$(cat /tmp/approval)", ""); err != nil {
				return nil, err
			}
			if _, err := s.long(ctx, d.Time.Change, database, "stop during the restore", haltScript); err != nil {
				return nil, err
			}
			return s.hears(ctx, known, "restore_started MP406", "restore_stopped MP412")
		}},
		part{"The restore ends well, and each extension gives its answer again", func() (map[string]string, error) {
			known := len(s.events)
			if err := s.restart(ctx, "restore", "true", "$(cat /tmp/approval)", runs, "MP407", starts); err != nil {
				return nil, err
			}
			got, err := s.hears(ctx, known, "restore_started MP406", "restore_done MP407")
			if err != nil {
				return nil, err
			}
			if _, err := same(settle + rowsEach); err != nil {
				return nil, err
			}
			answers, err := s.askExtensions(ctx)
			got["extensions"] = answers["extensions"]
			return got, err
		}},
		refused("alpine-volume", alpineVolume, "BACKUPS=off", "MP220", "start_refused"),
		part{"The database of Alpine stays closed, and the log names its index", func() (map[string]string, error) {
			got, err := d.repeat(ctx, "refusal of the order", orderScript)
			if err == nil && got["database"] != "closed" {
				err = stop("the image opened a database with a different sort order")
			}
			return got, err
		}},
		part{"A start without a setting generates a password", func() (map[string]string, error) {
			if err := s.restart(ctx, "no-settings", emptyVolume, noSettings, runs, "MP202", "MP302", "MP601", starts); err != nil {
				return nil, err
			}
			got, err := d.repeat(ctx, "login with the generated password", generatedScript)
			if err == nil && (got["login"] != "good" || got["wrong"] != "denied") {
				err = stop("the generated password does not work, or a wrong one works")
			}
			return got, err
		}},
		part{"A start with an own user and database", func() (map[string]string, error) {
			if err := s.restart(ctx, "own-names", emptyVolume, noSettings+"\nPOSTGRES_USER=shop\nPOSTGRES_DB=orders", runs, starts); err != nil {
				return nil, err
			}
			got, err := d.repeat(ctx, "own user and database", namesScript)
			if err == nil && (got["user"] != "shop" || got["database"] != "orders") {
				err = stop("the database does not have the names of the settings")
			}
			return got, err
		}},
		part{"The image refuses a language as the sort order", func() (map[string]string, error) {
			return facts("refusal", "MP209"), s.restart(ctx, "sort-order", emptyVolume, noSettings+"\nSORT_ORDER=sv", "1", "MP209")
		}},
	)
}
