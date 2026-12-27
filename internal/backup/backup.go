// Package backup makes the backups with the backup tool, pgBackRest. The package
// restore uses this tool too.
//
// The tool uploads the files. This package decides if the place in S3 is safe
// to use, when a backup is necessary, and if the files really arrived.
package backup

import (
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/start"
)

// Unseen tells what is known about a backup when backups are off. The image
// then does not read S3, so it never says that there is no backup when the
// customer names a place that can have one.
func Unseen(v settings.Values) start.Backup {
	for _, name := range []string{settings.S3Endpoint, settings.S3Bucket, settings.S3SecretKey} {
		if v.IsSet(name) {
			return start.BackupNotKnown
		}
	}
	return start.BackupNone
}
