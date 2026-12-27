// Package outage closes S3 for one container, and shows what the image does without it and after
// it: the change files, the backups, and the status.
package outage

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

const (
	query = "psql -XAtqw -P pager=off -v ON_ERROR_STOP=1 -U postgres -d postgres -c "

	StatusScript = "magic-postgres status"
	BackupScript = "magic-postgres backup now"
	mark         = "reliability-test"
	OpenScript   = `rm -f /tmp/hosts; sed -e '/# ` + mark + `$/d' -e 's/^#` + mark + `# //' /etc/hosts >/tmp/hosts; cat /tmp/hosts >/etc/hosts; echo hosts=normal`
	// EndFileScript ends the current change file, and returns its name.
	EndFileScript  = query + `"select 'wal=' || pg_walfile_name(pg_current_wal_insert_lsn())" -c "select 'switched=' || (pg_switch_wal() is not null)"`
	archivedScript = query + `"select 'archived=' || coalesce(last_archived_wal, 'none') from pg_stat_archiver"`
)

// CloseScript leads the name of S3 to nowhere, only in this container. It also hides
// an older line for the name.
func CloseScript(host string) string {
	return fmt.Sprintf(`{ echo '127.0.0.1 %[1]s # %[2]s'; echo '::1 %[1]s # %[2]s'; sed '/^#/!{/ *%[1]s/s/^/#%[2]s# /}' /etc/hosts; } >/tmp/hosts; cat /tmp/hosts >/etc/hosts; echo hosts=closed`, host, mark)
}

// ReachScript tells if a container reaches S3.
func ReachScript(host, port string) string {
	return fmt.Sprintf(`if timeout 10 bash -c '</dev/tcp/%s/%s' 2>/dev/null; then echo s3=open; else echo s3=closed; fi`, host, port)
}

// Lines of the status.
var (
	LateFiles = regexp.MustCompile(`(?m)^Changes +([0-9]+) files wait too long for S3`)
	CalmFiles = regexp.MustCompile(`(?m)^Changes +[0-9]+ files wait for S3$`)
	NoGaps    = regexp.MustCompile(`(?m)^Gaps +none$`)
	SafeNow   = regexp.MustCompile(`(?m)^Protection +Protected\.`)

	request = regexp.MustCompile(`(?m)^Your request +(waits since|the backup runs now|done at)?`)
	// finished has the name of the backup.
	finished = regexp.MustCompile(`(?m)^Your request +done at \S+: ([0-9]{8}-[0-9]{6}F(?:_[0-9]{8}-[0-9]{6}[DI])?)$`)
)

// WALFile is the form of the name of a change file.
var WALFile = regexp.MustCompile(`^[0-9A-F]{24}\z`)

// Address splits the endpoint of S3.
func Address(endpoint string) (name, port string) {
	name, port, _ = strings.Cut(endpoint, ":")
	if port == "" {
		port = "443"
	}
	return name, port
}

// Database is how the tool reaches the container of its database. All fields are necessary.
type Database struct {
	// Text runs a fixed script, and returns its complete output.
	Text func(ctx context.Context, label, script string) (string, error)
	// Values is the same for a script that writes only lines NAME=VALUE.
	Values func(ctx context.Context, label, script string) (map[string]string, error)
	// Until looks again until the step is done, or until the limit of the tool.
	Until func(ctx context.Context, what string, look func() (bool, error)) error
}

// Repeat tries a script again that can run more than one time, because a session of the console
// can close too early.
func (d Database) Repeat(ctx context.Context, label, script string) (got map[string]string, err error) {
	return got, d.Until(ctx, "answer: "+label, func() (bool, error) {
		got, err = d.Values(ctx, label, script)
		return true, err
	})
}

// Status waits until the status of the image fits.
func (d Database) Status(ctx context.Context, what string, done func(string) (bool, error)) error {
	return d.Until(ctx, what, func() (bool, error) {
		out, err := d.Text(ctx, "status", StatusScript)
		if err != nil {
			return false, err
		}
		return done(out)
	})
}

// Reach proves that S3 is "open" or "closed" in the container.
func (d Database) Reach(ctx context.Context, endpoint, want string) error {
	name, port := Address(endpoint)
	got, err := d.Repeat(ctx, "reach S3", ReachScript(name, port))
	if err == nil && got["s3"] != want {
		err = base.Stop("S3 is " + got["s3"] + " in the container, and not " + want)
	}
	return err
}

// Close begins the outage.
func (d Database) Close(ctx context.Context, endpoint string) error {
	if err := d.Reach(ctx, endpoint, "open"); err != nil {
		return err
	}
	name, _ := Address(endpoint)
	if _, err := d.Repeat(ctx, "close S3", CloseScript(name)); err != nil {
		return err
	}
	return d.Reach(ctx, endpoint, "closed")
}

// Open ends the outage.
func (d Database) Open(ctx context.Context, endpoint string) error {
	if _, err := d.Repeat(ctx, "open S3", OpenScript); err != nil {
		return err
	}
	return d.Reach(ctx, endpoint, "open")
}

// EndFile ends the current change file, and returns its name.
func (d Database) EndFile(ctx context.Context) (string, error) {
	got, err := d.Values(ctx, "end the change file", EndFileScript)
	if err == nil && !WALFile.MatchString(got["wal"]) {
		err = platform.Plain("the name of the change file is not known")
	}
	return got["wal"], err
}

// Arrives waits until the change file is in S3, and returns the last one there.
func (d Database) Arrives(ctx context.Context, wal string) (archived string, err error) {
	return archived, d.Until(ctx, "change file "+wal+" in S3", func() (bool, error) {
		got, err := d.Values(ctx, "archive", archivedScript)
		archived = got["archived"]
		return WALFile.MatchString(archived) && archived >= wal, err
	})
}

// Backup asks for a backup, waits for its end, and returns its name.
func (d Database) Backup(ctx context.Context) (name string, err error) {
	if _, err := d.Text(ctx, "backup now", BackupScript); err != nil {
		return "", err
	}
	err = d.Status(ctx, "requested backup", func(s string) (bool, error) {
		switch m := request.FindStringSubmatch(s); {
		case m == nil:
			return false, platform.Plain("the status has no request")
		case m[1] == "":
			return false, base.Stop("the requested backup failed")
		case m[1] != "done at":
			return false, nil
		}
		m := finished.FindStringSubmatch(s)
		if m == nil {
			return false, base.Stop("the name of the requested backup is not known")
		}
		name = m[1]
		return true, nil
	})
	return name, err
}
