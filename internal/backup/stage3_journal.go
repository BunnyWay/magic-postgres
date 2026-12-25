package backup

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Journal records which change files reached S3. Postgres cannot tell, because
// it counts a dropped file as a stored one.
//
// The chain goes from First to Last. It has all change files, except those in
// Gaps. If the journal cannot prove a connection, the chain starts again, and
// a new full backup is necessary.
type Journal struct {
	SystemID    uint64 `json:",string"`
	SegmentSize int64
	First       Segment `json:",omitzero"`
	Last        Segment `json:",omitzero"`
	// LastArrival is when the newest file reached S3.
	LastArrival time.Time `json:",omitzero"`
	// LastWritten is when Postgres completed that file. It is earlier than
	// LastArrival, because a file can wait. It is zero if nobody knows it, or if
	// the file is not in the chain now.
	LastWritten time.Time `json:",omitzero"`
	Gaps        []Gap     `json:",omitempty"`
	// Outage is the last time when S3 did not take the files.
	Outage   Outage   `json:",omitzero"`
	Branches []Branch `json:",omitempty"`
	// Restarted tells why an older journal was not used. It has no text of a
	// file.
	Restarted string `json:",omitempty"`
}

// Gap is a part of the chain that is not in S3. No restore can go into it or
// over it.
type Gap struct {
	From, To Segment
	Reason   string
	// Since is when Postgres completed the last file before the gap, so the
	// missing changes come after it. It is not the time of a commit: a commit can
	// get its time shortly before Postgres writes it. It is zero if nobody knows.
	Since time.Time `json:",omitzero"`
	// At is when the image found the gap. This can be hours after Since.
	At time.Time
	// Closed is the full backup after the gap, after the tool read and checked
	// it. Until then, the gap is open, and nothing protects the newest changes.
	Closed string `json:",omitempty"`
}

// Outage begins with an upload that failed. Only an upload that worked ends it.
type Outage struct {
	Since time.Time `json:",omitzero"`
	Until time.Time `json:",omitzero"`
}

// running tells if S3 did not return yet.
func (o Outage) running() bool { return !o.Since.IsZero() && o.Until.IsZero() }

// The reasons for a gap.
const (
	// GapDropped is a decision of the image, to protect the volume.
	GapDropped = "dropped"
	// GapNotSeen means that Postgres went on without a report about the file.
	GapNotSeen = "not seen"
	// GapLost means that a file reached S3, but is not there now.
	GapLost = "lost"
)

// Branch is the point where a timeline leaves its parent. Number is the first
// change file of the new timeline.
type Branch struct {
	Timeline, Parent uint32
	Number           uint64
}

var errSegmentSize = errors.New("the change file does not match the file size of the database")

// arrived records a file that is in S3. "written" is when Postgres completed it.
func (j *Journal) arrived(s Segment, written, at time.Time) error {
	n, ok := s.number(j.SegmentSize)
	if !ok {
		return errSegmentSize
	}
	if j.advance(s, n, at) {
		if written.After(at) {
			// The clock changed.
			written = time.Time{}
		}
		j.LastArrival, j.LastWritten = at, written
	} else if j.timeline(n) == s.Timeline {
		j.fill(n)
	}
	return nil
}

// giveUp records that the image gives up all files from one to the other. A
// file that arrived before stays in the chain.
func (j *Journal) giveUp(from, to Segment, at time.Time) error {
	first, ok1 := from.number(j.SegmentSize)
	end, ok2 := to.number(j.SegmentSize)
	if !ok1 || !ok2 || from.Timeline != to.Timeline || end < first {
		return errSegmentSize
	}
	if j.advance(from, first, at) {
		j.gap(first, first, GapDropped, at)
	}
	last, _ := j.Last.number(j.SegmentSize)
	if j.Last.Timeline == to.Timeline && last < end {
		j.Last = to
		j.gap(last+1, end, GapDropped, at)
	}
	return nil
}

