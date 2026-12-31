package control

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"time"
)

// Moment is a time that can be unknown. JSON then has the text "unknown", so
// that nobody reads a missing value as a good one.
type Moment struct{ time.Time }

const unknown = "unknown"

func (m Moment) MarshalJSON() ([]byte, error) {
	if m.IsZero() {
		return json.Marshal(unknown)
	}
	return json.Marshal(m.UTC())
}

func (m *Moment) UnmarshalJSON(content []byte) error {
	if string(content) == `"`+unknown+`"` {
		*m = Moment{}
		return nil
	}
	return json.Unmarshal(content, &m.Time)
}

// In each list below, the first value also replaces an empty one. It claims
// nothing.
type (
	Database         string
	Backups          string
	Encryption       string
	History          string
	StorageState     string
	LastState        string
	JobState         string
	RequestState     string
	ChangesState     string
	GapsState        string
	OldestState      string
	Why              string
	Owner            string
	Gate             string
	Approval         string
	CertificateState string
)

const (
	DatabaseUnknown   Database = unknown
	DatabaseStarting  Database = "starting"
	DatabaseRestoring Database = "restoring"
	DatabaseRunning   Database = "running"
	DatabaseStopping  Database = "stopping"

	BackupsUnknown Backups = unknown
	BackupsOn      Backups = "on"
	BackupsOff     Backups = "off"

	EncryptionUnknown Encryption = unknown
	EncryptionOff     Encryption = "off"
	EncryptionOn      Encryption = "on"
	// EncryptionKnownName means that the passphrase is only the name of a secret.
	EncryptionKnownName Encryption = "known_name"

	HistoryUnknown  History = unknown
	HistoryComplete History = "complete"
	// HistoryWrong means that the start gave the warning MP327. A restore from the
	// place of the backups is then not possible.
	HistoryWrong History = "wrong"

	// StorageUnverified means that no complete look at S3 ended yet.
	StorageUnverified StorageState = "unverified"
	// StorageVerified means that the last look was complete, and that the
	// backups belong to this database.
	StorageVerified StorageState = "verified"
	// StorageStale means that the last look was complete, but is too old.
	StorageStale StorageState = "stale"
	// StorageUnreadable means that the last look failed, or that S3 has the
	// backups of a different database.
	StorageUnreadable StorageState = "unreadable"

	LastUnknown LastState = unknown
	LastNone    LastState = "none"
	LastGood    LastState = "good"

	JobUnknown JobState = unknown
	JobIdle    JobState = "idle"
	JobWaiting JobState = "waiting"
	JobRunning JobState = "running"
	// JobFailed means that the last try failed, and that no new one runs.
	JobFailed JobState = "failed"

	RequestUnknown RequestState = unknown
	RequestNone    RequestState = "none"
	RequestWaiting RequestState = "waiting"
	RequestRunning RequestState = "running"
	// RequestDone means that the new backup is in S3, without a known problem.
	RequestDone   RequestState = "done"
	RequestFailed RequestState = "failed"
	// RequestRefused means that a backup is not safe now. The log has the reason.
	RequestRefused   RequestState = "refused"
	RequestCancelled RequestState = "cancelled"
	// RequestStopped means that the image stopped before the result.
	RequestStopped RequestState = "stopped"

	ChangesUnknown ChangesState = unknown
	ChangesCurrent ChangesState = "current"
	ChangesLate    ChangesState = "late"

	GapsUnknown GapsState = unknown
	GapsNone    GapsState = "none"
	// GapsClosed means that a checked full backup came after each gap. A restore
	// to a moment inside a gap stays impossible.
	GapsClosed GapsState = "closed"
	GapsOpen   GapsState = "open"

	OldestUnknown OldestState = unknown
	OldestNone    OldestState = "none"
	OldestKnown   OldestState = "known"

	// The reasons for OldestUnknown.
	WhyOff      Why = "backups_off"
	WhyStorage  Why = "storage_not_verified"
	WhyGaps     Why = "gaps_not_known"
	WhyEvidence Why = "no_evidence"

	OwnerUnknown Owner = unknown
	OwnerNone    Owner = "none"
	OwnerSelf    Owner = "this_instance"
	OwnerOther   Owner = "other_instance"

	GateUnknown Gate = unknown
	GateOn      Gate = "on"
	// GateOff means that this image does not do it, for example without backups.
	GateOff Gate = "off"

	ApprovalUnknown Approval = unknown
	ApprovalNone    Approval = "none"
	// ApprovalUnused means that the settings have one, and that it did nothing at
	// this start.
	ApprovalUnused Approval = "unused"
	// ApprovalUsed means that this start brought the database back with it.
	ApprovalUsed Approval = "used"

	CertificateUnknown    CertificateState = unknown
	CertificateNone       CertificateState = "none"
	CertificateSelfSigned CertificateState = "self_signed"
	CertificatePublic     CertificateState = "public_authority"
	CertificatePrivate    CertificateState = "own_authority"
)

