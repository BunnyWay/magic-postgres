package backup

import (
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/start"
)

func TestUnseen(t *testing.T) {
	for env, want := range map[string]start.Backup{
		"PATH=/bin":        start.BackupNone,
		"S3_BUCKET=a-zone": start.BackupNotKnown,
	} {
		v, _, _ := settings.Load([]string{"BACKUPS=off", env})
		if got := Unseen(v); got != want {
			t.Errorf("%s: %v, want %v", env, got, want)
		}
	}
}
