package supervisor

import (
	"context"
	"fmt"
	"strings"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// shownOthers is the number of backup IDs in one message.
const shownOthers = 10

// others warns before a new database if the zone has other backups. The app can
// be the replacement of a lost one. It never stops the creation, because two apps
// can share one zone.
func (s *supervisor) others(ctx context.Context) {
	ids, err := s.backup.Others(ctx)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		s.say(message.OthersUnknown)
	case len(ids) > 0:
		_, own := s.backup.Names()
		s.say(message.OthersFound, "The backup ID of the new database is "+own+".", listed(ids))
	}
}

func listed(ids []string) string {
	more := ""
	if n := len(ids) - shownOthers; n > 0 {
		ids, more = ids[:shownOthers], fmt.Sprintf(", and %d more", n)
	}
	return "The other backup IDs are " + strings.Join(ids, ", ") + more + "."
}