// Status is what the image knows now. It has no free text, so that no secret
// can get into it. The zero value knows nothing.
type Status struct {
	Taken    Moment   `json:"taken"`
	Database Database `json:"database"`
	// Postgres is the version, for example "19.1".
	Postgres string `json:"postgres"`
	// Replica tells that this app follows a primary, and never makes a backup.
	Replica bool `json:"replica"`
	// Extensions are names with versions, for example "vector 0.8.1".
	Extensions  []string    `json:"extensions,omitempty"`
	Backups     Backups     `json:"backups"`
	Encryption  Encryption  `json:"encryption"`
	History     History     `json:"history"`
	Place       Place       `json:"place"`
	Storage     Storage     `json:"storage"`
	Last        Last        `json:"last"`
	Job         Job         `json:"job"`
	Request     Request     `json:"request"`
	Changes     Changes     `json:"changes"`
	Gaps        Gaps        `json:"gaps"`
	Oldest      Oldest      `json:"oldest"`
	Owner       Owner       `json:"owner"`
	Certificate Certificate `json:"certificate"`
	Gates       Gates       `json:"gates"`
	// Approval is what this start did with the approval of an operator. It never
	// tells that an instance ended.
	Approval Approval `json:"approval"`
	// Replication is absent on a replica, and without REPLICA_PASSWORD.
	Replication *Replication `json:"replication,omitempty"`
	// Following is only on a replica.
	Following *Following `json:"following,omitempty"`
}

// Replication is the last sample on a primary. A missing number differs from zero.
type Replication struct {
	Sampled   Moment `json:"sampled"`
	Connected *bool  `json:"connected,omitempty"`
	Confirmed Moment `json:"confirmed"`
	Behind    *int64 `json:"behind,omitempty"`
	Retained  *int64 `json:"retained,omitempty"`
	Limit     int64  `json:"limit"`
}

func (s *Status) settleReplication() {
	// The supervisor can still use the original sample.
	r := *s.Replication
	s.Replication = &r
	if !s.past(r.Confirmed) || r.Confirmed.After(r.Sampled.Time) {
		r.Confirmed = Moment{}
	}
	if s.Database != DatabaseRunning || !s.past(r.Sampled) || s.Taken.Sub(r.Sampled.Time) > 5*time.Second {
		r.Connected, r.Behind, r.Retained = nil, nil, nil
	}
	if r.Connected != nil && *r.Connected {
		if r.Confirmed.IsZero() {
			r.Connected = nil
		} else if s.Taken.Sub(r.Confirmed.Time) >= 45*time.Second {
			// A sender can stay in the streaming state after a silent cut.
			r.Connected = new(false)
		}
	}
	if r.Confirmed.IsZero() || r.Behind != nil && *r.Behind < 0 {
		r.Behind = nil
	}
	if r.Limit <= 0 || r.Retained != nil && (*r.Retained < 0 || *r.Retained > r.Limit) {
		r.Retained = nil
	}
}

// Following is the last sample on a replica.
type Following struct {
	Sampled   Moment `json:"sampled"`
	Connected *bool  `json:"connected,omitempty"`
	// Behind counts bytes to the last position that the primary proved.
	Behind *int64 `json:"behind,omitempty"`
	// Replayed is when the primary made the last change that the replica has. It
	// is no lag, because an idle primary makes no changes.
	Replayed Moment `json:"replayed"`
	// Outdated tells that the replica needs a new copy.
	Outdated bool `json:"outdated"`
}

