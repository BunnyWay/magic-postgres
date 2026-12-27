package retention

import (
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/checks/history"
)

// Short names of the shared checks for the tests.
const (
	day     = 24 * time.Hour
	backups = history.Backups
	archive = history.Archive
	maxFile = history.MaxFile
)

type (
	Backup = history.Backup
	Moment = history.Moment
)

var object = history.NewObject
