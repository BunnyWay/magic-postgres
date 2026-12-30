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
	// interruptedScript gives the labels of all full backups that pgBackRest can resume.
	interruptedScript = `list=$(` + pgBackRest + ` repo-ls --recurse backup/main); ` +
		`labels=$(sed -nE 's|^([0-9]{8}-[0-9]{6}F)/backup\.manifest\.copy$|\1|p' <<<"$list" | paste -sd .); echo "interrupted=${labels:-none}"`
)

// momentScript gives the recovery point. pgBackRest records whole seconds, so the
// next backup must end in a later second.
const momentScript = query + ` -c "select 'moment=' || to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"; sleep 1`

var moment = regexp.MustCompile(`^20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{6}Z\z`)

// FirstResult is the restore of the first full backup. Moment is after this backup and
// all rows, and before the next backup. So the image must select the full backup.
// Interrupted is the label at each pause, and Backup the one of the complete backup.
// pgBackRest keeps the label only if it resumes the backup, so they must be equal.
type FirstResult struct {
	Interrupted string `json:"interrupted_backup"`
	Backup      string `json:"backup"`
	Moment      string `json:"restore_to"`
	Recovery
}

var fullLabel = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}F\z`)

// errStartedAgain is final: without a resumed backup, a restore proves nothing about one.
var errStartedAgain = base.Stop("pgBackRest did not resume the interrupted full backup, and started a new one")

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
	if err := d.until(ctx, d.Time.Ready, "label of the interrupted backup", func() error {
		got, err := db.Values(ctx, "interrupted backup", interruptedScript)
		if err != nil {
			return err
		}
		label, first := got["interrupted"], d.result.First
		switch {
		case label == "none":
			return platform.Plain("S3 has no interrupted full backup")
		case !fullLabel.MatchString(label):
			return base.Stop("S3 does not have exactly one interrupted full backup")
		case first.Interrupted != "" && first.Interrupted != label:
			return errStartedAgain
		}
		first.Interrupted = label
		return nil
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
	if full.Label != d.result.First.Interrupted {
		return errStartedAgain
	}
	if next.Error == nil || *next.Error || next.Label != values["backup"] || next.Prior != full.Label {
		return base.Stop("the next backup does not use the new full backup")
	}
	files, err := archiveFiles(ctx, d.s3(), full.Archive.Start, values["wal"])
	if err != nil {
		return err
	}
	d.result.First.Backup = full.Label
	values["archive_base"], values["first_wal"], values["files_in_s3"] = full.Label, full.Archive.Start, files
	return nil
}
