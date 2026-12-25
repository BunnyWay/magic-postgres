package host

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// The full run has 80 GB on volumes of 100 GB, so little space is free. These rules
// replace the factor 3 of the large run:
//
//   - Fits refuses the run before the first command, if the bounds do not fit, or if
//     recover.sh would refuse the copy hours later.
//   - prove reads the real free bytes on each volume, before the load and the copy.
//   - job.sh ends each job below scale.FullFloor, and above looks during the backup.
//     Then the cleanup starts.
//   - recover.sh uses its bounded copy, and proves all of this again before the first
//     byte. It also ends the transfer before the space for the replay is gone.

const (
	maxFullUSD  = 300
	fullCleanup = 2 * time.Hour
	// probeLimit is for the run that only reads the free space.
	probeLimit = 30 * time.Minute
	// maxPause is how long the watch can be silent. With 11.7 MB/s, the volume then
	// loses the 1.7 GB between scale.FullFloor and the limit of the image.
	maxPause = 140
)

// fullLimits are 1.7 times the expected time or more. The 10 GB run gives: load 8
// hours, tail 10 minutes, source check 2 hours, restore 3.8 hours. For the check of
// the copy, 2 hours are assumed: with 10 GB, it was faster than the volume.
var fullLimits = map[string]time.Duration{
	watchJob: 38 * time.Hour, loadJob: 14 * time.Hour, archivedJob: time.Hour, tailJob: time.Hour,
	checkSourceJob: 4 * time.Hour, "latest": 10 * time.Hour, checkCopyJob: 4 * time.Hour,
}

func (c Config) full() bool { return c.Scale != nil && c.Scale.Full != nil }

// backupLimit is for the requested backup. With 80 GB, 1.9 hours are expected.
func (c Config) backupLimit() time.Duration {
	if c.full() {
		return 4 * time.Hour
	}
	return 2 * time.Hour
}

// The bounded copy of recover.sh replaces its factor 2, only for this run. It is
// possible because the restore makes no second copy. Next to the backup itself, the
// copy needs these parts, and the largest of its own sum and Room.Copy counts.
const (
	// boundedOwn is max_wal_size of the server that recover.sh starts.
	boundedOwn scale.Bytes = 1 << 30
	// boundedTail is the data from after the backup, with 1% for other files, and
	// boundedChanges is the most change files that this data can have.
	boundedTail    scale.Bytes = scale.FullTail * 33_500_000 * 101 / 100
	boundedChanges scale.Bytes = scale.FullTail * 33_500_000 * 23 / 10
	// boundedLeast is the smallest backup that is still this run.
	boundedLeast scale.Bytes = 75e9
	// boundedUsed is the most that an empty database can use on the volume.
	boundedUsed scale.Bytes = 1e9
)

// usualRule must stay in recover.sh, for all other copies.
const usualRule = "\nelse\n  ((free > size * 2 + 268435456)) || fail 'the volume is too small'\nfi\n"

// boundedRule has the numbers that recover.sh must have.
func boundedRule(r scale.Room) string {
	return fmt.Sprintf("\nbound_floor=%d bound_needs=%d bound_tail=%d bound_own=%d\nbound_least=%d bound_most=%d bound_volume=%d bound_limit=%d bound_used=%d\n",
		int64(scale.FullFloor), int64(r.Copy), int64(boundedTail), int64(boundedOwn),
		int64(boundedLeast), int64(r.Backup), int64(scale.FullVolume/100*95), int64(scale.FullVolume), int64(boundedUsed))
}

// recoverWants returns the most free space that recover.sh can want for the copy. It
// fails if recover.sh does not have both known rules.
func recoverWants(script []byte, r scale.Room) (scale.Bytes, error) {
	for _, rule := range []string{usualRule, boundedRule(r)} {
		if strings.Count(string(script), rule) != 1 {
			return 0, platform.Plain("recover.sh does not have the known rules for the free space")
		}
	}
	return max(r.Copy, r.Backup+r.Backup/100+boundedTail+boundedChanges+boundedOwn+scale.FullFloor), nil
}

// Fits refuses a full run that recover.sh would refuse. It changes no rule.
func (c Config) Fits(recoverScript []byte) error {
	if !c.full() {
		return nil
	}
	room := c.Scale.Room()
	wants, err := recoverWants(recoverScript, room)
	if err != nil {
		return err
	}
	if wants > room.Free {
		return platform.Plain(fmt.Sprintf("refused, and nothing started: recover.sh wants %v of free space for a backup of %v, and a volume of %d GB has about %v",
			wants, room.Backup, c.GB, room.Free))
	}
	return nil
}

