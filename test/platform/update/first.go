package update

import (
	"context"
	"encoding/json/v2"
	"regexp"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/outage"
)

// A deployment changes only the image. The mark on the volume lets the last
// container finish the backup. The stopped process cannot finish it before then.
const (
	allowBackup = "/var/lib/postgresql/test-allow-backup"
	fullPID     = `pgrep -u postgres -f '^pgbackrest .* backup --type=full$'`
	// Wait for the worker before stopping the parent. The backup must already run.
	pauseFirst = `if [[ ! -e ` + allowBackup + ` ]]; then
  (until pid=$(` + fullPID + `) && pgrep -P "$pid" -x pgbackrest >/dev/null; do sleep 0.05; done
   kill -STOP "$pid") &
fi
exec magic-postgres postgres`
	pausedScript = `pid=$(` + fullPID + `); echo "state=$(ps -o state= -p "$pid")"`
)

var noBackup = regexp.MustCompile(`(?m)^Last backup +none$`)

func (d *Driver) paused(ctx context.Context, last bool) (map[string]string, error) {
	if err := d.until(ctx, d.Time.Ready, "first full backup in progress", func() error {
		got, err := d.ask(ctx, "full backup", pausedScript)
		if err == nil && got["state"] != "T" {
			return platform.Plain("the full backup is not paused")
		}
		return err
	}); err != nil {
		return nil, err
	}
	db := d.s3()
	if err := db.Status(ctx, "no completed backup", func(s string) (bool, error) {
		if !noBackup.MatchString(s) {
			return false, base.Stop("the status does not confirm an empty backup list")
		}
		return true, nil
	}); err != nil {
		return nil, err
	}
	if last {
		if _, err := db.Repeat(ctx, "allow the next full backup", "touch "+allowBackup); err != nil {
			return nil, err
		}
	}
	return map[string]string{"first_full": "paused"}, nil
}

const infoScript = pgBackRest + " --stanza=main info --output=json; echo"

type repository struct {
	Cipher string
	Backup []struct {
		Label, Type, Prior string
		Error              *bool
		Archive            struct{ Start string }
		Timestamp          struct{ Start int64 }
	}
}

func (d *Driver) repository(ctx context.Context) (repository, error) {
	out, err := d.s3().Text(ctx, "backup list", infoScript)
	if err != nil {
		return repository{}, err
	}
	var info []repository
	if json.Unmarshal([]byte(out), &info, json.MatchCaseInsensitiveNames(true)) != nil || len(info) != 1 {
		return repository{}, base.Stop("the backup list has an unknown form")
	}
	return info[0], nil
}

// Compare the status with the repository. The first complete backup must
// start on the replacement server and supply the base of the next backup.
func (d *Driver) archiveBase(ctx context.Context, now Revision, values map[string]string) error {
	info, err := d.repository(ctx)
	if err != nil {
		return err
	}
	if len(info.Backup) != 2 {
		return base.Stop("the repository does not have the two completed backups")
	}
	full, next := info.Backup[0], info.Backup[1]
	if full.Type != "full" || full.Label != values["backup_before"] || full.Error == nil || *full.Error ||
		full.Timestamp.Start < now.Started/1e6 || !outage.WALFile.MatchString(full.Archive.Start) {
		return base.Stop("the replacement image has no new full backup")
	}
	if next.Error == nil || *next.Error || next.Label != values["backup"] || next.Prior != full.Label {
		return base.Stop("the next backup does not use the new full backup")
	}
	files, err := archiveFiles(ctx, d.s3(), full.Archive.Start, values["wal"])
	if err != nil {
		return err
	}
	values["archive_base"], values["first_wal"], values["files_in_s3"] = full.Label, full.Archive.Start, files
	return nil
}