// advance moves the end of the chain to a file. It is false if the file is not
// newer.
func (j *Journal) advance(s Segment, n uint64, at time.Time) bool {
	first, _ := j.First.number(j.SegmentSize)
	last, _ := j.Last.number(j.SegmentSize)
	switch {
	case s.Timeline < j.Last.Timeline, s.Timeline == j.Last.Timeline && n <= last:
		return false
	case s.Timeline > j.Last.Timeline:
		branch, ok := j.branch(s.Timeline)
		if !ok || branch.Parent != j.Last.Timeline || n < branch.Number || first >= branch.Number {
			j.First, j.Last, j.Gaps, j.LastWritten = s, s, nil, time.Time{}
			return true
		}
		// The rest of the old timeline does not belong to the chain.
		if last >= branch.Number {
			last, j.LastWritten = branch.Number-1, time.Time{}
		}
		j.cut(branch.Number)
	}
	j.Last = s
	if n > last+1 {
		j.gap(last+1, n-1, GapNotSeen, at)
	}
	return true
}

func (j *Journal) branch(timeline uint32) (Branch, bool) {
	i := slices.IndexFunc(j.Branches, func(b Branch) bool { return b.Timeline == timeline })
	if i < 0 {
		return Branch{}, false
	}
	return j.Branches[i], true
}

// timeline tells which timeline of the chain has a position.
func (j *Journal) timeline(n uint64) uint32 {
	t := j.Last.Timeline
	for {
		// A parent is always smaller, so this ends.
		b, ok := j.branch(t)
		if !ok || n >= b.Number {
			return t
		}
		t = b.Parent
	}
}

// numbers returns the positions of a gap.
func (j *Journal) numbers(g Gap) (from, to uint64) {
	from, _ = g.From.number(j.SegmentSize)
	to, _ = g.To.number(j.SegmentSize)
	return from, to
}

// gap adds a part that is missing. A gap has one timeline and one reason.
func (j *Journal) gap(from, to uint64, reason string, at time.Time) {
	since := j.LastWritten
	if reason == GapLost || since.After(at) {
		// A lost file is not at the end of the chain, so newer ones arrived.
		since = time.Time{}
	}
	for from <= to {
		t := j.timeline(from)
		end := to
		for _, b := range j.Branches {
			if b.Number > from && b.Number <= end && j.timeline(b.Number) != t {
				end = b.Number - 1
			}
		}
		g := Gap{From: segmentAt(t, from, j.SegmentSize), To: segmentAt(t, end, j.SegmentSize), Reason: reason, Since: since, At: at}
		if i := len(j.Gaps) - 1; i >= 0 && j.Gaps[i].Reason == reason && j.Gaps[i].Closed == "" && j.Gaps[i].To == segmentAt(t, from-1, j.SegmentSize) {
			j.Gaps[i].To = g.To
		} else {
			j.Gaps = append(j.Gaps, g)
		}
		from = end + 1
	}
}

// fill closes one position in a gap.
func (j *Journal) fill(n uint64) {
	var gaps []Gap
	for _, g := range j.Gaps {
		from, to := j.numbers(g)
		if n < from || n > to {
			gaps = append(gaps, g)
			continue
		}
		if n > from {
			before := g
			before.To = segmentAt(g.From.Timeline, n-1, j.SegmentSize)
			gaps = append(gaps, before)
		}
		if n < to {
			after := g
			after.From = segmentAt(g.From.Timeline, n+1, j.SegmentSize)
			gaps = append(gaps, after)
		}
	}
	j.Gaps = gaps
}

// cut removes the gaps from a position on.
func (j *Journal) cut(n uint64) {
	var gaps []Gap
	for _, g := range j.Gaps {
		from, to := j.numbers(g)
		if from >= n {
			continue
		}
		if to >= n {
			g.To = segmentAt(g.From.Timeline, n-1, j.SegmentSize)
		}
		gaps = append(gaps, g)
	}
	j.Gaps = gaps
}

func (j *Journal) missing(n uint64) bool {
	return slices.ContainsFunc(j.Gaps, func(g Gap) bool {
		from, to := j.numbers(g)
		return n >= from && n <= to
	})
}

// NeedsFull tells if no good full backup has a complete chain after it.
func (j *Journal) NeedsFull(backups []Backup) bool {
	_, ok := j.covering(backups)
	return !ok
}

