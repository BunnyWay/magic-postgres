// Package backup will make and restore backups. It will be the only part that
// knows the backup tool.
//
// This version has no backup tool. So it never says that there is no backup
// when the customer names a place in S3 that can have one.
package backup

import (
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/start"
)

// Look tells if S3 has a backup of this database.
func Look(v settings.Values) start.Backup {
	for _, name := range []string{settings.S3Endpoint, settings.S3Bucket, settings.S3SecretKey} {
		if v.IsSet(name) {
			return start.BackupNotKnown
		}
	}
	return start.BackupNone
}
