package backup

import (
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/restore"
)

const (
	// historySize is much more than a history file or a label file needs.
	historySize = 1 << 20
	// comparedSegments is how many change files of a timeline the image compares.
	// One is a proof, and more of them only need time.
	comparedSegments = 4
)

// CheckHistories makes sure that the own place has the history files that a
// restore needs. It uploads a missing one only with a proof that it is correct. In
// each other case, WarnHistories has a warning. The only error is the end of the
// context: a database without this problem must start, and one with it too.
//
// Call it after Create, and before Postgres runs. The tool replaces a history file
// in S3 without a question, so this is the only part that uploads them.
func (s *Service) CheckHistories(ctx context.Context) error {
	limited, end := context.WithTimeout(ctx, s.historyTime)
	defer end()
	s.histories = nil
	if cause, details := s.settleHistories(limited); cause != nil {
		m, text := message.HistoryWrong.For(*cause)
		s.histories = func() { s.report(m, append([]string{text}, details...)...) }
	}
	return ctx.Err()
}

// HistoriesWrong tells if a restore from the own place cannot work.
func (s *Service) HistoriesWrong() bool { return s.histories != nil }

// WarnHistories repeats the warning of CheckHistories, when the database runs.
func (s *Service) WarnHistories() {
	if s.histories != nil {
		s.histories()
	}
}

// settleHistories returns no cause if the place is complete, also after a repair.
func (s *Service) settleHistories(ctx context.Context) (cause *message.HistoryCause, details []string) {
	l, pieces, err := s.lineage(ctx)
	if err != nil {
		return &message.HistoryUpload, []string{"The image cannot check the location: " + err.Error() + "."}
	}
	conflict := func(details ...string) (*message.HistoryCause, []string) {
		switch {
		case !l.Renewable():
			return &message.HistoryConflictOnly, details
		case s.encryption == EncryptedWithName:
			return &message.HistoryConflictName, details
		}
		return &message.HistoryConflict, details
	}
	p := place{Tool: s.tool, size: s.store.SegmentSize}
	// The last look proved that an empty place has no file.
	if !s.empty {
		if f, ok := s.awaitTimelines(ctx, &p, &l); !ok {
			return &message.HistoryUpload, []string{"The image cannot read the backup location: " + f.String() + "."}
		}
	}
	missing, fault, file := l.Missing()
	if file != "" {
		details = append(details, "The history file is "+file+".")
	}
	switch fault {
	case restore.FaultConflict:
		return conflict(details...)
	case restore.FaultNoSource:
		return &message.HistoryNoSource, details
	}
	// check is the look of a restore at the place after an upload.
	check := func() (*message.HistoryCause, []string) {
		switch proof, f := s.restorable(ctx, &p, &l); {
		case ctx.Err() != nil || proof == noAnswer:
			return &message.HistoryUpload, append(details, "The image cannot read the location after the upload: "+f.String()+".")
		case proof != proven:
			return &message.HistoryUpload, append(details, string(proof))
		}
		// If the mark stays, the next start only looks again.
		_ = os.Remove(s.openProof())
		return nil, nil
	}
	if len(missing) == 0 {
		// The file in S3 is correct, but the start that uploaded it has no proof.
		if s.proofIsOpen() {
			return check()
		}
		return nil, nil
	}
	repair := false
	for _, h := range missing {
		details = append(details, "The history file is "+h.Name+".")
		n, _ := ParseSegment(h.Name[:8] + "0000000000000000")
		e, ok := l.Extents[n.Timeline]
		if !ok {
			continue
		}
		repair = true
		switch proof, f := s.proves(ctx, &p, pieces, h, e); {
		case ctx.Err() != nil || proof == noAnswer:
			return &message.HistoryUpload, []string{"The history file is " + h.Name + ".", "The image cannot read the backup location: " + f.String() + "."}
		case proof != proven:
			return conflict("The history file is "+h.Name+".", string(proof))
		}
	}
	// The restore decides. It must accept the place with the new files.
	if repair {
		switch proof, f := s.restorable(ctx, &p, &l, missing...); {
		case ctx.Err() != nil || proof == noAnswer:
			return &message.HistoryUpload, append(details, "The image cannot read the backup location: "+f.String()+".")
		case proof != proven:
			return conflict(append(details, string(proof))...)
		}
		if err := s.markProof(); err != nil {
			return &message.HistoryUpload, append(details, "The image cannot write to the volume.")
		}
	}
	for _, h := range missing {
		if o := s.tool.Run(ctx, "archive-push", "--no-archive-async", answerTimeout, filepath.Join(s.wal(), h.Name)); o.failed() {
			return &message.HistoryUpload, []string{"The history file is " + h.Name + ".", "The upload failed: " + o.reason() + "."}
		}
	}
	// Only the content in S3 proves the upload.
	if f, ok := p.timelines(ctx, &l); !ok {
		return &message.HistoryUpload, []string{"The image cannot read the files after the upload: " + f.String() + "."}
	}
	if left, fault, _ := l.Missing(); fault != restore.NoFault || len(left) > 0 {
		return &message.HistoryUpload, []string{"S3 does not have the correct content after the upload."}
	}
	// Without changes of the timeline in S3, this is only the normal begin of it.
	if !repair {
		return nil, nil
	}
	if cause, details := check(); cause != nil {
		return cause, details
	}
	s.report(message.HistoryRepaired, details...)
	return nil, nil
}

