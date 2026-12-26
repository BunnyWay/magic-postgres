package reliability

import (
	"context"
	"fmt"
	"strconv"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Outage is an outage of S3 for the app of a different package. It is only in the
// container of the database, and it stays after a restart and after an update.
type Outage struct {
	d        *Driver
	endpoint string
	first    string // The change file at its begin.
}

// closedFile is on the volume while S3 is closed.
const closedFile = "/var/lib/postgresql/test-s3-is-closed"

// OutageCommand is the command of the database container for a test with an Outage. Each new
// container has a new /etc/hosts, so it closes S3 again before the normal start of the image.
func OutageCommand(endpoint string) []string {
	name, _ := address(endpoint)
	return []string{"tini", "--", "bash", "-c", "if [ -e " + closedFile + " ]; then " + closeScript(name) + "; fi; exec magic-postgres postgres"}
}

// NewOutage closes S3 for the app of a different package.
func (d *Driver) NewOutage(ctx context.Context, dir string, book *Ledger, endpoint string) (*Outage, error) {
	d.dir, d.book = dir, book
	o := &Outage{d: d, endpoint: endpoint}
	if _, err := d.repeat(ctx, "keep S3 closed", "touch "+closedFile+"; echo kept=yes"); err != nil {
		return nil, err
	}
	if err := d.closeS3(ctx, endpoint); err != nil {
		return nil, err
	}
	got, err := d.repeat(ctx, "change file", currentScript)
	if err == nil && !walFile.MatchString(got["wal"]) {
		err = platform.Plain("the name of the change file is not known")
	}
	o.first = got["wal"]
	return o, err
}

// Closed proves that the container of this moment does not reach S3.
func (o *Outage) Closed(ctx context.Context) error { return o.d.reach(ctx, o.endpoint, "closed") }

// Lasts waits until this many change files wait too long for S3. Without a large load,
// Postgres ends one file in each BACKUP_INTERVAL. It returns the number in the status.
func (o *Outage) Lasts(ctx context.Context, files int) (n int, err error) {
	return n, o.d.status(ctx, fmt.Sprintf("%d late change files in the status", files), func(s string) (bool, error) {
		if m := lateFiles.FindStringSubmatch(s); m != nil {
			n, _ = strconv.Atoi(m[1])
		}
		return n >= files, nil
	})
}

// EndFile ends the current change file, and returns its name. A second end does no harm.
func (o *Outage) EndFile(ctx context.Context) (wal string, err error) {
	return wal, o.d.until(ctx, o.d.Time.Ready, "end of the change file", func() (bool, error) {
		wal, err = o.d.endFile(ctx)
		return true, err
	})
}

// Open ends the outage.
func (o *Outage) Open(ctx context.Context) error {
	if _, err := o.d.repeat(ctx, "do not close S3 again", "rm -f "+closedFile+"; echo kept=no"); err != nil {
		return err
	}
	return o.d.openS3(ctx, o.endpoint)
}

// Arrived proves that S3 has each change file from the begin of the outage to the last one.
// It counts the files in S3 itself, because the status is the opinion of the image.
func (o *Outage) Arrived(ctx context.Context, last string) (map[string]string, error) {
	if _, err := o.d.arrives(ctx, last); err != nil {
		return nil, err
	}
	got, err := o.d.repeat(ctx, "change files in S3", filesScript(o.first, last))
	if err != nil {
		return nil, err
	}
	if n, err := strconv.Atoi(got["expected"]); err != nil || n < 1 || got["in_s3"] != got["expected"] {
		return nil, stop("CHANGE FILES OF THE OUTAGE ARE MISSING IN S3: it has " + got["in_s3"] + " of " + got["expected"])
	}
	return map[string]string{"first": o.first, "last": last, "files_in_s3": got["in_s3"]},
		o.d.status(ctx, "normal status without a gap", func(s string) (bool, error) {
			return calmFiles.MatchString(s) && noGaps.MatchString(s), nil
		})
}

const currentScript = query + `"select 'wal=' || pg_walfile_name(pg_current_wal_insert_lsn())"`

// filesScript counts the change files of a range: the numbers from Postgres, and the names
// in S3 from the backup tool.
func filesScript(first, last string) string {
	return query + fmt.Sprintf(`"select 'expected=' || (select segment_number from pg_split_walfile_name('%[2]s')) - (select segment_number from pg_split_walfile_name('%[1]s')) + 1"; `+
		`list=$(cd / && gosu postgres env -i "PATH=$PATH" ${SSL_CERT_FILE:+"SSL_CERT_FILE=$SSL_CERT_FILE"} pgbackrest --config=/run/magic-postgres/backup.conf repo-ls --recurse archive/main); `+
		`echo "in_s3=$(grep -oE '/[0-9A-F]{24}-' <<<"$list" | tr -d /- | sort -u | awk -v a=%[1]s -v b=%[2]s '$1 "" >= a "" && $1 "" <= b "" { n++ } END { print n + 0 }')"`, first, last)
}
