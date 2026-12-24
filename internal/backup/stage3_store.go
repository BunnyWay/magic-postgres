package backup

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Store keeps the journal in a file on the volume, but outside the database.
// Its folder must belong to the user of Postgres.
type Store struct {
	Path string
	// SystemID and SegmentSize are those of the database on the volume.
	SystemID    uint64
	SegmentSize int64
}

// Push is one request of Postgres to archive a file, after the backup tool ran.
type Push struct {
	// File is the name, without the folder.
	File   string
	Result Output
	// History is the content of a history file. Other files do not need it.
	History []byte
	// From and To are the change files that wait. The image gives them up if this
	// file fails. Both are empty while the volume has space.
	From, To Segment
	// Written is when Postgres completed the file. It is zero if nobody knows.
	Written time.Time
	At      time.Time
}

// Answer is what the image did with the file.
type Answer int

const (
	// TryAgain is the zero value: Postgres keeps the file.
	TryAgain Answer = iota
	Stored
	// Dropped means that the file is not in S3, and that the journal has the
	// gap. A log or an alert must show it.
	Dropped
)

// Acknowledge tells if Postgres may delete the file.
func (a Answer) Acknowledge() bool { return a == Stored || a == Dropped }

// Record writes the result to the journal, and then gives the answer. If the
// journal is not safe on the disk, Postgres must try again.
func (s Store) Record(p Push) (Answer, error) {
	text := string(p.Result.Stdout) + string(p.Result.Stderr)
	// The tool can drop a file, and then report success.
	stored := !p.Result.failed() && !strings.Contains(text, "dropped WAL file")
	giveUp := !stored && p.From != (Segment{})
	change := func(j *Journal) error {
		if !j.Outage.running() {
			j.Outage = Outage{Since: p.At}
		}
		return j.giveUp(p.From, p.To, p.At)
	}
	segment, err := ParseSegment(p.File)
	if err != nil {
		if giveUp && labelFilePattern.MatchString(p.File) {
			if err := s.update(change); err != nil {
				return TryAgain, err
			}
			return Dropped, nil
		}
		if !stored {
			return TryAgain, nil
		}
		if historyPattern.MatchString(p.File) {
			err := s.update(func(j *Journal) error {
				// Without a correct history, the chain starts again later.
				_ = j.history(p.File, p.History)
				return nil
			})
			if err != nil {
				return TryAgain, err
			}
		}
		return Stored, nil
	}
	switch {
	case stored:
		change = func(j *Journal) error {
			if j.Outage.running() {
				j.Outage.Until = p.At
			}
			return j.arrived(segment, p.Written, p.At)
		}
	case !giveUp:
		s.observe(p.At)
		return TryAgain, nil
	case segment != p.From && !s.inChain(segment):
		return TryAgain, errors.New("the file is not the first one that waits")
	}
	if err := s.update(change); err != nil {
		return TryAgain, err
	}
	if stored {
		return Stored, nil
	}
	return Dropped, nil
}

// labelFilePattern is a note of Postgres about a backup. No restore needs it.
var labelFilePattern = regexp.MustCompile(`^[0-9A-F]{24}\.[0-9A-F]{8}\.backup$`)

// observe records that S3 did not take a file. This is only for the alerts, so
// an error here has no effect.
func (s Store) observe(at time.Time) {
	if j, err := s.Read(); err == nil && !j.Outage.running() {
		_ = s.update(func(j *Journal) error {
			j.Outage = Outage{Since: at}
			return nil
		})
	}
}

// inChain tells if the journal already knows a file.
func (s Store) inChain(file Segment) bool {
	j, err := s.Read()
	return err == nil && j.reached(file)
}

// gaveUp tells if a file is in a gap that the image recorded before. Postgres
// can then delete it.
func (s Store) gaveUp(file string) bool {
	if labelFilePattern.MatchString(file) {
		file = file[:24]
	}
	segment, err := ParseSegment(file)
	if err != nil {
		return false
	}
	j, err := s.Read()
	if err != nil {
		return false
	}
	n, ok := segment.number(j.SegmentSize)
	return ok && slices.ContainsFunc(j.Gaps, func(g Gap) bool {
		from, to := j.numbers(g)
		return g.Reason == GapDropped && g.From.Timeline == segment.Timeline && n >= from && n <= to
	})
}

