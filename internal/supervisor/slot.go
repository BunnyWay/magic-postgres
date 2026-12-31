package supervisor

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/control"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/replica"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
)

// The volume guard keeps the last confirmation between samples.
type primaryWatch struct {
	*supervisor
	running          *server.Running
	reply, confirmed time.Time
	replay           *int64
	warned           bool
}

func (w *primaryWatch) check(ctx context.Context, space backup.Space) {
	// A slow query must not block protection of the archive queue.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	admin := w.admin
	if admin == "" {
		admin = w.values.Get(settings.User)
	}
	config, err := w.running.Config(admin)
	if err != nil {
		return
	}
	config.RuntimeParams["default_transaction_read_only"] = "off"
	config.RuntimeParams["log_statement"] = "none"
	config.RuntimeParams["log_min_duration_statement"] = "-1"
	c, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return
	}
	// CREATE DATABASE needs template1 between samples.
	defer c.Close(context.Background())
	slot, err := replica.Read(ctx, c)
	if err != nil {
		return
	}
	if w.outside.role == "" && slot.Present {
		// The name can belong to a customer.
		return
	}
	if w.observe(time.Now(), slot, space) {
		// The sender can catch up between the sample and the drop.
		dropped, _ := slot.Release(ctx, c)
		if dropped && !slot.Lost {
			w.say(message.ReplicaLow)
		}
	}
}

// observe returns true only for a slot that the primary must drop.
func (w *primaryWatch) observe(now time.Time, slot replica.Slot, space backup.Space) bool {
	connected := slot.Streaming && !slot.Reply.IsZero()
	switch {
	case !slot.Present, slot.Lost:
		w.replay, w.reply = nil, time.Time{}
	case connected:
		// The reply carries the clock of the replica. Measure its age on the primary.
		if !slot.Reply.Equal(w.reply) {
			w.reply, w.confirmed = slot.Reply, now
		}
		w.replay = slot.Replay
	case slot.Streaming:
		// A new sender has no confirmation yet.
		w.replay = nil
	}
	// During a cut, count bytes from the last replay that the replica confirms.
	r := &control.Replication{
		Sampled: control.Moment{Time: now}, Connected: new(connected),
		Confirmed: control.Moment{Time: w.confirmed}, Retained: &slot.Retained, Limit: slot.Limit,
	}
	if w.replay != nil {
		r.Behind = new(slot.Current - *w.replay)
	}
	w.operations.lock.Lock()
	w.operations.known.Replication = r
	w.operations.lock.Unlock()

	if slot.Lost && !w.warned {
		w.say(message.ReplicaLost)
	}
	w.warned = slot.Lost
	return slot.Lost || space.ReleaseSlot(slot.Retained)
}
