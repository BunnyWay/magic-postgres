package supervisor

import (
	"bytes"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/replica"
)

func TestReplicaLagJump(t *testing.T) {
	var log bytes.Buffer
	w := primaryWatch{supervisor: &supervisor{log: &log}}
	slot := replica.Slot{Present: true, Streaming: true, Current: 16 << 20, Limit: 256 << 20}
	space := backup.Space{Total: 1 << 30, Free: 200 << 20}
	now := time.Now()
	for _, lag := range []int64{0, 8 << 20, 0} {
		slot.Replay = new(slot.Current - lag)
		slot.Reply = now
		slot.Retained = lag
		if w.observe(now, slot, space) || log.Len() != 0 {
			t.Fatalf("transient lag triggers a release or a warning: %s", log.String())
		}
		got := w.operations.status(t.Context()).Replication
		if got.Behind == nil || *got.Behind != lag {
			t.Fatalf("lag %d: %+v", lag, got)
		}
		now = now.Add(time.Second)
	}
}