// followingLasts is longer than one question to a primary that does not answer.
const followingLasts = 15 * time.Second

func (s *Status) settleFollowing() {
	// The supervisor can still use the original sample.
	f := *s.Following
	s.Following = &f
	if s.Database != DatabaseRunning || !s.past(f.Sampled) || s.Taken.Sub(f.Sampled.Time) > followingLasts {
		f.Connected, f.Behind, f.Replayed = nil, nil, Moment{}
	}
	if f.Outdated && f.Connected != nil {
		f.Connected = new(false)
	}
	if f.Behind != nil && *f.Behind < 0 {
		f.Behind = nil
	}
}

// Gates are the parts that a version can have, but not use yet.
type Gates struct {
	// Restore tells if this version can restore a backup.
	Restore Gate `json:"restore"`
	// Deletion tells if this version deletes old backups.
	Deletion Gate `json:"deletion"`
	// Days is the active value of BACKUP_DAYS, or 0 if there is none.
	Days int `json:"days"`
}

// Place is where the backups go. A replacement app needs both names. They come
// from the settings, so they are no evidence for a backup.
type Place struct {
	Zone     string `json:"zone,omitempty"`
	BackupID string `json:"backup_id,omitempty"`
}

// Storage is the result of the last look at S3.
type Storage struct {
	State StorageState `json:"state"`
	// Looked is when the last complete look ended.
	Looked Moment `json:"looked"`
}

// Last is the newest backup without a known problem.
type Last struct {
	State  LastState `json:"state"`
	Backup string    `json:"backup,omitempty"`
	Ended  Moment    `json:"ended"`
}

// Job is the work of the schedule.
type Job struct {
	State JobState `json:"state"`
	// Failed tells that the last complete try failed, also while a new one runs.
	Failed bool   `json:"failed"`
	Next   Moment `json:"next"`
}

// Request is the last request for a backup since the start of the image.
type Request struct {
	State RequestState `json:"state"`
	// Ran tells if the image started a backup for this request.
	Ran   bool   `json:"ran"`
	Asked Moment `json:"asked"`
	Ended Moment `json:"ended"`
	// Backup is only for RequestDone.
	Backup string `json:"backup,omitempty"`
}

// Changes are the change files that wait for S3.
type Changes struct {
	State  ChangesState `json:"state"`
	Files  int          `json:"files"`
	Oldest Moment       `json:"oldest"`
}

// Gaps are the changes that are missing in S3.
type Gaps struct {
	State GapsState `json:"state"`
	// List has the newest gaps last. More counts the older ones, which are not
	// in the list.
	List []Gap `json:"list,omitempty"`
	More int   `json:"more"`
}

// Gap goes from one change file to another one.
type Gap struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Since is when the missing changes begin, and Found is when the image found
	// the gap.
	Since Moment `json:"since"`
	Found Moment `json:"found"`
	Open  bool   `json:"open"`
}

// Oldest is the oldest moment that the customer can restore.
type Oldest struct {
	State OldestState `json:"state"`
	// Why is only for OldestUnknown. The server selects it.
	Why Why `json:"why,omitempty"`
	// At is when Backup ended, from the record of the backup tool. The date of a
	// file in S3 is not evidence: it can change, and the file can be damaged.
	At Moment `json:"at"`
	// Backup is the backup that reaches this moment.
	Backup string `json:"backup,omitempty"`
}

// Certificate is what Postgres shows to its clients.
type Certificate struct {
	State       CertificateState `json:"state"`
	Ends        Moment           `json:"ends"`
	Fingerprint string           `json:"fingerprint,omitempty"`
}

const (
	maxExtensions = 32
	maxGaps       = 32
	// lookLasts is how long a look at S3 is evidence. The schedule looks at least
	// each 24 hours, and the hour is for the time that a look takes.
	lookLasts = 25 * time.Hour
)