// close records that a verified full backup ends the gaps before it. It is
// false, and all gaps stay open, if there is a new gap after this backup.
func (s Store) close(b Backup) (closed bool, err error) {
	err = s.update(func(j *Journal) error {
		if closed = !j.NeedsFull([]Backup{b}); closed {
			j.close(b)
		}
		return nil
	})
	return closed, err
}

// reserveSize is much more than the journal needs.
const reserveSize = 1 << 20

func (s Store) reservePath() string { return s.Path + ".reserve" }

// reserve keeps space for the record of a gap, because the image needs this
// record exactly when the volume is full.
func (s Store) reserve() error {
	if info, err := os.Stat(s.reservePath()); err == nil && info.Size() == reserveSize {
		return nil
	}
	owner, group, err := ownerOf(filepath.Dir(s.Path))
	if err != nil {
		return err
	}
	// Some file systems store zeros without space.
	content := make([]byte, reserveSize)
	rand.Read(content)
	return replace(s.reservePath(), content, 0o600, owner, group)
}

// withReserve writes something, and gives the reserve back if the volume is
// full.
func (s Store) withReserve(write func() error) error {
	err := write()
	if !errors.Is(err, syscall.ENOSPC) && !errors.Is(err, syscall.EDQUOT) {
		return err
	}
	if os.Remove(s.reservePath()) != nil {
		return err
	}
	return write()
}

// ownerOf returns the owner for a new file in a folder. The supervisor runs as
// root, but Postgres must be able to write.
func ownerOf(folder string) (owner, group int, err error) {
	info, err := os.Stat(folder)
	if err != nil {
		return -1, -1, err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && os.Geteuid() == 0 {
		return int(stat.Uid), int(stat.Gid), nil
	}
	return -1, -1, nil
}

// Verify compares the chain with the files in S3. "from" is the first change
// file of the oldest backup to protect. "to" is Last of a journal from before
// the listing, because newer files are not in it.
func (s Store) Verify(stored map[Segment]bool, from, to Segment, at time.Time) error {
	return s.update(func(j *Journal) error { return j.verify(stored, from, to, at) })
}

// Read returns the journal. A journal that is missing, damaged, or from a
// different database gives an empty one, which needs a full backup.
func (s Store) Read() (*Journal, error) {
	if s.SystemID == 0 || !validSize(s.SegmentSize) {
		return nil, errors.New("the journal needs the identity and the file size of the database")
	}
	empty := &Journal{SystemID: s.SystemID, SegmentSize: s.SegmentSize}
	content, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return nil, err
	}
	var j Journal
	switch err := json.Unmarshal(content, &j); {
	case err != nil || !j.valid():
		empty.Restarted = "the old journal was damaged"
	case j.SystemID != s.SystemID || j.SegmentSize != s.SegmentSize:
		empty.Restarted = "the old journal was from a different database"
	default:
		return &j, nil
	}
	return empty, nil
}

// valid tells if the content can be correct.
func (j *Journal) valid() bool {
	if !validSize(j.SegmentSize) || (j.First == Segment{}) != (j.Last == Segment{}) {
		return false
	}
	first, ok1 := j.First.number(j.SegmentSize)
	last, ok2 := j.Last.number(j.SegmentSize)
	if !ok1 || !ok2 || first > last || j.First.Timeline > j.Last.Timeline {
		return false
	}
	for _, b := range j.Branches {
		if b.Parent == 0 || b.Parent >= b.Timeline {
			return false
		}
	}
	for _, g := range j.Gaps {
		from, ok1 := g.From.number(j.SegmentSize)
		to, ok2 := g.To.number(j.SegmentSize)
		if !ok1 || !ok2 || from > to || g.From.Timeline != g.To.Timeline {
			return false
		}
	}
	return true
}

// update changes the journal. Only one process does this at a time.
func (s Store) update(change func(*Journal) error) error {
	folder, err := os.Open(filepath.Dir(s.Path))
	if err != nil {
		return err
	}
	// The lock ends with the file.
	defer folder.Close()
	for {
		if err = syscall.Flock(int(folder.Fd()), syscall.LOCK_EX); !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return err
	}
	j, err := s.Read()
	if err != nil {
		return err
	}
	if err := change(j); err != nil {
		return err
	}
	content, err := json.Marshal(j)
	if err != nil {
		return err
	}
	owner, group, err := ownerOf(filepath.Dir(s.Path))
	if err != nil {
		return err
	}
	return s.withReserve(func() error { return replace(s.Path, content, 0o600, owner, group) })
}
