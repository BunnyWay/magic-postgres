package backup

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Backup is one backup that the tool completed.
type Backup struct {
	Label string
	// First and Last are the change files that a restore needs to become
	// correct.
	First, Last Segment
	Start, Stop time.Time
	// Problem is empty if nothing is wrong. It has no text of the tool.
	Problem string
}

// damagedData is the problem of the database itself, and not of S3.
const damagedData = "the backup tool found damaged data"

// Full tells if the backup does not need a different one.
func (b Backup) Full() bool { return !strings.Contains(b.Label, "_") }

// Good tells if no check found a problem. Only a restore proves a backup.
func (b Backup) Good() bool { return b.Problem == "" }

type entry struct {
	Label, Type string
	Prior       *string
	Reference   []string
	Error       bool
	Database    struct{ ID int }
	Archive     struct{ Start, Stop string }
	LSN         struct{ Start, Stop string }
	Timestamp   struct{ Start, Stop int64 }
	// Delta is the size of the files that this backup has in S3.
	Info struct {
		Repository struct{ Delta int64 }
	}
}

type archive struct {
	ID       string
	Min, Max string
	Database struct{ ID int }
}

var (
	labelPattern  = regexp.MustCompile(`^\d{8}-\d{6}F(_\d{8}-\d{6}[DI])?$`)
	storedPattern = regexp.MustCompile(`^([0-9A-F]{16})/([0-9A-F]{24})-([0-9a-f]{40})(\.(gz|lz4|zst|bz2))?$`)
	kinds         = map[string]string{"full": "F", "diff": "D", "incr": "I"}
)

// fill checks each backup of the current database.
func (r *Repository) fill(a answer, id int, l Listing, size int64) {
	var changes archive
	for _, c := range a.Archive {
		if c.Database.ID == id {
			changes, r.ArchiveID = c, c.ID
		}
	}
	// A list without the archive says nothing about the change files.
	var stored map[Segment]bool
	if l.covers("archive/" + Stanza + "/" + r.ArchiveID) {
		stored = l.Stored(r.ArchiveID)
	}
	// Backups refer only to older ones.
	slices.SortFunc(a.Backup, func(x, y entry) int { return cmp.Compare(x.Label, y.Label) })
	good, listed := map[string]bool{}, map[string]bool{}
	for _, e := range a.Backup {
		listed[e.Label] = true
		b := Backup{Label: e.Label, Start: time.Unix(e.Timestamp.Start, 0), Stop: time.Unix(e.Timestamp.Stop, 0)}
		var err1, err2 error
		b.First, err1 = ParseSegment(e.Archive.Start)
		b.Last, err2 = ParseSegment(e.Archive.Stop)
		references := e.Reference
		if e.Prior != nil {
			references = append(references, *e.Prior)
		}
		switch {
		case !labelPattern.MatchString(e.Label) || kinds[e.Type] == "" || !strings.HasSuffix(e.Label, kinds[e.Type]) || b.Full() != (len(references) == 0):
			b.Problem = "its name and its type do not match"
		case e.Database.ID != id:
			b.Problem = "it belongs to an older database"
		case e.Timestamp.Start <= 0 || e.Timestamp.Stop < e.Timestamp.Start:
			b.Problem = "its times are wrong"
		case e.Error:
			b.Problem = damagedData
		case !l.has("backup/" + Stanza + "/" + e.Label + "/backup.manifest"):
			b.Problem = "its list of files is missing"
		case l.data(e.Label) < e.Info.Repository.Delta:
			b.Problem = "data files are missing"
		case err1 != nil || err2 != nil || b.First.Timeline != b.Last.Timeline || e.Archive.Start > e.Archive.Stop:
			b.Problem = "its change files are not known"
		case changes.Min == "" || e.Archive.Start < changes.Min || e.Archive.Stop > changes.Max || stored != nil && !complete(stored, b.First, b.Last, size):
			b.Problem = "change files are missing"
		case slices.ContainsFunc(references, func(label string) bool { return !good[label] }):
			b.Problem = "an earlier backup that it needs is missing or damaged"
		}
		good[e.Label] = b.Good()
		r.Backups = append(r.Backups, b)
	}

	abandoned := map[string]bool{}
	for file := range l.files {
		rest, ok := strings.CutPrefix(file, "backup/"+Stanza+"/")
		label, _, folder := strings.Cut(rest, "/")
		if ok && folder && labelPattern.MatchString(label) && !listed[label] {
			abandoned[label] = true
		}
	}
	for label := range abandoned {
		r.Abandoned = append(r.Abandoned, label)
	}
	slices.Sort(r.Abandoned)
	for _, marker := range slices.Concat(l.markers, l.folders) {
		rest, ok := strings.CutPrefix(marker, "backup/"+Stanza+"/")
		label, _, _ := strings.Cut(rest, "/")
		if ok && labelPattern.MatchString(label) && !listed[label] && !abandoned[label] && !slices.Contains(r.Emptied, label) {
			r.Emptied = append(r.Emptied, label)
		}
	}
	slices.Sort(r.Emptied)
}

// data is the size of the files of a backup, without its lists of files.
func (l Listing) data(label string) (sum int64) {
	for file, size := range l.files {
		rest, ok := strings.CutPrefix(file, "backup/"+Stanza+"/"+label+"/")
		if ok && !strings.HasPrefix(rest, "backup.manifest") {
			sum += size
		}
	}
	return sum
}

// Stored returns the change files of a database that are in the list. A file
// without content is not there. Two different files with one name are not there
// either, because nobody knows which one is correct.
func (l Listing) Stored(archiveID string) map[Segment]bool {
	seen, stored := map[Segment]bool{}, map[Segment]bool{}
	for file, size := range l.files {
		rest, ok := strings.CutPrefix(file, "archive/"+Stanza+"/"+archiveID+"/")
		m := storedPattern.FindStringSubmatch(rest)
		if !ok || m == nil || m[1] != m[2][:16] {
			continue
		}
		s, err := ParseSegment(m[2])
		if err != nil {
			continue
		}
		stored[s] = size > 0 && !seen[s]
		seen[s] = true
	}
	return stored
}

// complete tells if all change files of a backup are there.
func complete(stored map[Segment]bool, first, last Segment, size int64) bool {
	from, ok1 := first.number(size)
	to, ok2 := last.number(size)
	if !ok1 || !ok2 {
		return stored[first] && stored[last]
	}
	for n := from; n <= to; n++ {
		if !stored[segmentAt(first.Timeline, n, size)] {
			return false
		}
	}
	return true
}