// openProof is a file on the volume. It names a place that got a history file, and
// where no look of a restore succeeded after this. Without it, the next start finds
// the correct file in S3 and does not look again.
func (s *Service) openProof() string { return filepath.Join(s.state, "history-check") }

func (s *Service) ownPlace() string { return s.config.Bucket + "/" + s.config.Name }

func (s *Service) proofIsOpen() bool {
	content, err := os.ReadFile(s.openProof())
	return err == nil && string(content) == s.ownPlace()
}

func (s *Service) markProof() error {
	owner, group, err := ownerOf(s.state)
	if err != nil {
		return err
	}
	return replace(s.openProof(), []byte(s.ownPlace()), 0o600, owner, group)
}

// restorable asks the plan of a restore if it accepts the own place for the newest
// data, also with files that the place does not have yet. This needs the complete
// list, but only for a place that gets a history file, and until the first success.
//
// The plan does not see a segment without content. So this also looks at each folder
// from the backup of the plan on.
func (s *Service) restorable(ctx context.Context, p *place, l *restore.Lineage, added ...restore.History) (proof, Failure) {
	own, err := s.Source("")
	if err != nil {
		return noAnswer, FailureUnknown
	}
	a, err := own.Look(ctx)
	switch {
	case ctx.Err() != nil:
		return noAnswer, FailureTemporary
	case err != nil:
		return noAnswer, own.last
	}
	plan, err := a.Newest(s.major, added...)
	switch {
	case err != nil:
		return proof("A restore refuses this location: " + err.Error() + "."), FailureUnknown
	case plan.Timeline != l.Timeline:
		return otherTimeline, FailureUnknown
	}
	for _, name := range p.folders {
		if name[8:] < plan.First[8:16] {
			continue
		}
		if _, f, ok := p.segments(ctx, l, name); !ok {
			return noAnswer, f
		}
	}
	if l.Unclear {
		return unusable, FailureUnknown
	}
	return proven, FailureUnknown
}

// awaitTimelines asks again as long as time can help, and the context permits it.
func (s *Service) awaitTimelines(ctx context.Context, p *place, l *restore.Lineage) (Failure, bool) {
	for {
		f, ok := p.timelines(ctx, l)
		switch {
		case ok || ctx.Err() == nil && !f.Retry():
			return f, ok
		case pause(ctx) != nil:
			// The tool did not end its last answer.
			return FailureTemporary, false
		}
	}
}

