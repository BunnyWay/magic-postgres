package restore

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// State is what a place in S3 holds.
type State int

const (
	// Unknown is the zero value: nobody could read the place.
	Unknown State = iota
	// Empty needs a proof, for example a full list without files.
	Empty
	// Unclear has files, but no backup that a restore can use. It is also a
	// place that belongs to a different database.
	Unclear
	Usable
)

// Archive is what one look at a place found.
type Archive struct {
	State State
	// SystemID and Major are those of the newest database in the place.
	SystemID uint64
	Major    string
	Backups  []Backup
	// Files are the change files of this database that have content.
	Files []File
	// Histories are all history files of this database.
	Histories []History
}

// Backup is one backup.
type Backup struct {
	Label string
	// First and Last are the names of the change files that make it correct.
	First, Last       string
	StartLSN, StopLSN LSN
	Stop              time.Time
	// Good means that no check found a problem.
	Good bool
}

// File is one change file.
type File struct {
	Name string
	// At is when S3 received it.
	At time.Time
	// Empty means that the file has no content, so a restore cannot use it.
	Empty bool
}

// History is one file that Postgres writes when a new timeline begins.
type History struct {
	Name    string
	Content []byte
	// At is when S3 received it. This is the begin of the timeline.
	At time.Time
}

// LSN is a position in the changes.
type LSN uint64

var lsnPattern = regexp.MustCompile(`^([0-9A-Fa-f]{1,8})/([0-9A-Fa-f]{1,8})$`)

// ParseLSN reads a position, for example "0/00900028".
func ParseLSN(text string) (LSN, error) {
	m := lsnPattern.FindStringSubmatch(text)
	if m == nil {
		return 0, errors.New("not a position in the changes")
	}
	high, _ := strconv.ParseUint(m[1], 16, 32)
	low, _ := strconv.ParseUint(m[2], 16, 32)
	return LSN(high<<32 | low), nil
}

// segment is the name of a change file. The backup package has the same type,
// but does not export the position. Stage 4B can join them.
type segment struct{ timeline, high, low uint32 }

var segmentPattern = regexp.MustCompile(`^[0-9A-F]{24}$`)

func parseSegment(name string) (segment, error) {
	if !segmentPattern.MatchString(name) || name[:8] == "00000000" {
		return segment{}, errors.New("not the name of a change file")
	}
	part := func(i int) uint32 {
		n, _ := strconv.ParseUint(name[i:i+8], 16, 32)
		return uint32(n)
	}
	return segment{part(0), part(8), part(16)}, nil
}

func (s segment) String() string { return fmt.Sprintf("%08X%08X%08X", s.timeline, s.high, s.low) }

// number is the position in the sequence of change files. It is not ok if a
// file of this size cannot have the name.
func (s segment) number(size uint64) (n uint64, ok bool) {
	each := (1 << 32) / size
	return uint64(s.high)*each + uint64(s.low), uint64(s.low) < each
}

func segmentAt(timeline uint32, n, size uint64) segment {
	each := (1 << 32) / size
	return segment{timeline, uint32(n / each), uint32(n % each)}
}

// segmentSize finds the size of the change files. The backup tool does not
// report it, but gives a position and the name of its file. The result is zero
// if more than one size fits, or none.
func segmentSize(backups []Backup) (found uint64) {
	fits := func(name string, position LSN, size uint64) bool {
		s, err := parseSegment(name)
		return err == nil && segmentAt(s.timeline, uint64(position)/size, size) == s
	}
	for size := uint64(1 << 20); size <= 1<<30; size *= 2 {
		all := len(backups) > 0
		for _, b := range backups {
			// A backup can end at the border of a file. Its name is then the one
			// before the border.
			all = all && fits(b.First, b.StartLSN, size) &&
				(fits(b.Last, b.StopLSN, size) || b.StopLSN > 0 && fits(b.Last, b.StopLSN-1, size))
		}
		if !all {
			continue
		}
		if found != 0 {
			return 0
		}
		found = size
	}
	return found
}

// leg is the part of a path that is on one timeline.
type leg struct {
	timeline   uint32
	begin, end LSN
}

const noEnd = ^LSN(0)

// timelines has the path to each timeline, and when each one began.
type timelines struct {
	paths   map[uint32][]leg
	began   map[uint32]time.Time
	highest uint32
}

var historyPattern = regexp.MustCompile(`^([0-9A-F]{8})\.history$`)

func readHistories(histories []History) (*timelines, error) {
	wrong := func(detail string) error { return problem(ReasonTimeline, detail) }
	t := &timelines{paths: map[uint32][]leg{}, began: map[uint32]time.Time{}}
	for _, h := range histories {
		m := historyPattern.FindStringSubmatch(h.Name)
		if m == nil {
			return nil, wrong("a history file has a wrong name")
		}
		n, _ := strconv.ParseUint(m[1], 16, 32)
		id := uint32(n)
		if id < 2 || t.paths[id] != nil {
			return nil, wrong("a history file is there two times, or has a wrong number")
		}
		var path []leg
		var begin LSN
		for line := range strings.Lines(string(h.Content)) {
			if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
				continue
			}
			fields := strings.Split(line, "\t")
			if len(fields) < 2 {
				return nil, wrong("a history file has a wrong line")
			}
			parent, err1 := strconv.ParseUint(fields[0], 10, 32)
			end, err2 := ParseLSN(fields[1])
			if err1 != nil || err2 != nil || parent == 0 || uint32(parent) >= id || end <= begin ||
				len(path) > 0 && uint32(parent) <= path[len(path)-1].timeline {
				return nil, wrong("a history file has a wrong line")
			}
			path = append(path, leg{uint32(parent), begin, end})
			begin = end
		}
		if len(path) == 0 {
			return nil, wrong("a history file is empty")
		}
		t.paths[id] = append(path, leg{id, begin, noEnd})
		t.began[id] = h.At
		t.highest = max(t.highest, id)
	}
	// Two histories must agree about the timelines that they share.
	for _, path := range t.paths {
		for i, l := range path {
			if own := t.paths[l.timeline]; own != nil && (len(own) != i+1 || !slices.Equal(own[:i], path[:i])) {
				return nil, wrong("two history files are different")
			}
		}
	}
	return t, nil
}

// path returns the way to a timeline, with the oldest part first.
func (t *timelines) path(id uint32) ([]leg, error) {
	if path := t.paths[id]; path != nil {
		return path, nil
	}
	if id == 1 {
		return []leg{{1, 0, noEnd}}, nil
	}
	return nil, problem(ReasonTimeline, fmt.Sprintf("the history file of timeline %d is missing", id))
}

// at finds the timeline that the running database used at a moment. This is the
// newest one that began before. The moment can be on a timeline that a later
// restore left, and then the state of this moment is only there.
func (t *timelines) at(moment time.Time) (uint32, error) {
	ids := []uint32{}
	for id := range t.paths {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var found uint32 = 1
	var last time.Time
	for _, id := range ids {
		began := t.began[id]
		if began.IsZero() || began.Before(last) {
			return 0, problem(ReasonTimeline, "nobody knows when each timeline began")
		}
		last = began
		if moment.Sub(began).Abs() < clockError {
			return 0, problem(ReasonUnclear, "a restore ended at "+began.UTC().Format(time.RFC3339)+". Select a moment that is more than 1 minute away from it")
		}
		if began.Before(moment) {
			found = id
		}
	}
	return found, nil
}
