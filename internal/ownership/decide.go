package ownership

import "math"

// Volume is what the caller knows about the volume.
type Volume int

const (
	// VolumeUnknown is the zero value, and also each other state.
	VolumeUnknown Volume = iota
	// VolumeEmpty has no database.
	VolumeEmpty
	// VolumeData has a complete database.
	VolumeData
)

// Place is what the caller knows about the backups in S3.
type Place int

const (
	PlaceUnknown Place = iota
	// PlaceUnused means that S3 proves that there was never a backup.
	PlaceUnused
	PlaceUsed
)

// Facts are all inputs of the decision. There is no time in them.
type Facts struct {
	Reading ReadState
	// Record is only for Found.
	Record Record
	Volume Volume
	Place  Place
	Marker Marker
	Proof  Proof
}

// Action is the decision.
type Action int

const (
	Refuse Action = iota
	// CreateFirst creates the record.
	CreateFirst
	// Succeed replaces the record that the decision saw.
	Succeed
)

// Reason tells why the answer is Refuse.
type Reason int

const (
	NoReason Reason = iota
	RecordUnknown
	RecordInvalid
	RecordLost
	VolumeNotKnown
	MarkerInvalid
	NotAdopted
	PlaceNotUnused
	HeldByOther
	UncleanEnd
	StopNotPublished
	VolumeNotMarked
	VolumeStale
	VolumeNotProven
	GenerationsUsed
	// Raced and Uncertain come only from Keeper.Acquire. The caller can ask again.
	Raced
	Uncertain
)

func (r Reason) String() string {
	names := [...]string{
		NoReason:         "no reason",
		RecordUnknown:    "the backend gave no clear answer",
		RecordInvalid:    "the record is not valid, or is from a newer version",
		RecordLost:       "the volume had an owner, but the record is missing",
		VolumeNotKnown:   "the state of the volume is not known",
		MarkerInvalid:    "the marker on the volume is not readable, not writable, or not valid",
		NotAdopted:       "the volume has a database that never had an owner",
		PlaceNotUnused:   "there is no record, and no proof that the place was never used",
		HeldByOther:      "a different instance is the owner, and did not release",
		UncleanEnd:       "this volume, or its original, was in use, and there is no clean release",
		StopNotPublished: "this volume, or its original, stopped cleanly, but the record does not show it",
		VolumeNotMarked:  "the volume has a database, but no marker",
		VolumeStale:      "the data on the volume does not belong to the last owner",
		VolumeNotProven:  "the old owner ended, but the volume can be a copy",
		GenerationsUsed:  "there is no higher generation",
		Raced:            "a different instance was faster",
		Uncertain:        "it is not known if the write succeeded",
	}
	if r < 0 || int(r) >= len(names) {
		return "unknown reason"
	}
	return names[r]
}

// Decide selects what an instance without ownership may do. Each case that is
// not here refuses.
func Decide(f Facts) (Action, Reason) {
	switch {
	case f.Volume != VolumeEmpty && f.Volume != VolumeData:
		return Refuse, VolumeNotKnown
	case !f.Marker.valid():
		return Refuse, MarkerInvalid
	case f.Reading == Absent:
		return first(f)
	case f.Reading != Found:
		return Refuse, RecordUnknown
	case !f.Record.valid():
		return Refuse, RecordInvalid
	case f.Record.Claim.Generation == math.MaxUint64:
		return Refuse, GenerationsUsed
	case f.Record.Phase == Released:
		return released(f)
	}
	return held(f)
}

// first decides without a record.
func first(f Facts) (Action, Reason) {
	// The first try can stop before it creates the record.
	tried := f.Volume == VolumeEmpty && f.Marker.Base == Claim{} && f.Marker.Next.Generation == 1
	switch {
	case f.Marker != Marker{} && !tried:
		return Refuse, RecordLost
	case f.Volume != VolumeEmpty:
		return Refuse, NotAdopted
	case f.Place != PlaceUnused:
		return Refuse, PlaceNotUnused
	}
	return CreateFirst, NoReason
}

// released decides after a clean release. A copy of the released data is as
// good as the original: the first of them gets the ownership, and the other one
// is then stale. An empty volume has no data that can be stale, so its marker
// does not matter.
func released(f Facts) (Action, Reason) {
	last := f.Record.Claim
	switch {
	case f.Volume == VolumeEmpty:
		return Succeed, NoReason
	case f.Marker == Marker{}:
		return Refuse, VolumeNotMarked
	case f.Marker.Base == last && f.Marker.Clean:
		return Succeed, NoReason
	case f.Marker.Base == last, f.Marker.Next == last:
		return Refuse, UncleanEnd
	}
	return Refuse, VolumeStale
}

// held decides without a release. The marker alone never helps here, because a
// copy of the volume has the same marker while the owner runs.
func held(f Facts) (Action, Reason) {
	last := f.Record.Claim
	own := f.Marker.Base == last || f.Marker.Next == last
	if !f.Proof.Ended || f.Proof.Claim != last {
		switch {
		case f.Marker.Base == last && f.Marker.Clean:
			return Refuse, StopNotPublished
		case own:
			return Refuse, UncleanEnd
		}
		return Refuse, HeldByOther
	}
	switch {
	case f.Volume == VolumeEmpty:
		return Succeed, NoReason
	case f.Marker == Marker{}:
		return Refuse, VolumeNotMarked
	case !own:
		return Refuse, VolumeStale
	case !f.Proof.SameVolume:
		return Refuse, VolumeNotProven
	}
	return Succeed, NoReason
}