// historyNames lists the history files on the volume. The folder pg_wal can be a
// link, also to a folder outside of the database.
func historyNames(wal string) (names []string) {
	entries, _ := os.ReadDir(wal)
	for _, e := range entries {
		if historyPattern.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

var redoPattern = regexp.MustCompile(`(?m)^Latest checkpoint's REDO WAL file: +([0-9A-F]{24})$`)

// lineage reads the volume. Postgres must not run. The pieces are the change files
// and the label files that Postgres completed. A file that nobody can read is no
// valid one, so it stays empty.
func (s *Service) lineage(ctx context.Context) (l restore.Lineage, pieces []string, err error) {
	cmd := s.tool.Command(ctx, "pg_controldata", "-D", s.config.Data)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	m := redoPattern.FindSubmatch(out)
	if err != nil || m == nil {
		return l, nil, errors.New("it cannot read the control file of the database")
	}
	newest, err := ParseSegment(string(m[1]))
	if err != nil {
		return l, nil, err
	}
	l.Timeline, l.SegmentSize = newest.Timeline, uint64(s.store.SegmentSize)
	// After a crash, there are newer files. Postgres marks each complete one.
	entries, _ := os.ReadDir(filepath.Join(s.wal(), "archive_status"))
	for _, e := range entries {
		name := strings.TrimSuffix(strings.TrimSuffix(e.Name(), ".ready"), ".done")
		n, err := ParseSegment(name)
		if err == nil && n.Timeline == l.Timeline && n.String() > newest.String() {
			newest = n
		}
		if err == nil || labelFilePattern.MatchString(name) {
			pieces = append(pieces, name)
		}
	}
	l.Newest = newest.String()
	for _, name := range historyNames(s.wal()) {
		h := restore.History{Name: name}
		if s.readPiece(name, func(r io.Reader) (err error) { h.Content, err = io.ReadAll(io.LimitReader(r, historySize)); return err }) != nil {
			h.Content = nil
		}
		l.Volume = append(l.Volume, h)
	}
	return l, pieces, nil
}

// readPiece reads one regular file of pg_wal. Postgres can write there, and the
// image runs as root, so it follows no link out of the folder.
func (s *Service) readPiece(name string, read func(io.Reader) error) error {
	folder, err := os.OpenRoot(s.wal())
	if err != nil {
		return err
	}
	defer folder.Close()
	if info, err := folder.Lstat(name); err != nil || !info.Mode().IsRegular() {
		return errors.Join(errors.New("not a file"), err)
	}
	f, err := folder.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	return read(f)
}

var walFolder = regexp.MustCompile(`^[0-9A-F]{16}$`)

// place is one look at the own place in S3. It never asks for the complete list,
// because this list grows with each change file, and the database waits.
type place struct {
	Tool
	// size is the size of the change files.
	size int64
	// archiveID is the folder of this database, and base is its path.
	archiveID, base string
	// folders are those with change files, in their order.
	folders []string
	lists   map[string]Listing
}

// list reads one folder, and only one time.
func (p *place) list(ctx context.Context, folder string) (l Listing, f Failure, ok bool) {
	if l, ok := p.lists[folder]; ok {
		return l, f, true
	}
	o := p.Run(ctx, "repo-ls", "--output=json", answerTimeout, folder)
	l, err := ParseListing(folder, o)
	if err != nil {
		return l, classify(string(o.Stderr)), false
	}
	p.lists[folder] = l
	return l, f, true
}

// get reads one small file that is in a list. If S3 itself gives no answer, it is
// not ok. Every other reason is a file that nobody can read, so it has no content.
func (p *place) get(ctx context.Context, file string) (content []byte, f Failure, ok bool) {
	o := p.Run(ctx, "repo-get", answerTimeout, file)
	if !o.failed() {
		return o.Stdout, f, true
	}
	switch f = classify(string(o.Stderr)); {
	case ctx.Err() != nil:
		return nil, FailureTemporary, false
	// The key could read the lists before.
	case f == FailureUnknown, f == FailurePassphrase, f == FailureDenied:
		return nil, f, true
	}
	return nil, f, false
}

// timelines reads all history files, and which timelines have none. Only if one is
// missing, it reads what the place has of each timeline.
func (p *place) timelines(ctx context.Context, l *restore.Lineage) (f Failure, ok bool) {
	l.Stored, l.Extents, l.Unclear = nil, map[uint32]restore.Extent{}, false
	p.lists, p.folders = map[string]Listing{}, nil
	info := p.info(ctx)
	if info.failed() {
		return classify(string(info.Stderr)), false
	}
	var answers []answer
	if err := json.Unmarshal(info.Stdout, &answers); err != nil || len(answers) != 1 || !answers[0].complete() {
		return classify(string(info.Stdout)), false
	}
	a, id := answers[0], 0
	for _, d := range *a.DB {
		id = max(id, d.ID)
	}
	p.archiveID = ""
	for _, c := range a.Archive {
		if c.Database.ID == id {
			p.archiveID = c.ID
		}
	}
	if id == 0 || !local(p.archiveID) {
		return FailureUnknown, false
	}
	p.base = "archive/" + Stanza + "/" + p.archiveID
	all, f, ok := p.list(ctx, p.base)
	if !ok {
		return f, false
	}
	has := map[string]bool{restore.HistoryName(1): true}
	for _, file := range slices.Sorted(maps.Keys(all.files)) {
		h := restore.History{Name: strings.TrimPrefix(file, p.base+"/")}
		if !historyPattern.MatchString(h.Name) {
			continue
		}
		if all.has(file) {
			if h.Content, f, ok = p.get(ctx, file); !ok {
				return f, false
			}
		}
		l.Stored = append(l.Stored, h)
		has[h.Name] = true
	}
	// Bunny S3 also lists a folder without files.
	for _, folder := range slices.Concat(all.folders, all.markers) {
		if name := strings.TrimPrefix(folder, p.base+"/"); walFolder.MatchString(name) && !slices.Contains(p.folders, name) {
			p.folders = append(p.folders, name)
		}
	}
	slices.Sort(p.folders)
	for _, lacking := range []bool{true, false} {
		if !lacking && len(l.Wanted()) == 0 {
			break
		}
		if f, ok := p.extents(ctx, l, func(name string) bool { return has[name] != lacking }); !ok {
			return f, false
		}
	}
	if len(l.Wanted()) > 0 {
		p.backups(a, id, l)
	}
	return FailureUnknown, true
}

// segments reads the change files of one folder. One that a restore cannot use makes
// everything unclear: it is empty, or there are two different ones.
func (p *place) segments(ctx context.Context, l *restore.Lineage, folder string) (map[Segment]bool, Failure, bool) {
	found, f, ok := p.list(ctx, p.base+"/"+folder)
	if !ok {
		return nil, f, false
	}
	stored := found.Stored(p.archiveID)
	for _, usable := range stored {
		l.Unclear = l.Unclear || !usable
	}
	return stored, f, true
}

// extents reads the ends of some timelines, selected by their history file.
func (p *place) extents(ctx context.Context, l *restore.Lineage, selected func(history string) bool) (Failure, bool) {
	folders := map[uint32][]string{}
	for _, name := range p.folders {
		if n, err := ParseSegment(name + "00000000"); err == nil && selected(restore.HistoryName(n.Timeline)) {
			folders[n.Timeline] = append(folders[n.Timeline], name)
		}
	}
	for timeline, names := range folders {
		var e restore.Extent
		for _, forward := range []bool{true, false} {
			for i := range names {
				name := names[i]
				if !forward {
					name = names[len(names)-1-i]
				}
				stored, f, ok := p.segments(ctx, l, name)
				if !ok {
					return f, false
				}
				for s := range stored {
					e = widen(e, s)
				}
				if len(stored) > 0 {
					break
				}
			}
		}
		if e.First != "" {
			l.Extents[timeline] = e
		}
	}
	return FailureUnknown, true
}

func widen(e restore.Extent, s Segment) restore.Extent {
	if e.First == "" || s.String() < e.First {
		e.First = s.String()
	}
	e.Last = max(e.Last, s.String())
	return e
}

// backups adds the backups to the extents. One that nobody understands makes
// everything unclear. The positions have the same rules as in a restore.
func (p *place) backups(a answer, id int, l *restore.Lineage) {
	for _, b := range a.Backup {
		if b.Database.ID != id {
			continue
		}
		first, err1 := ParseSegment(b.Archive.Start)
		last, err2 := ParseSegment(b.Archive.Stop)
		at, err3 := restore.ParseLSN(b.LSN.Start)
		stop, err4 := restore.ParseLSN(b.LSN.Stop)
		fits := func(s Segment, at restore.LSN) bool {
			return segmentAt(s.Timeline, uint64(at)/uint64(p.size), p.size) == s
		}
		// A backup can end at the border of a file. Its name is then the one before.
		if errors.Join(err1, err2, err3, err4) != nil || first.Timeline != last.Timeline || !validSize(p.size) ||
			stop <= at || !fits(first, at) || !fits(last, stop) && !fits(last, stop-1) {
			l.Unclear = true
			return
		}
		e := widen(widen(l.Extents[first.Timeline], first), last)
		if e.Backup == 0 || at < e.Backup {
			e.Backup = at
		}
		l.Extents[first.Timeline] = e
	}
}

// proof is the result of a comparison of contents. Except for the first two, it is
// a detail for the log.
type proof string

const (
	noAnswer  proof = ""
	proven    proof = "proven"
	different proof = "A file of this timeline in S3 is not the same as on the volume."
	unproven  proof = "No file of this timeline in S3 proves that it is from this database."
	noBegin   proof = "The WAL segments in S3 do not show that the timeline begins at this position."

	otherTimeline proof = "A restore from S3 follows a different timeline than the database."
	unusable      proof = "S3 has an empty WAL segment, or two different ones with one name."
)

// proves compares contents. Names and positions can also fit a different restore of
// the same database, because this has the same identity and the same timeline.
//
// One label file or change file must be the same in S3 and on the volume. A label
// file has the exact time of a backup. The first change file in the place must also
// agree with the begin of the timeline.
func (s *Service) proves(ctx context.Context, p *place, pieces []string, h restore.History, e restore.Extent) (proof, Failure) {
	same, compared := false, 0
	for _, name := range slices.Backward(slices.Sorted(slices.Values(pieces))) {
		segment, err := ParseSegment(name[:24])
		if err != nil || name[:8] != h.Name[:8] || !slices.Contains(p.folders, name[:16]) {
			continue
		}
		folder := p.base + "/" + name[:16]
		found, f, ok := p.list(ctx, folder)
		if !ok {
			return noAnswer, f
		}
		if name != segment.String() {
			if _, ok := found.files[folder+"/"+name]; !ok {
				continue
			}
			var own []byte
			if s.readPiece(name, func(r io.Reader) (err error) { own, err = io.ReadAll(io.LimitReader(r, historySize)); return err }) != nil || len(own) == 0 {
				continue
			}
			content, f, ok := p.get(ctx, folder+"/"+name)
			if !ok {
				return noAnswer, f
			}
			if string(content) != string(own) {
				return different, f
			}
			same = true
			continue
		}
		usable, ok := found.Stored(p.archiveID)[segment]
		if !ok || compared == comparedSegments {
			continue
		}
		// The name in S3 has the checksum of the content.
		sum := sha1.New()
		if s.readPiece(name, func(r io.Reader) error { _, err := io.Copy(sum, r); return err }) != nil {
			continue
		}
		compared++
		prefix := folder + "/" + name + "-" + hex.EncodeToString(sum.Sum(nil))
		if !usable || !slices.ContainsFunc(slices.Collect(maps.Keys(found.files)), func(file string) bool { return strings.HasPrefix(file, prefix) }) {
			return different, f
		}
		same = true
	}
	if !same {
		return unproven, FailureUnknown
	}
	return s.begins(ctx, p, h, e)
}

var recordPattern = regexp.MustCompile(`, lsn: ([0-9A-F]+/[0-9A-F]+), prev [0-9A-F]+/[0-9A-F]+, desc: ([A-Z_]+)(?: .*?\btli (\d+); prev tli (\d+);)?`)

// begins looks into the first change file of the timeline in S3. If the timeline
// begins in this file, the history file must say exactly this position. If not, the
// begin must be in an earlier file.
func (s *Service) begins(ctx context.Context, p *place, h restore.History, e restore.Extent) (proof, Failure) {
	parent, at, err := h.Begin()
	first, err2 := ParseSegment(e.First)
	n, ok := first.number(p.size)
	if err != nil || err2 != nil || !ok {
		return noBegin, FailureUnknown
	}
	// Prepare emptied the spool, and it belongs to Postgres.
	file := filepath.Join(s.config.Spool, first.String())
	defer os.Remove(file)
	if o := p.Run(ctx, "archive-get", "--no-archive-async", answerTimeout, first.String(), file); o.failed() {
		if f := classify(string(o.Stderr)); ctx.Err() != nil || f.Retry() {
			return noAnswer, FailureTemporary
		}
		return noBegin, FailureUnknown
	}
	if uint64(at)/uint64(p.size) == n {
		if from, ok := s.firstRecord(ctx, first.Timeline, at); !ok || from != parent {
			return noBegin, FailureUnknown
		}
		return proven, FailureUnknown
	}
	timeline, continues, err := firstPage(file)
	switch {
	// Postgres copies the start of the file from the parent, with its number.
	case err != nil || timeline != first.Timeline:
		return noBegin, FailureUnknown
	// A record from the file before is on the same timeline.
	case continues:
		return proven, FailureUnknown
	}
	// The timeline can also begin exactly at the border of the file.
	if from, ok := s.firstRecord(ctx, first.Timeline, restore.LSN(n*uint64(p.size))); !ok || from != first.Timeline {
		return noBegin, FailureUnknown
	}
	return proven, FailureUnknown
}

// firstPage reads the header of a change file: a magic number, flags, and the
// timeline. The first flag tells that a record from the file before continues.
func firstPage(file string) (timeline uint32, continues bool, err error) {
	f, err := os.Open(file)
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	var head [8]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return 0, false, err
	}
	return binary.LittleEndian.Uint32(head[4:]), head[2]&1 != 0, nil
}

// firstRecord reads the record at a position in the spool, where a timeline can
// begin. It returns the timeline before this record. It is not ok if no record
// begins there.
func (s *Service) firstRecord(ctx context.Context, timeline uint32, at restore.LSN) (from uint32, ok bool) {
	number := strconv.FormatUint(uint64(timeline), 10)
	// The end of the file is no error here.
	out, _ := s.tool.Command(ctx, "pg_waldump", "--path="+s.config.Spool, "--timeline="+number, fmt.Sprintf("--start=%X/%08X", uint64(at)>>32, uint32(at)), "--limit=2").Output()
	records := recordPattern.FindAllStringSubmatch(string(out), -1)
	// A record comes after the header of a page or of a file.
	switch {
	case uint64(at)%uint64(s.store.SegmentSize) == 0:
		at += 40
	case at%8192 == 0:
		at += 24
	}
	if len(records) == 0 {
		return 0, false
	}
	if found, err := restore.ParseLSN(records[0][1]); err != nil || found != at {
		return 0, false
	}
	// Postgres can write this record before.
	if len(records) > 1 && records[0][2] == "FPW_CHANGE" {
		records = records[1:]
	}
	r := records[0]
	if r[2] != "CHECKPOINT_SHUTDOWN" && r[2] != "END_OF_RECOVERY" || r[3] != number {
		return timeline, true
	}
	parent, err := strconv.ParseUint(r[4], 10, 32)
	return uint32(parent), err == nil
}
