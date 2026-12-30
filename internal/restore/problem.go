package restore

import "errors"

// Reason says why there is no restore. Each one is a sentence without a value,
// so that it can go into a log.
type Reason string

const (
	ReasonSetup       Reason = "a part that the restore needs is missing"
	ReasonRequest     Reason = "the request is not correct"
	ReasonFuture      Reason = "the moment is in the future"
	ReasonTooOld      Reason = "no backup is old enough for this moment"
	ReasonTooNew      Reason = "the backups end before this moment"
	ReasonGap         Reason = "changes are missing in the backups"
	ReasonMoved       Reason = "the backups changed during the restore"
	ReasonTimeline    Reason = "the history of the backups is not clear"
	ReasonUnclear     Reason = "nobody can tell which state was current at this moment"
	ReasonUnreadable  Reason = "the place in S3 cannot be read"
	ReasonNoBackup    Reason = "the place in S3 has no backup"
	ReasonDamaged     Reason = "the place in S3 has no backup that can be used"
	ReasonVersion     Reason = "the backup is from a different major version"
	ReasonIdentity    Reason = "the backup belongs to a different database"
	ReasonTablespace  Reason = "the backup has tablespaces, and the restore does not support them"
	ReasonLinks       Reason = "the backup has links that the restore does not support"
	ReasonUsedPlace   Reason = "a copy needs a new place in S3, but this place is in use"
	ReasonAutoOff     Reason = "the automatic restore is off"
	ReasonNoApproval  Reason = "no operator approved this restore"
	ReasonApproval    Reason = "the approval is not for this volume and its backups"
	ReasonApprovalEnd Reason = "the approval already had a result"
	ReasonOwner       Reason = "this instance does not own the place in S3"
	ReasonReceipt     Reason = "the record of earlier restores is not clear"
	ReasonConflict    Reason = "an earlier restore did not end"
	ReasonOlder       Reason = "this volume is older than the last restore"
	ReasonLostResult  Reason = "the result of the last restore is not in the backups"
	ReasonVolume      Reason = "the volume is not safe to use"
	ReasonSpace       Reason = "the volume is too small"
	ReasonTool        Reason = "the backup tool failed"
	ReasonReplay      Reason = "Postgres did not repeat the changes"
	ReasonEvidence    Reason = "there is no proof that the restored database is correct"
	ReasonReplication Reason = "the copy has subscriptions, and could take changes from the original"
	ReasonUnsettled   Reason = "the restored database is on the volume, but the record of the restore is not complete"
)

// Problem is each error of this package, except the end of the context.
type Problem struct {
	Reason Reason
	// Detail has facts for the customer. It never has a text of a tool.
	Detail string
	// Err is the cause. It can have a text of a tool, so Error leaves it out.
	Err error
	// Published tells if the database folder exists now. It must stay closed.
	Published bool
	// Gap is set if a change file is missing before later changes. Only the plan
	// sets it, so nothing changed yet.
	Gap *Gap
}

func (p *Problem) Error() string {
	if p.Detail == "" {
		return string(p.Reason)
	}
	return string(p.Reason) + ": " + p.Detail
}

func (p *Problem) Unwrap() error { return p.Err }

func problem(r Reason, detail string) error { return &Problem{Reason: r, Detail: detail} }

// because keeps the reason of a part that already found a better one.
func because(r Reason, detail string, err error) error {
	var p *Problem
	if errors.As(err, &p) {
		return p
	}
	return &Problem{Reason: r, Detail: detail, Err: err}
}

var (
	errTooLarge    = errors.New("the file is too large")
	errNotAFile    = errors.New("not a normal file")
	errOtherWriter = errors.New("the storage has a different content")
	errMoreContent = errors.New("the file has more than one value")
)
