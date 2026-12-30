package update

import (
	"context"
	"fmt"
	"regexp"
	"strconv"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/outage"
)

// closing is an outage of S3 for the app of the run. It is only in the container of the
// database, and it stays after a restart and after an update.
type closing struct {
	outage.Database
	endpoint string
	first    string // The change file at its begin.
}

// closedFile is on the volume while S3 is closed.
const closedFile = "/var/lib/postgresql/test-s3-is-closed"

// outageCommand is the command of the database container for a test with an outage. Each new
// container has a new /etc/hosts, so it closes S3 again before the normal start of the image.
func outageCommand(endpoint string) []string {
	name, _ := outage.Address(endpoint)
	return []string{"tini", "--", "bash", "-c", "if [ -e " + closedFile + " ]; then " + outage.CloseScript(name) + "; fi; exec magic-postgres postgres"}
}

// s3 gives the container of the database to the shared check.
func (d *Driver) s3() outage.Database {
	text := func(ctx context.Context, label, script string) (string, error) {
		return d.inside(ctx, database, outageMarks, label, script)
	}
	return outage.Database{
		Text: text,
		Values: func(ctx context.Context, label, script string) (map[string]string, error) {
			out, err := text(ctx, label, script)
			if err != nil {
				return nil, err
			}
			return d.values(label, out)
		},
		Until: func(ctx context.Context, what string, look func() (bool, error)) error {
			return d.Until(ctx, d.Time.Ready, what, look)
		},
	}
}

// closeS3 begins an outage.
func (d *Driver) closeS3(ctx context.Context) (*closing, error) {
	o := &closing{Database: d.s3(), endpoint: d.endpoint}
	if _, err := o.Repeat(ctx, "keep S3 closed", "touch "+closedFile+"; echo kept=yes"); err != nil {
		return nil, err
	}
	if err := o.Close(ctx, o.endpoint); err != nil {
		return nil, err
	}
	got, err := o.Repeat(ctx, "change file", currentScript)
	if err == nil && !outage.WALFile.MatchString(got["wal"]) {
		err = platform.Plain("the name of the change file is not known")
	}
	o.first = got["wal"]
	return o, err
}

// closed proves that the container of this moment does not reach S3.
func (o *closing) closed(ctx context.Context) error { return o.Reach(ctx, o.endpoint, "closed") }

// lasts waits until this many change files wait too long for S3. Without a large load,
// Postgres ends one file in each BACKUP_INTERVAL. It returns the number in the status.
func (o *closing) lasts(ctx context.Context, files int) (n int, err error) {
	err = o.Status(ctx, fmt.Sprintf("%d late change files in the status", files), func(s string) (bool, error) {
		if m := outage.LateFiles.FindStringSubmatch(s); m != nil {
			n, _ = strconv.Atoi(m[1])
		}
		return n >= files, nil
	})
	return n, err
}

// endFile ends the current change file, and returns its name. A second end does no harm.
func (o *closing) endFile(ctx context.Context) (wal string, err error) {
	err = o.Until(ctx, "end of the change file", func() (_ bool, err error) {
		wal, err = o.EndFile(ctx)
		return true, err
	})
	return wal, err
}

// open ends the outage.
func (o *closing) open(ctx context.Context) error {
	if _, err := o.Repeat(ctx, "do not close S3 again", "rm -f "+closedFile+"; echo kept=no"); err != nil {
		return err
	}
	return o.Open(ctx, o.endpoint)
}

// arrived proves that S3 has each change file from the begin of the outage to the last one.
// It counts the files in S3 itself, because the status is the opinion of the image.
func (o *closing) arrived(ctx context.Context, last string) (map[string]string, error) {
	if _, err := o.Arrives(ctx, last); err != nil {
		return nil, err
	}
	files, err := archiveFiles(ctx, o.Database, o.first, last)
	if err != nil {
		return nil, err
	}
	return map[string]string{"first": o.first, "last": last, "files_in_s3": files},
		o.Status(ctx, "normal status without a gap", func(s string) (bool, error) {
			return outage.CalmFiles.MatchString(s) && outage.NoGaps.MatchString(s), nil
		})
}

func archiveFiles(ctx context.Context, db outage.Database, first, last string) (string, error) {
	got, err := db.Repeat(ctx, "change files in S3", filesScript(first, last))
	if err != nil {
		return "", err
	}
	if n, err := strconv.Atoi(got["expected"]); err != nil || n < 1 || got["in_s3"] != got["expected"] {
		return "", base.Stop("CHANGE FILES ARE MISSING IN S3: it has " + got["in_s3"] + " of " + got["expected"])
	}
	return got["in_s3"], nil
}

const currentScript = query + ` -c "select 'wal=' || pg_walfile_name(pg_current_wal_insert_lsn())"`

const pgBackRest = `cd / && gosu postgres env -i "PATH=$PATH" ${SSL_CERT_FILE:+"SSL_CERT_FILE=$SSL_CERT_FILE"} pgbackrest --config=/run/magic-postgres/backup.conf`

// filesScript counts the change files of a range: the numbers from Postgres, and the names
// in S3 from the backup tool.
func filesScript(first, last string) string {
	return query + fmt.Sprintf(` -c "select 'expected=' || (select segment_number from pg_split_walfile_name('%[2]s')) - (select segment_number from pg_split_walfile_name('%[1]s')) + 1"; `+
		`list=$(`+pgBackRest+` repo-ls --recurse archive/main); `+
		`echo "in_s3=$(grep -oE '/[0-9A-F]{24}-' <<<"$list" | tr -d /- | sort -u | awk -v a=%[1]s -v b=%[2]s '$1 "" >= a "" && $1 "" <= b "" { n++ } END { print n + 0 }')"`, first, last)
}

// newest has the name of the last backup in the status.
var newest = regexp.MustCompile(`(?m)^Last backup +(\S+), from `)

// protected proves that the backups work now: a new change file arrives, a new backup is
// complete, and the status shows "Protected".
func (d *Driver) protected(ctx context.Context) (map[string]string, error) {
	db, before := d.s3(), ""
	if err := db.Status(ctx, "first backup", func(s string) (bool, error) {
		m := newest.FindStringSubmatch(s)
		if m != nil {
			before = m[1]
		}
		return m != nil, nil
	}); err != nil {
		return nil, err
	}
	if d.spec.interrupt() {
		got, err := db.Repeat(ctx, "recovery point", momentScript)
		if err != nil {
			return nil, err
		}
		if !moment.MatchString(got["moment"]) {
			return nil, base.Stop("the recovery point has an unknown form")
		}
		d.moment, d.result.First.Moment = got["moment"], got["moment"]
	}
	wal, err := db.EndFile(ctx)
	if err != nil {
		return nil, err
	}
	archived, err := db.Arrives(ctx, wal)
	if err != nil {
		return nil, err
	}
	name, err := db.Backup(ctx)
	if err != nil {
		return nil, err
	}
	if name <= before { // The names have the time.
		return nil, base.Stop("the requested backup is not a new one")
	}
	return map[string]string{"wal": wal, "archived": archived, "backup_before": before, "backup": name},
		db.Status(ctx, "status Protected without a gap", func(s string) (bool, error) {
			return outage.SafeNow.MatchString(s) && outage.CalmFiles.MatchString(s) && outage.NoGaps.MatchString(s), nil
		})
}
