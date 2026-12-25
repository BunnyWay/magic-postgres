package backup

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

// Segment names one change file of Postgres.
type Segment struct {
	// Timeline grows by one at the end of each restore.
	Timeline  uint32
	high, low uint32
}

var segmentPattern = regexp.MustCompile(`^[0-9A-F]{24}$`)

// ParseSegment reads the name of a change file. It refuses the other files
// that Postgres archives.
func ParseSegment(name string) (Segment, error) {
	if !segmentPattern.MatchString(name) {
		return Segment{}, errors.New("not the name of a change file")
	}
	part := func(i int) uint32 {
		n, _ := strconv.ParseUint(name[i:i+8], 16, 32)
		return uint32(n)
	}
	s := Segment{part(0), part(8), part(16)}
	if s.Timeline == 0 {
		return Segment{}, errors.New("a change file must have a timeline")
	}
	return s, nil
}

func (s Segment) String() string { return fmt.Sprintf("%08X%08X%08X", s.Timeline, s.high, s.low) }

func (s Segment) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

func (s *Segment) UnmarshalText(text []byte) (err error) {
	*s, err = ParseSegment(string(text))
	return err
}

// validSize tells if Postgres can have change files of this size.
func validSize(size int64) bool { return size >= 1<<20 && size <= 1<<30 && size&(size-1) == 0 }

// number is the position in the sequence of change files. It does not depend
// on the timeline. It is not ok if this file size cannot have the name.
func (s Segment) number(size int64) (n uint64, ok bool) {
	if !validSize(size) {
		return 0, false
	}
	each := uint64(1<<32) / uint64(size)
	return uint64(s.high)*each + uint64(s.low), uint64(s.low) < each
}

func segmentAt(timeline uint32, n uint64, size int64) Segment {
	each := uint64(1<<32) / uint64(size)
	return Segment{timeline, uint32(n / each), uint32(n % each)}
}
