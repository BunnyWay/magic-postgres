package restore

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"time"
)

// Lineage is what a start knows about the timelines of its database, and of its
// place in S3. A place with changes of a timeline, but without the history file
// of it, refuses each restore: see timelines.path.
type Lineage struct {
	// Timeline is the one of the database, and Newest is the newest change file
	// that the volume completed on it, or the one after.
	Timeline uint32
	Newest   string
	// SegmentSize is the size of the change files.
	SegmentSize uint64
	// Volume and Stored are all history files on the volume, and in the place. A
	// file that nobody can read has no content.
	Volume, Stored []History
	// Extents has each timeline in the place. If no history file is missing there,
	// it can be empty.
	Extents map[uint32]Extent
	// Unclear means that a part of the place is not known, for example the begin of
	// a backup.
	Unclear bool
}

// Extent is what a place has of one timeline.
type Extent struct {
	// First and Last are the oldest and the newest change file, also of the backups.
	First, Last string
	// Backup is where the oldest backup begins, or zero without a backup.
	Backup LSN
}

// Fault is why a place has no correct history, and why no upload is safe.
type Fault int

const (
	// NoFault means that the place is complete after an upload of the missing files.
	NoFault Fault = iota
	// FaultConflict means that the place does not agree with the volume.
	FaultConflict
	// FaultNoSource means that the volume has no correct file for the place.
	FaultNoSource
)

// HistoryName is the name of the file for a timeline.
func HistoryName(timeline uint32) string { return fmt.Sprintf("%08X.history", timeline) }

// Wanted returns the timelines that need a history file, and have none in the
// place: each one with change files there, and the one of the database. Timeline 1
// never has such a file.
func (l Lineage) Wanted() (wanted []uint32) {
	stored := byName(l.Stored)
	lacks := func(id uint32) bool { _, ok := stored[HistoryName(id)]; return id > 1 && !ok }
	for id := range l.Extents {
		if lacks(id) {
			wanted = append(wanted, id)
		}
	}
	if _, ok := l.Extents[l.Timeline]; !ok && lacks(l.Timeline) {
		wanted = append(wanted, l.Timeline)
	}
	slices.Sort(wanted)
	return wanted
}

// Renewable tells if a new place gets a complete history from this volume.
func (l Lineage) Renewable() bool {
	l.Stored, l.Extents, l.Unclear = nil, nil, false
	_, fault, _ := l.Missing()
	return fault == NoFault
}

// Missing returns the history files of the volume that the place needs, with the
// lowest timeline first. With a fault, there are none, because one doubt is a
// doubt about all. The fault then names one file, or no file if more than one is
// wrong. A new place also gets the files of the earlier timelines.
//
// This looks only at names and positions. The caller must prove that the changes
// in the place are from this database.
func (l Lineage) Missing() (missing []History, fault Fault, file string) {
	volume, stored := byName(l.Volume), byName(l.Stored)
	for _, name := range slices.Sorted(maps.Keys(stored)) {
		h := stored[name]
		own, ok := volume[name]
		if _, err := readHistories([]History{h}); err != nil || ok && !bytes.Equal(own.Content, h.Content) {
			return nil, FaultConflict, name
		}
	}
	if _, err := readHistories(l.Stored); err != nil {
		return nil, FaultConflict, ""
	}
	wanted := l.Wanted()
	if len(wanted) == 0 {
		return nil, NoFault, ""
	}

	name := HistoryName(l.Timeline)
	current, ok := volume[name]
	if !ok {
		current, ok = stored[name]
	}
	var known []History
	if ok {
		known = append(known, current)
	}
	t, err := readHistories(known)
	if err != nil {
		return nil, FaultNoSource, name
	}
	path, err := t.path(l.Timeline)
	if err != nil {
		return nil, FaultNoSource, name
	}
	if len(l.Stored)+len(l.Extents) == 0 {
		for _, part := range path[:len(path)-1] {
			if _, ok := volume[HistoryName(part.timeline)]; ok {
				wanted = append(wanted, part.timeline)
			}
		}
		slices.Sort(wanted)
	}
	if _, err := readHistories(l.Volume); err != nil {
		return nil, FaultNoSource, HistoryName(wanted[0])
	}
	for _, id := range wanted {
		h, ok := volume[HistoryName(id)]
		if !ok || !slices.ContainsFunc(path, func(part leg) bool { return part.timeline == id }) {
			return nil, FaultNoSource, HistoryName(id)
		}
		missing = append(missing, h)
	}

	all := slices.Clone(l.Stored)
	for _, h := range l.Volume {
		if _, ok := stored[h.Name]; !ok {
			all = append(all, h)
		}
	}
	if t, err = readHistories(all); err != nil || l.Unclear {
		return nil, FaultConflict, ""
	}
	// Also a timeline with a history file must agree: one that does not is no part
	// of the same history.
	for _, id := range slices.Sorted(maps.Keys(l.Extents)) {
		if path, err := t.path(id); err != nil || !l.agrees(path[len(path)-1], l.Extents[id]) {
			return nil, FaultConflict, HistoryName(id)
		}
	}
	return missing, NoFault, ""
}

// Newest is the plan of a restore for the newest data, if the place also had the
// added history files. It has the same rules as each restore.
func (a Archive) Newest(major string, added ...History) (Plan, error) {
	a.Histories = slices.Concat(a.Histories, added)
	return choose(a, major, time.Time{}, time.Now())
}

// Begin returns where the timeline of a history file begins, and its parent.
func (h History) Begin() (parent uint32, at LSN, err error) {
	t, err := readHistories([]History{h})
	if err != nil {
		return 0, 0, err
	}
	path := t.paths[t.highest]
	return path[len(path)-2].timeline, path[len(path)-1].begin, nil
}

// agrees tells if all changes of a timeline in the place can be from this
// database: none is before the begin of the timeline, and none of the current
// timeline is newer than the volume.
func (l Lineage) agrees(part leg, e Extent) bool {
	number := func(name string) (uint64, bool) {
		s, err := parseSegment(name)
		n, ok := s.number(max(l.SegmentSize, 1))
		return n, err == nil && ok && s.timeline == part.timeline
	}
	first, ok1 := number(e.First)
	last, ok2 := number(e.Last)
	if l.SegmentSize == 0 || !ok1 || !ok2 || first < uint64(part.begin)/l.SegmentSize || e.Backup != 0 && e.Backup < part.begin {
		return false
	}
	if part.timeline != l.Timeline {
		return true
	}
	newest, ok := number(l.Newest)
	return ok && last <= newest
}

func byName(list []History) map[string]History {
	all := map[string]History{}
	for _, h := range list {
		all[h.Name] = h
	}
	return all
}