// covering returns the newest good full backup with a complete chain after it.
func (j *Journal) covering(backups []Backup) (Backup, bool) {
	first, ok := j.First.number(j.SegmentSize)
	if !ok || j.First == (Segment{}) {
		return Backup{}, false
	}
	for _, b := range slices.Backward(backups) {
		n, ok := b.First.number(j.SegmentSize)
		if !ok || !b.Full() || !b.Good() || n < first || b.First.Timeline != j.timeline(n) {
			continue
		}
		if !slices.ContainsFunc(j.Gaps, func(g Gap) bool {
			_, to := j.numbers(g)
			return to >= n
		}) {
			return b, true
		}
	}
	return Backup{}, false
}

// Exposed goes from the first open gap to the last one. S3 can have files
// between them, but no restore can use these.
type Exposed struct {
	First Gap
	To    Segment
	// Dropped is the last open gap that the image made. It can be empty.
	Dropped Gap
}

// open returns all gaps that no verified full backup closed. The order is that
// of the chain, because the image can find an earlier gap later.
func (j *Journal) open() (e Exposed, ok bool) {
	var first, end, dropped uint64
	for _, g := range j.Gaps {
		if g.Closed != "" {
			continue
		}
		from, to := j.numbers(g)
		if !ok || from < first {
			e.First, first = g, from
		}
		if !ok || to > end {
			e.To, end = g.To, to
		}
		if g.Reason == GapDropped && (e.Dropped == Gap{} || to > dropped) {
			e.Dropped, dropped = g, to
		}
		ok = true
	}
	return e, ok
}

// close records the full backup that ends all gaps before it.
func (j *Journal) close(b Backup) {
	n, ok := b.First.number(j.SegmentSize)
	for i := range j.Gaps {
		if _, to := j.numbers(j.Gaps[i]); ok && to < n && j.Gaps[i].Closed == "" {
			j.Gaps[i].Closed = b.Label
		}
	}
}

// reached tells if the chain is at a file, or after it.
func (j *Journal) reached(s Segment) bool {
	n, ok1 := s.number(j.SegmentSize)
	last, ok2 := j.Last.number(j.SegmentSize)
	return ok1 && ok2 && (j.Last.Timeline > s.Timeline || j.Last.Timeline == s.Timeline && last >= n)
}

// verify compares a part of the chain with the files that are in S3.
func (j *Journal) verify(stored map[Segment]bool, from, to Segment, at time.Time) error {
	first, ok1 := j.First.number(j.SegmentSize)
	last, ok2 := j.Last.number(j.SegmentSize)
	begin, ok3 := from.number(j.SegmentSize)
	end, ok4 := to.number(j.SegmentSize)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return errSegmentSize
	}
	for n := max(first, begin); n <= min(last, end); n++ {
		if !stored[segmentAt(j.timeline(n), n, j.SegmentSize)] && !j.missing(n) {
			j.gap(n, n, GapLost, at)
		}
	}
	return nil
}

var (
	historyPattern = regexp.MustCompile(`^([0-9A-F]{8})\.history$`)
	branchPattern  = regexp.MustCompile(`^(\d{1,10})\t([0-9A-F]{1,8})/([0-9A-F]{1,8})(\t|$)`)
)

// history reads the file that Postgres writes for a new timeline. Its last
// line is about the parent.
func (j *Journal) history(name string, content []byte) error {
	wrong := errors.New("the history file of the timeline is not correct")
	file := historyPattern.FindStringSubmatch(name)
	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	line := branchPattern.FindStringSubmatch(lines[len(lines)-1])
	if file == nil || line == nil || !validSize(j.SegmentSize) {
		return wrong
	}
	child, _ := strconv.ParseUint(file[1], 16, 32)
	parent, err := strconv.ParseUint(line[1], 10, 32)
	if err != nil || parent == 0 || parent >= child {
		return wrong
	}
	high, _ := strconv.ParseUint(line[2], 16, 32)
	low, _ := strconv.ParseUint(line[3], 16, 32)
	b := Branch{uint32(child), uint32(parent), (high<<32 | low) / uint64(j.SegmentSize)}
	j.Branches = slices.DeleteFunc(j.Branches, func(x Branch) bool { return x.Timeline == b.Timeline })
	j.Branches = append(j.Branches, b)
	return nil
}
