package backup

import (
	"encoding/json"

	"github.com/BunnyWay/magic-postgres/internal/start"
)

// State is what the repository holds.
type State int

const (
	// Unknown is the zero value: there is no proof for any other state.
	Unknown State = iota
	// Empty needs a good answer of the tool, and a full listing without files.
	Empty
	// Incomplete has files, but no backup that a restore can use.
	Incomplete
	// Usable has one good backup or more.
	Usable
	// Foreign belongs to a different database.
	Foreign
	// OtherMajor belongs to a different major version of Postgres.
	OtherMajor
)

func (s State) String() string {
	names := []string{"unknown", "empty", "incomplete", "usable", "foreign", "other major version"}
	if s < 0 || int(s) >= len(names) {
		return names[0]
	}
	return names[s]
}

// Want is what the image knows about its own database.
type Want struct {
	// SystemID is zero if the volume is empty.
	SystemID uint64
	Major    string
	// SegmentSize is zero if nobody knows it yet.
	SegmentSize int64
}

// Repository is the result of one inspection.
type Repository struct {
	State State
	// Failure gives the reason for Unknown.
	Failure Failure
	// SystemID and Major are those of the newest database in the repository.
	SystemID uint64
	Major    string
	// ArchiveID is the folder of its change files.
	ArchiveID string
	// Backups has all backups that the tool completed, and the oldest first.
	Backups []Backup
	// Abandoned are backups that did not end. A backup that runs now is here
	// too.
	Abandoned []string
	// Emptied are deleted backups. Bunny S3 keeps their folders.
	Emptied []string
	// Files is the list of files. It is not valid if the tool gave none.
	Files Listing
}

// Answer is the fact for the start decision. "mine" is the identity of the
// database on the volume, and zero for an empty volume. Only a proof gives an
// answer that lets the image write to an empty volume.
func (r Repository) Answer(mine uint64) start.Backup {
	other := mine != 0 && r.SystemID != mine
	switch r.State {
	case Empty:
		return start.BackupNone
	case Usable:
		if other {
			return start.BackupForeign
		}
		return start.BackupExists
	case Foreign, OtherMajor:
		return start.BackupForeign
	case Incomplete:
		if mine == 0 || other {
			return start.BackupUnclear
		}
		return start.BackupStarted
	}
	return start.BackupNotKnown
}

// The status codes of the tool that the image understands.
const (
	statusOK          = 0
	statusNoStanza    = 1
	statusNoBackups   = 2
	statusNoData      = 3
	statusCodeMissing = -1
)

type answer struct {
	Name   string
	Status *status
	Repo   []struct{ Status *status }
	DB     *[]database
	Backup []entry
	// Archive has the first and the last change file of each database.
	Archive []archive
}

type status struct {
	Code    *int
	Message string
}

func (s *status) code() int {
	if s == nil || s.Code == nil {
		return statusCodeMissing
	}
	return *s.Code
}

// complete tells if the answer is about our stanza, and has one clear status.
func (a answer) complete() bool {
	return a.Name == Stanza && a.DB != nil && len(a.Repo) == 1 && a.Status.code() != statusCodeMissing && a.Status.code() == a.Repo[0].Status.code()
}

type database struct {
	ID       int
	SystemID uint64 `json:"system-id"`
	Version  string
}

// Inspect reads "info --output=json", and then "repo-ls --recurse
// --output=json <base>". Run them in this order, without a backup or an
// expiration at the same time. Only an empty base can prove Empty.
func Inspect(info Output, base string, files Output, want Want) Repository {
	listing, err := ParseListing(base, files)
	r := inspect(info, listing, files, err != nil, want)
	r.Files = listing
	return r
}

func inspect(info Output, listing Listing, files Output, listingFailed bool, want Want) Repository {
	if info.failed() || listingFailed {
		return Repository{Failure: failure(info, files, listingFailed)}
	}
	var answers []answer
	if err := json.Unmarshal(info.Stdout, &answers); err != nil {
		return Repository{Failure: classify(string(info.Stdout))}
	}
	if answers == nil || len(answers) > 1 {
		return Repository{}
	}
	if len(answers) == 0 {
		return nothing(listing)
	}
	a := answers[0]
	if !a.complete() {
		return Repository{}
	}
	databases := len(*a.DB)
	switch code := a.Status.code(); {
	case (code == statusNoStanza || code == statusNoData) && databases == 0:
		return nothing(listing)
	case (code == statusOK || code == statusNoBackups) && databases > 0 && len(listing.files) > 0:
		return contents(a, listing, want)
	}
	return Repository{Failure: classify(a.Status.Message + "\n" + a.Repo[0].Status.Message)}
}

// own tells if the info alone proves that the repository belongs to the database
// on the volume, and never had a different one. Nobody looked at the backups, so
// the state is Incomplete.
func own(info Output, want Want) (Repository, bool) {
	var answers []answer
	if info.failed() || json.Unmarshal(info.Stdout, &answers) != nil || len(answers) != 1 {
		return Repository{}, false
	}
	a := answers[0]
	if !a.complete() || len(*a.DB) != 1 || a.Status.code() != statusOK && a.Status.code() != statusNoBackups {
		return Repository{}, false
	}
	d := (*a.DB)[0]
	if d.ID == 0 || want.SystemID == 0 || want.Major == "" || d.SystemID != want.SystemID || d.Version != want.Major {
		return Repository{}, false
	}
	return Repository{State: Incomplete, SystemID: d.SystemID, Major: d.Version}, true
}

// contents checks a repository that has a database.
func contents(a answer, l Listing, want Want) Repository {
	current := (*a.DB)[0]
	for _, d := range *a.DB {
		if d.ID > current.ID {
			current = d
		}
	}
	if current.ID == 0 || current.SystemID == 0 || current.Version == "" || want.Major == "" || !l.covers("backup/"+Stanza) {
		return Repository{}
	}
	r := Repository{State: Incomplete, SystemID: current.SystemID, Major: current.Version}
	switch {
	// An older entry with our number does not help. The repository belongs to
	// the newest one.
	case want.SystemID != 0 && want.SystemID != current.SystemID:
		r.State = Foreign
		return r
	case want.Major != current.Version:
		r.State = OtherMajor
		return r
	}
	r.fill(a, current.ID, l, want.SegmentSize)
	for _, b := range r.Backups {
		if b.Good() {
			r.State = Usable
		}
	}
	return r
}

// nothing decides when the tool finds no backup.
func nothing(l Listing) Repository {
	switch {
	// The tool refuses to begin if one of its own folders has an entry, also if
	// this is only an empty folder.
	case len(l.files) > 0, l.entered("archive/" + Stanza), l.entered("backup/" + Stanza):
		return Repository{State: Incomplete}
	case l.covers(""):
		return Repository{State: Empty}
	}
	return Repository{}
}

// failure is temporary only if each missing answer has a temporary reason. The
// tool can report a failure inside a good answer.
func failure(info, files Output, listingFailed bool) Failure {
	var all []Failure
	if info.failed() {
		all = append(all, classify(string(info.Stderr)))
	} else if f := classify(string(info.Stdout)); f != FailureUnknown {
		all = append(all, f)
	}
	if listingFailed {
		all = append(all, classify(string(files.Stderr)))
	}
	for _, f := range []Failure{FailureDenied, FailureCertificate, FailurePassphrase, FailureAddress, FailureZone, FailureUnknown} {
		for _, got := range all {
			if got == f {
				return f
			}
		}
	}
	return FailureTemporary
}