func (c Config) fullPlan() string {
	r := c.Scale.Room()
	var b strings.Builder
	fmt.Fprintf(&b, "Free space on each volume of %d GB:\n- expected on an empty volume: %v\n- source: needs %v at most\n- copy: needs %v at most\n", c.GB, r.Free, r.Source, r.Copy)
	fmt.Fprintf(&b, "- both have %v that must stay free. Below it, each job ends, and the cleanup starts\n- lifetime of all resources: %v hours, signed off: %s\n",
		scale.FullFloor, c.Scale.Full.LifetimeHours, c.Scale.Full.SignedOff)
	return b.String()
}

// Room is the volume before the load, or before the copy.
type Room struct {
	Volume scale.Bytes `json:"volume"`
	Used   scale.Bytes `json:"used"`
	Free   scale.Bytes `json:"free"`
	// Needs is the most that one of the two sides can need.
	Needs scale.Bytes `json:"needs"`
	// Recover is the free space that recover.sh wants.
	Recover scale.Bytes `json:"recover_wants"`
	// Enough is only true if Free is above both.
	Enough bool `json:"enough"`
}

func (l *large) look(ctx context.Context, r *Resource) (room Room, err error) {
	out, err := l.d.inside(ctx, r, l.d.Time.Call, "room", jobScript("room", watchJob))
	if err != nil {
		return room, err
	}
	v, err := fields(out)
	for name, into := range map[string]*scale.Bytes{"volume_bytes": &room.Volume, "used_bytes": &room.Used, "free_bytes": &room.Free} {
		n, bad := strconv.ParseInt(v[name], 10, 64)
		*into, err = scale.Bytes(n), errors.Join(err, bad)
	}
	if err != nil || len(v) != 3 {
		return room, platform.Plain("the free space does not have the known form")
	}
	return room, nil
}

// prove reads the free space before the load or the copy. Both volumes have the same size,
// so the source must already have enough for the copy: the load takes hours.
func (l *large) prove(ctx context.Context, r *Resource, source bool) error {
	l.d.say("Prove the free space")
	var room Room
	err := l.d.steady(ctx, l.d.Time.Ready, "free space", func() (_ bool, err error) {
		room, err = l.look(ctx, r)
		return err == nil, err
	})
	if err != nil {
		return err
	}
	bounds := l.d.Config.Scale.Room()
	room.Needs = bounds.Copy
	if source {
		room.Needs = max(bounds.Source, bounds.Copy)
	}
	if room.Recover, err = recoverWants(l.recover, bounds); err != nil {
		return err
	}
	room.Enough = room.Free >= max(room.Needs, room.Recover)
	if source {
		l.out.SourceRoom = &room
	} else {
		l.out.CopyRoom = &room
	}
	// A different size is a different file system, for example the one of the host.
	if gb := float64(l.d.Config.GB) * 1e9; float64(room.Volume) < 0.95*gb || float64(room.Volume) > gb || room.Free > room.Volume {
		return stop(fmt.Sprintf("the container sees a volume with %v, and not with %d GB", room.Volume, l.d.Config.GB))
	}
	if room.Free < room.Needs {
		return stop(fmt.Sprintf("the volume has %v of free space, and the run can need %v", room.Free, room.Needs))
	}
	// The probe exists to show this number, so it only records it.
	if !room.Enough && !l.d.Probe {
		return stop(fmt.Sprintf("the volume has %v of free space, and recover.sh wants %v", room.Free, room.Recover))
	}
	return nil
}

// above returns a final error if the full run is below its floor.
func (l *large) above(ctx context.Context, r *Resource) error {
	if l == nil || !l.d.Config.full() {
		return nil
	}
	room, err := l.look(ctx, r)
	if err == nil && room.Free < scale.FullFloor {
		err = stop(fmt.Sprintf("the volume has only %v of free space", room.Free))
	}
	return err
}

// watched compares the numbers of both volumes with the floor.
func (l *large) watched() error {
	if !l.d.Config.full() {
		return nil
	}
	for name, s := range map[string]*Space{"source": l.out.Source, "destination": l.out.Destination} {
		if s.LeastFree < scale.FullFloor {
			return platform.Plain(fmt.Sprintf("the %s had only %v of free space", name, s.LeastFree))
		}
		if s.Pause > maxPause {
			l.out.Open = append(l.out.Open, fmt.Sprintf("the free space of the %s: nobody looked for %d seconds", name, s.Pause))
		}
	}
	return nil
}
