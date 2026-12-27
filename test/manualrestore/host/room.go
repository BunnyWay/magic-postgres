package host

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// The volumes of the large run must never be full. A small program in each container looks
// at the free space each 2 seconds, also while the image makes a backup or restores, and
// while no command reaches the container. The driver starts it with its first look, and
// reads its numbers at each look. The run stops below scale.Spec.Floor. In the jobs,
// job.sh looks each second too.

// RoomScript shows the free space, and the numbers of the program. It starts the program
// if this container does not have one. The program ends with its folder.
const RoomScript = `d=` + Inside + `/room f='df --output=size,used,avail -B1 -- /var/lib/postgresql'; mkdir -p ${d%/*}; ` +
	`if mkdir $d 2>/dev/null; then d=$d f=$f setsid bash -c 'b=$(date +%s) l=$b p=0 m=0 n=0 a=; while [ -d $d ]; do v=; read -r s u v < <($f | tail -n 1); ` +
	`if [[ $v =~ ^[0-9]+$ ]]; then t=$(date +%s); ((t-l>p)) && p=$((t-l)); ((u>m)) && m=$u; ((${a:=$v}>v)) && a=$v; l=$t; ` +
	`printf "%s\n" began=$b last=$l looks=$((++n)) pause=$p most=$m least=$a >$d/new && mv $d/new $d/now; fi; sleep 2; done' </dev/null >/dev/null 2>&1 & fi; ` +
	`for _ in {1..99}; do [ -e $d/now ] && break; sleep 0.1; done; ` +
	`$f | tail -n 1 | { read -r s u v; printf '%s\n' volume=$s used=$u free=$v now=$(date +%s); }; cat $d/now`

// maxPause is how many seconds can be without a look. In a live run, a container stood
// still for 106 seconds. Nobody knows how fast a volume can become full, so after a longer
// time the run fails, and the free space before and after it does not matter.
const maxPause = 140

// Space is what the program saw on one volume. A peak between two looks is not in it.
type Space struct {
	Volume    scale.Bytes `json:"volume"`
	FirstUsed scale.Bytes `json:"first_used"`
	MostUsed  scale.Bytes `json:"most_used"`
	LeastFree scale.Bytes `json:"least_free"`
	Looks     int64       `json:"looks"`
	Pause     int64       `json:"longest_pause_seconds"`
	Began     time.Time   `json:"began"`
	Ended     time.Time   `json:"ended"`
	// program is the start of the newest program, and earlier the looks of the others.
	program, earlier int64
}

// sample is one answer of RoomScript. The times are seconds, from the clock of the
// container.
type sample struct{ volume, used, free, now, began, last, looks, pause, most, least int64 }

func parseSample(out string) (v sample, _ error) {
	all, err := fields(out)
	names := map[string]*int64{"volume": &v.volume, "used": &v.used, "free": &v.free, "now": &v.now, "began": &v.began,
		"last": &v.last, "looks": &v.looks, "pause": &v.pause, "most": &v.most, "least": &v.least}
	for name, into := range names {
		n, bad := strconv.ParseInt(all[name], 10, 64)
		*into, err = n, errors.Join(err, bad)
	}
	if err != nil || len(all) != len(names) {
		return v, platform.Plain("the free space does not have the known form")
	}
	return v, nil
}

// add takes an answer, and refuses a time without a look that is too long: before the start
// of a new program, between two looks of it, or after its last one.
func (s *Space) add(v sample) error {
	if v.began != s.program {
		s.Pause = max(s.Pause, v.began-s.Ended.Unix())
		s.program, s.earlier = v.began, s.Looks
	}
	s.Looks, s.Ended = s.earlier+v.looks, time.Unix(v.last, 0).UTC()
	s.Pause = max(s.Pause, v.pause, v.now-v.last)
	s.MostUsed = max(s.MostUsed, scale.Bytes(max(v.most, v.used)))
	s.LeastFree = min(s.LeastFree, scale.Bytes(min(v.least, v.free)))
	if s.Pause > maxPause {
		return stop(fmt.Sprintf("nobody looked at the free space for %d seconds, so nothing proves that the volume was not full", s.Pause))
	}
	return nil
}

// room looks at the free space. Too little space at any look is a final error.
func (l *large) room(ctx context.Context, r *Resource) (free scale.Bytes, _ error) {
	out, err := l.d.inside(ctx, r, l.d.Time.Call, "free space", RoomScript)
	if err != nil {
		return 0, err
	}
	v, err := parseSample(out)
	if err != nil {
		return 0, err
	}
	// A different size is a different file system, for example the one of the host.
	if gb := float64(l.d.Config.GB) * 1e9; float64(v.volume) < 0.85*gb || float64(v.volume) > 1.15*gb {
		return 0, stop(fmt.Sprintf("the container sees a volume with %v, and not with %d GB", scale.Bytes(v.volume), l.d.Config.GB))
	}
	into, since := &l.out.Source, time.Unix(v.began, 0).UTC()
	if r == l.d.book.Destination { // Until the approval, the volume was empty.
		into, since = &l.out.Destination, l.saved.Approved
	}
	if *into == nil {
		*into = &Space{Volume: scale.Bytes(v.volume), FirstUsed: scale.Bytes(v.used), LeastFree: scale.Bytes(v.free), Began: since, Ended: since}
	}
	s := *into
	if err := s.add(v); err != nil {
		return 0, err
	}
	if floor := l.report.Spec.Floor(); s.LeastFree < floor {
		return 0, stop(fmt.Sprintf("the volume has only %v of free space, and %v must stay free", s.LeastFree, floor))
	}
	// A new driver needs the time of this look, for example if the container is a new one then.
	return scale.Bytes(v.free), l.save()
}

// prove reads the free space before the load. Both volumes have the same size, so the
// source must already have enough for the copy: the load takes hours.
func (l *large) prove(ctx context.Context, r *Resource) error {
	l.d.say("Prove the free space")
	return l.d.steady(ctx, l.d.Time.Ready, "free space", func() (bool, error) {
		free, err := l.room(ctx, r)
		if err != nil {
			return false, err
		}
		if l.out.Needs = l.d.Config.needs(); free < l.out.Needs {
			return false, stop(fmt.Sprintf("the volume has %v of free space, and the run can need %v", free, l.out.Needs))
		}
		return true, nil
	})
}

// needs is the most that one of the two sides can need.
func (c Config) needs() scale.Bytes {
	l, head, waiting := c.split()
	room := c.Scale.Room(l.Chunks-head, waiting)
	return max(room.Source, room.Copy)
}
