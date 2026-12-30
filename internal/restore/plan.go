package restore

import (
	"fmt"
	"time"
)

// clockError is how much the clocks of S3 and of the database can differ.
const clockError = time.Minute

// Plan is one restore, with all decisions made. The backup tool and Postgres
// must follow it, and not select anything on their own.
type Plan struct {
	Kind Kind
	// Attempt is the ID of this try.
	Attempt string
	// Source is where the data comes from. Own is the place of the new database.
	Source, Own Place
	// Backup is the label of the backup.
	Backup string
	// BackupTimeline is the timeline of the backup, and Timeline the one to
	// follow. Highest is the highest number in the source.
	BackupTimeline, Timeline, Highest uint32
	SystemID                          uint64
	SegmentSize                       uint64
	// Target is zero for the newest data. Postgres stops before the first change
	// after it.
	Target time.Time
	// First is the first change file that Postgres needs. End is the last one,
	// and is empty if there is a Target.
	First, End string
	// Gap is set if a Target is before a gap. The restore cannot pass it.
	Gap *Gap
	// GivesUp is the ID of the open attempt that this one replaces, or empty.
	GivesUp string
	// Size is the size of the files of the backup on the volume.
	Size int64
	// LinkedWAL means that pg_wal was a link in the backed-up database. The
	// restore makes a normal directory.
	LinkedWAL bool
	// request and approval are the names of both in the receipt.
	request, approval string
}

// choose selects the backup, the timeline, and the end of the restore. A target
// of zero means the newest data. It returns no plan if anything is not clear.
func choose(a Archive, major string, target, now time.Time) (Plan, error) {
	switch a.State {
	case Usable:
	case Empty:
		return Plan{}, problem(ReasonNoBackup, "")
	case Unclear:
		return Plan{}, problem(ReasonDamaged, "")
	default:
		return Plan{}, problem(ReasonUnreadable, "")
	}
	target = target.Truncate(time.Microsecond)
	switch {
	case a.SystemID == 0:
		return Plan{}, problem(ReasonIdentity, "the place does not name its database")
	case major == "" || a.Major != major:
		return Plan{}, problem(ReasonVersion, "")
	case target.After(now):
		return Plan{}, problem(ReasonFuture, "")
	}

	var good []Backup
	for _, b := range a.Backups {
		if b.Good {
			good = append(good, b)
		}
	}
	if len(good) == 0 {
		return Plan{}, problem(ReasonDamaged, "")
	}
	size := segmentSize(good)
	if size == 0 {
		return Plan{}, problem(ReasonDamaged, "the size of the change files is not clear")
	}
	t, err := readHistories(a.Histories)
	if err != nil {
		return Plan{}, err
	}
	stored, err := index(a.Files, size)
	if err != nil {
		return Plan{}, err
	}
	for id := range stored {
		// Also a timeline that the restore does not follow needs its history. If
		// not, the new timeline can get the same number.
		if _, err := t.path(id); err != nil {
			return Plan{}, err
		}
		t.highest = max(t.highest, id)
	}

	p := Plan{Timeline: t.highest, Highest: t.highest, SystemID: a.SystemID, SegmentSize: size, Target: target}
	if !target.IsZero() {
		if p.Timeline, err = t.at(target); err != nil {
			return Plan{}, err
		}
	}
	path, err := t.path(p.Timeline)
	if err != nil {
		return Plan{}, err
	}
	b, err := newestBackup(good, path, target)
	if err != nil {
		return Plan{}, err
	}
	first, _ := parseSegment(b.First)
	p.Backup, p.First, p.BackupTimeline = b.Label, b.First, first.timeline
	if err := p.follow(stored, path, b, a.Backups); err != nil {
		return Plan{}, err
	}
	return p, nil
}

// arrival is what S3 has for the name of a change file.
type arrival struct {
	at time.Time
	// usable is false for a file without content, and for two files with one
	// name. The name still proves that there were changes.
	usable bool
}

// arrivals has the arrival of each change file, for each timeline.
type arrivals map[uint32]map[uint64]arrival

