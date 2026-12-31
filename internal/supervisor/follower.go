package supervisor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/control"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/replica"
	"github.com/BunnyWay/magic-postgres/internal/server"
)

const (
	// quietTime is a normal silence. PostgreSQL sends a message at least each 30
	// seconds, but wal_sender_timeout and wal_receiver_timeout can change this.
	quietTime = 35 * time.Second
	// silentTime is how long a connection counts without a message or an answer.
	silentTime = 45 * time.Second
	// awayTime prevents a warning for each restart of the primary.
	awayTime = time.Minute

	slotGone  = "The primary has no WAL for this replica. The replica was away too long, or the primary removed its slot."
	newerPast = "The primary came back from a backup, so its history is different."
	otherData = "The primary in REPLICA_OF is a different database. Check REPLICA_OF."
	notServed = "The primary answers, but sends no changes. A different replica can have the place of this one."
)

// replicaWatch follows the state of a replica. Only its own goroutine uses it
// after the start.
type replicaWatch struct {
	*supervisor
	running *server.Running
	primary replica.Primary
	// home is PGDATA. The database is in the folder of the replica.
	home     string
	systemID uint64
	// outdated tells that the replica needs a new copy, and alone that Postgres
	// started without a primary.
	outdated, alone bool
	// position is the last answer of the primary, or nil without one.
	position *int64
	asked    time.Time
	// away is when the connection was lost. why is the reason, and said the one
	// in the log.
	away      time.Time
	why, said string
	// replay is the position of the last look.
	replay int64
	// small tells that the log has the settings that are too small.
	small bool
}

// meet looks at the volume and at the primary before the start. The volume stays
// unchanged if the primary is a different database.
func (w *replicaWatch) meet(ctx context.Context, major string) error {
	copied, err := replica.Prove(ctx, w.server, w.home, major)
	if err != nil {
		return because(message.ReplicaVolume, err)
	}
	w.systemID, w.outdated = copied.SystemID, copied.Outdated
	data := replica.Data(w.home)
	followed, err := w.server.Followed(ctx, data)
	if err != nil {
		return because(message.ReplicaVolume, err)
	}
	forked, err := replica.Forked(data, followed.Timeline)
	if err != nil {
		return because(message.ReplicaVolume, err)
	}
	// Also a replica that needs a new copy must not belong to a different database.
	reason, err := w.ask(ctx, followed.Timeline, nil)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case w.why == otherData:
		return &problem{message: message.ReplicaIdentity}
	case w.outdated:
		reason = "An earlier start found this."
	case forked:
		reason = newerPast
	case err != nil:
		w.said = w.why
		w.say(message.ReplicaOffline, w.why)
	}
	if reason != "" && !w.outdated {
		if err := w.outdate(); err != nil {
			return because(message.StartFailed, err)
		}
	}
	if w.outdated {
		w.say(message.ReplicaOutdated, reason)
		// Without a primary, the volume alone gives the old data. A newer history
		// on the volume would stop the start.
		w.alone, w.server.Standby = true, &server.Standby{}
		w.server.Held = append(w.server.Held, [2]string{"recovery_target_timeline", "current"})
	}
	return nil
}

// outdate records that the replica needs a new copy. Nothing takes this back.
func (w *replicaWatch) outdate() error {
	if err := replica.Outdate(w.home); err != nil {
		return err
	}
	w.outdated = true
	return nil
}

// ask looks at the primary. The answer is the reason for a new copy, or empty.
// Only a primary that proves its identity can give one.
func (w *replicaWatch) ask(ctx context.Context, timeline int, received *int64) (reason string, err error) {
	w.position = nil
	a, err := w.primary.Ask(ctx, timeline, received)
	w.asked = time.Now()
	switch {
	case err != nil:
		w.why = replica.Reason(err)
		return "", err
	case a.SystemID != w.systemID:
		w.why = otherData
		return "", nil
	case a.Timeline > timeline:
		return newerPast, nil
	}
	w.why = notServed
	if a.Timeline == timeline {
		w.position = &a.Position
	}
	if !a.Kept {
		return slotGone, nil
	}
	return "", nil
}