var (
	versionForm     = regexp.MustCompile(`^(unknown|[0-9]{1,3}(\.[0-9]{1,3}|[a-z]{2,5}[0-9]{1,2})?)$`)
	extensionForm   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62} [0-9][0-9a-z.]{0,31}$`)
	backupForm      = regexp.MustCompile(`^([0-9]{8}-[0-9]{6}F(_[0-9]{8}-[0-9]{6}[DI])?)?$`)
	zoneForm        = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9.-]*)?$`)
	backupIDForm    = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_-]{0,62})?$`)
	segmentForm     = regexp.MustCompile(`^[0-9A-F]{24}$`)
	fingerprintForm = regexp.MustCompile(`^(([0-9A-F]{2}:){31}[0-9A-F]{2})?$`)
)

// errStatus has no value, because the value can be a secret.
var errStatus = errors.New("control: a field of the status has a wrong value")

// known accepts one of the values. An empty value becomes the first one.
func known[T ~string](v *T, all ...T) bool {
	if *v == "" {
		*v = all[0]
	}
	return slices.Contains(all, *v)
}

// settle refuses a wrong value, and lowers each claim that has no evidence. A
// contradiction is not an error, because the customer needs the status most
// when something is wrong.
func (s *Status) settle() error {
	if s.Postgres == "" {
		s.Postgres = unknown
	}
	ok := known(&s.Database, DatabaseUnknown, DatabaseStarting, DatabaseRestoring, DatabaseRunning, DatabaseStopping) &&
		known(&s.Backups, BackupsUnknown, BackupsOn, BackupsOff) &&
		known(&s.Encryption, EncryptionUnknown, EncryptionOff, EncryptionOn, EncryptionKnownName) &&
		known(&s.History, HistoryUnknown, HistoryComplete, HistoryWrong) &&
		known(&s.Storage.State, StorageUnverified, StorageVerified, StorageStale, StorageUnreadable) &&
		known(&s.Last.State, LastUnknown, LastNone, LastGood) &&
		known(&s.Job.State, JobUnknown, JobIdle, JobWaiting, JobRunning, JobFailed) &&
		known(&s.Request.State, RequestUnknown, RequestNone, RequestWaiting, RequestRunning, RequestDone, RequestFailed, RequestRefused, RequestCancelled, RequestStopped) &&
		known(&s.Changes.State, ChangesUnknown, ChangesCurrent, ChangesLate) &&
		known(&s.Gaps.State, GapsUnknown, GapsNone, GapsClosed, GapsOpen) &&
		known(&s.Oldest.State, OldestUnknown, OldestNone, OldestKnown) &&
		known(&s.Oldest.Why, "", WhyOff, WhyStorage, WhyGaps, WhyEvidence) &&
		known(&s.Owner, OwnerUnknown, OwnerNone, OwnerSelf, OwnerOther) &&
		known(&s.Gates.Restore, GateUnknown, GateOn, GateOff) && known(&s.Gates.Deletion, GateUnknown, GateOn, GateOff) &&
		known(&s.Approval, ApprovalUnknown, ApprovalNone, ApprovalUnused, ApprovalUsed) &&
		known(&s.Certificate.State, CertificateUnknown, CertificateNone, CertificateSelfSigned, CertificatePublic, CertificatePrivate) &&
		versionForm.MatchString(s.Postgres) &&
		zoneForm.MatchString(s.Place.Zone) && backupIDForm.MatchString(s.Place.BackupID) &&
		backupForm.MatchString(s.Last.Backup) && backupForm.MatchString(s.Oldest.Backup) && backupForm.MatchString(s.Request.Backup) &&
		fingerprintForm.MatchString(s.Certificate.Fingerprint) &&
		len(s.Extensions) <= maxExtensions &&
		s.Changes.Files >= 0 && s.Gaps.More >= 0 && s.Gates.Days >= 0
	for _, e := range s.Extensions {
		ok = ok && extensionForm.MatchString(e)
	}
	for _, g := range s.Gaps.List {
		ok = ok && segmentForm.MatchString(g.From) && segmentForm.MatchString(g.To)
	}
	if !ok {
		return errStatus
	}

	if s.Replication != nil {
		s.settleReplication()
	}
	if s.Following != nil {
		s.settleFollowing()
	}
	if s.Backups == BackupsOff {
		s.Place, s.Encryption, s.History = Place{}, EncryptionUnknown, HistoryUnknown
		s.Storage, s.Last, s.Job = Storage{State: StorageUnverified}, Last{State: LastUnknown}, Job{State: JobUnknown}
		s.Changes, s.Gaps, s.Request = Changes{State: ChangesUnknown}, Gaps{State: GapsUnknown}, Request{State: RequestUnknown}
	}
	if q := &s.Request; q.State == RequestDone && (!q.Ran || q.Backup == "" || !s.past(q.Ended)) {
		*q = Request{State: RequestUnknown}
	} else if q.State != RequestDone {
		q.Backup = ""
	}
	s.Job.Failed = s.Job.Failed || s.Job.State == JobFailed
	if s.Storage.State == StorageVerified && !s.past(s.Storage.Looked) {
		s.Storage.State = StorageUnverified
	}
	if s.Storage.State == StorageVerified && s.Taken.Sub(s.Storage.Looked.Time) > lookLasts {
		s.Storage.State = StorageStale
	}
	verified := s.Storage.State == StorageVerified
	s.Gaps.settle(verified)
	if s.Last.State == LastNone && !verified || s.Last.State == LastGood && (s.Last.Backup == "" || !s.past(s.Last.Ended)) {
		s.Last.State = LastUnknown
	}
	if s.Last.State != LastGood {
		s.Last = Last{State: s.Last.State}
	}

	o := &s.Oldest
	o.Why = ""
	switch {
	case s.Backups == BackupsOff:
		o.Why = WhyOff
	case !verified:
		o.Why = WhyStorage
	case s.Gaps.State == GapsUnknown:
		o.Why = WhyGaps
	case s.Backups != BackupsOn, o.State == OldestUnknown, o.State == OldestKnown && (o.Backup == "" || !s.past(o.At)):
		o.Why = WhyEvidence
	}
	if o.Why != "" {
		*o = Oldest{State: OldestUnknown, Why: o.Why}
	} else if o.State == OldestNone {
		*o = Oldest{State: OldestNone}
	}
	return nil
}

// past tells if a time is known, and not after the status.
func (s *Status) past(m Moment) bool { return !m.IsZero() && !m.After(s.Taken.Time) }

// settle believes the list more than the state. Only a look at S3 can show that
// there is no open gap, but an open gap is a fact without it too.
func (g *Gaps) settle(verified bool) {
	open := g.State == GapsOpen || slices.ContainsFunc(g.List, func(g Gap) bool { return g.Open })
	switch {
	case open:
		g.State = GapsOpen
	case !verified:
		g.State = GapsUnknown
	case g.State == GapsNone && len(g.List)+g.More > 0:
		g.State = GapsClosed
	}
	if more := len(g.List) - maxGaps; more > 0 {
		g.List, g.More = g.List[more:], g.More+more
	}
}

// Protection is the short answer to "are my newest changes safe?".
type Protection string

const (
	// ProtectionUnknown means that a part of the evidence is missing.
	ProtectionUnknown Protection = unknown
	ProtectionOff     Protection = "off"
	// AtRisk means that the image knows of a problem.
	AtRisk Protection = "at_risk"
	// Protected needs evidence for each part. Only a restore proves a backup.
	Protected Protection = "protected"
)

// Protection reads a status that came from Ask. A known problem is more
// important than missing evidence.
func (s Status) Protection() Protection {
	switch {
	case s.Backups == BackupsOff:
		return ProtectionOff
	case s.History == HistoryWrong, s.Gaps.State == GapsOpen, s.Last.State == LastNone, s.Changes.State == ChangesLate, s.Job.State == JobFailed, s.Job.Failed:
		return AtRisk
	case s.Storage.State == StorageVerified && s.Last.State == LastGood && s.Changes.State == ChangesCurrent &&
		(s.Gaps.State == GapsNone || s.Gaps.State == GapsClosed) && s.Oldest.State == OldestKnown &&
		(s.Job.State == JobIdle || s.Job.State == JobWaiting || s.Job.State == JobRunning):
		return Protected
	}
	return ProtectionUnknown
}