func index(list []File, size uint64) (arrivals, error) {
	stored := arrivals{}
	for _, f := range list {
		s, err := parseSegment(f.Name)
		n, ok := s.number(max(size, 1))
		if err != nil || !ok {
			return nil, problem(ReasonTimeline, "a change file has a wrong name")
		}
		if stored[s.timeline] == nil {
			stored[s.timeline] = map[uint64]arrival{}
		}
		_, double := stored[s.timeline][n]
		stored[s.timeline][n] = arrival{f.At, !double && !f.Empty}
	}
	return stored, nil
}

// from counts the change files of a timeline from a number on, and returns the
// newest one.
func (a arrivals) from(timeline uint32, n uint64) (count int, newest uint64) {
	for other := range a[timeline] {
		if other >= n {
			count, newest = count+1, max(newest, other)
		}
	}
	return count, newest
}

// newestBackup returns the last backup on the path that ended before the
// target.
func newestBackup(good []Backup, path []leg, target time.Time) (Backup, error) {
	var found Backup
	var oldest time.Time
	for _, b := range good {
		first, err1 := parseSegment(b.First)
		last, err2 := parseSegment(b.Last)
		if err1 != nil || err2 != nil || first.timeline != last.timeline {
			continue
		}
		for _, l := range path {
			if l.timeline != first.timeline || b.StartLSN < l.begin || b.StopLSN > l.end {
				continue
			}
			if oldest.IsZero() || b.Stop.Before(oldest) {
				oldest = b.Stop
			}
			if (target.IsZero() || b.Stop.Before(target)) && b.StopLSN > found.StopLSN {
				found = b
			}
		}
	}
	switch {
	case found.Label != "":
		return found, nil
	case oldest.IsZero():
		return found, problem(ReasonTimeline, fmt.Sprintf("no backup leads to timeline %d", path[len(path)-1].timeline))
	}
	return found, problem(ReasonTooOld, "the oldest possible moment is after "+oldest.UTC().Format(time.RFC3339))
}

// follow goes through the change files after the backup, in the order of
// Postgres. Postgres ends at the first file that is missing, and does not say
// that there are later ones. So this function must find them.
//
// A file that is missing can have commits that a client saw. If anything proves
// later changes, the newest data is not known, and there is no plan for it. The
// time between two uploads proves nothing about this.
func (p *Plan) follow(stored arrivals, path []leg, b Backup, all []Backup) error {
	number := func(name string) uint64 {
		s, _ := parseSegment(name)
		n, _ := s.number(p.SegmentSize)
		return n
	}
	i := 0
	for path[i].timeline != p.BackupTimeline {
		i++
	}
	n := number(b.First)
	var reached time.Time
	for ; ; n++ {
		for i+1 < len(path) && uint64(path[i+1].begin)/p.SegmentSize <= n {
			i++
		}
		file := stored[path[i].timeline][n]
		if !file.usable {
			break
		}
		p.End, reached = segmentAt(path[i].timeline, n, p.SegmentSize).String(), file.at
	}
	end := path[len(path)-1].timeline
	gap := Gap{Missing: segmentAt(path[i].timeline, n, p.SegmentSize).String(), Safe: p.End, Received: reached}
	later, newest := stored.from(end, n)
	if gap.Later = later; later > 0 {
		gap.Last = segmentAt(end, newest, p.SegmentSize).String()
	}
	if p.End == "" || n <= number(b.Last) {
		gap.Safe, gap.Received = "", time.Time{}
		return gap.problem(ReasonGap)
	}
	// A new timeline begins inside a file, and the old timeline has a file with
	// the same number. Postgres reads the old one if the new one is missing. The
	// result can then have changes that a restore removed.
	if i > 0 && uint64(path[i].begin)/p.SegmentSize == n {
		return gap.problem(ReasonTimeline)
	}

	proof := i < len(path)-1 || later > 0
	for _, other := range all {
		// Also a damaged backup proves that the database was there.
		last, err := parseSegment(other.Last)
		proof = proof || err == nil && last.timeline == end && number(other.Last) >= n
	}
	if p.Target.IsZero() {
		if proof {
			return gap.problem(ReasonGap)
		}
		return nil
	}
	p.End = ""
	switch {
	case i == len(path)-1 && (reached.IsZero() || !reached.Add(clockError).Before(p.Target)):
		// Postgres itself decides if it reaches the target.
		if proof {
			p.Gap = &gap
		}
		return nil
	case proof:
		return gap.problem(ReasonGap)
	}
	return problem(ReasonTooNew, "the last change is from about "+reached.UTC().Format(time.RFC3339))
}