// start runs the watch until the answer stops it.
func (w *replicaWatch) start(r *server.Running) (stop func()) {
	w.running = r
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			w.check(ctx)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (w *replicaWatch) check(ctx context.Context) {
	view, small, err := w.look(ctx)
	if err != nil {
		// The status shows for a short time only what the last look proved.
		return
	}
	if len(small) > 0 && !w.small {
		w.small = true
		w.say(message.ReplicaBehindSetting, small...)
	}
	if !w.observe(time.Now(), view) {
		return
	}
	followed, err := w.server.Followed(ctx, w.data)
	if err != nil {
		return
	}
	reason, err := w.ask(ctx, followed.Timeline, view.Received)
	if err != nil || reason == "" || w.outdated {
		return
	}
	// The replica can connect during the question. Then the answer is about WAL
	// that the replica does not need now.
	if now, _, err := w.look(ctx); err != nil || !same(now.Received, view.Received) {
		return
	}
	// Without the record, the next look tries again.
	if w.outdate() == nil {
		w.say(message.ReplicaOutdated, reason)
	}
}

func same(a, b *int64) bool { return a == b || a != nil && b != nil && *a == *b }

// look reads the state from Postgres. The connection ends after each look, as on
// the primary.
func (w *replicaWatch) look(ctx context.Context) (view replica.View, small []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := w.sample(ctx, w.running)
	if err != nil {
		return view, nil, err
	}
	defer c.Close(context.Background())
	if w.outdated && !w.alone {
		if err := replica.Freeze(ctx, c); err != nil {
			return view, nil, err
		}
	}
	if view, err = replica.Watch(ctx, c); err != nil {
		return view, nil, err
	}
	// Postgres pauses the replay when a setting is too small.
	if view.Paused && !w.outdated && !w.small {
		small, err = w.smaller(ctx, func(name string) (value string, err error) {
			return value, c.QueryRow(ctx, "select pg_catalog.current_setting($1)", name).Scan(&value)
		})
	}
	return view, small, err
}

// observe publishes one look. It returns true if only the primary can tell more.
func (w *replicaWatch) observe(now time.Time, view replica.View) (ask bool) {
	// During a long silence, a new answer of the primary can show that no WAL is missing.
	complete := w.position != nil && view.Received != nil && *w.position <= *view.Received
	connected := view.Streaming && (view.Age < silentTime || complete) && !w.outdated
	end := w.position
	if connected && view.End != nil && (end == nil || *view.End > *end) {
		end = view.End
	}
	f := &control.Following{Sampled: control.Moment{Time: now}, Connected: &connected, Replayed: control.Moment{Time: view.Replayed}, Outdated: w.outdated}
	if end != nil && view.Replay != nil {
		// The replica can replay more after the answer of the primary.
		f.Behind = new(max(0, *end-*view.Replay))
	}
	w.operations.lock.Lock()
	w.operations.known.Following = f
	w.operations.lock.Unlock()

	// After a restart, the replica first replays the WAL on its own volume.
	replays := view.Replay != nil && *view.Replay != w.replay
	if view.Replay != nil {
		w.replay = *view.Replay
	}
	switch {
	case connected:
		w.away, w.said = time.Time{}, ""
	case w.away.IsZero(), replays:
		w.away = now
	case !w.outdated && w.why != "" && w.why != w.said && now.Sub(w.away) >= awayTime:
		w.said = w.why
		w.say(message.ReplicaAway, w.why)
	}
	if connected && view.End != nil && view.Age < quietTime {
		// The receiver knows more than an old answer.
		w.position = nil
		return false
	}
	return now.Sub(w.asked) >= askAgain
}

// smaller names the settings that are smaller than on the primary.
func (s *supervisor) smaller(ctx context.Context, own func(name string) (string, error)) (names []string, err error) {
	followed, err := s.server.Followed(ctx, s.data)
	if err != nil {
		return nil, err
	}
	for _, setting := range followed.Settings {
		value, err := own(setting.Name)
		if err != nil {
			return nil, err
		}
		var n int
		if _, err := fmt.Sscan(value, &n); err != nil {
			return nil, err
		}
		if n < setting.Value {
			names = append(names, fmt.Sprintf("%s is %d, and the primary has %d.", setting.Name, n, setting.Value))
		}
	}
	return names, nil
}

// explain replaces the error of a replica if a setting is too small. Postgres
// then stops during the start, and only its own log has the reason.
func (s *supervisor) explain(ctx context.Context, err error) error {
	if !s.replica || ctx.Err() != nil || errors.Is(err, errStandbyLost) {
		return err
	}
	small, bad := s.smaller(ctx, func(name string) (string, error) { return s.server.Value(ctx, s.data, name) })
	if bad == nil && len(small) > 0 {
		return &problem{message.ReplicaSetting, small}
	}
	if err == nil && bad != nil {
		return because(message.StartFailed, bad)
	}
	return err
}
