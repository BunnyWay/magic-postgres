package restore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// Place is where one database has its backups. It has no key: each part that
// reads or writes a place has its own.
type Place struct {
	Endpoint, Bucket, Name string
}

var (
	hostPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*(:[0-9]{1,5})?$`)
	bucketPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
	namePattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)
	intentPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{0,64}$`)
)

func (p Place) check() error {
	if !hostPattern.MatchString(p.Endpoint) || !bucketPattern.MatchString(p.Bucket) || !namePattern.MatchString(p.Name) {
		return problem(ReasonRequest, "a place needs an address, a zone, and a name")
	}
	return nil
}

func (p Place) String() string { return p.Bucket + "/" + p.Name }

// Receipt is the path of the record in the zone. It is next to the folder
// "repo", because only the backup tool writes there.
func (p Place) Receipt() string { return "/magic-postgres/" + p.Name + "/restore.json" }

// same compares two places. It is not clear if one zone has two addresses: a
// second address can lead to the same files.
func (p Place) same(o Place) (same, clear bool) {
	if p.Name != o.Name || !strings.EqualFold(p.Bucket, o.Bucket) {
		return false, true
	}
	host := func(p Place) string { return strings.TrimSuffix(strings.ToLower(p.Endpoint), ":443") }
	same = p.Bucket == o.Bucket && host(p) == host(o)
	return same, same
}

// Kind is what a restore does.
type Kind string

const (
	// Newest repeats all changes of the own backups. Nobody approved it, so it
	// never runs.
	Newest Kind = "newest"
	// Moment returns the own database to an earlier state.
	Moment Kind = "moment"
	// Copy takes the data of a different database, with or without a moment.
	Copy Kind = "copy"
	// Recovery is Newest with the approval of an operator.
	Recovery Kind = "recovery"
)

// asked tells if the customer names a moment or a different source.
func (k Kind) asked() bool { return k == Moment || k == Copy }

// Request is what the customer asks for. The zero value asks for nothing, and
// gives the newest data.
type Request struct {
	// Source is empty if the customer names no source. This is not the same as
	// the own place: see Engine.AutoRestore.
	Source *Place
	// Target is zero for the newest data.
	Target time.Time
	// Intent separates two requests for the same source and moment. A request
	// works one time, so a customer who wants it again must change Intent.
	Intent string
	// SystemID is the database that the customer expects, or zero.
	SystemID uint64
	// Discard is the ID of an attempt that did not end, and that nobody needs.
	Discard string
	// Approval is empty without a decision of an operator. Then nothing runs.
	Approval *Approval
}

// sort finds the kind of a request.
func (r Request) sort(own Place, now time.Time) (Kind, error) {
	kind := Newest
	if !r.Target.IsZero() {
		kind = Moment
	}
	if r.Source != nil {
		if err := r.Source.check(); err != nil {
			return "", err
		}
		same, clear := own.same(*r.Source)
		if !clear {
			return "", problem(ReasonRequest, "the source and the own place can be the same, but have different addresses")
		}
		if !same {
			kind = Copy
		}
	}
	switch {
	case !intentPattern.MatchString(r.Intent):
		return "", problem(ReasonRequest, "the intent can have 64 letters, numbers, and simple signs")
	case r.Target.After(now):
		return "", problem(ReasonFuture, "")
	}
	if r.Approval != nil {
		if err := r.Approval.check(); err != nil {
			return "", err
		}
		if kind == Newest {
			kind = Recovery
		}
	}
	return kind, nil
}

// digest names a request in the receipt. It has no address, because a different
// address for the same zone does not make a new request. Each approval of the
// newest data is a new request, because only the approval separates two losses.
func (r Request) digest(own Place) string {
	if r.Approval != nil && r.newest(own) {
		return r.Approval.digest(own)
	}
	source := own
	if r.Source != nil {
		source = *r.Source
	}
	var target int64
	if !r.Target.IsZero() {
		target = r.Target.UnixMicro()
	}
	content, _ := json.Marshal([]any{1, source.Bucket, source.Name, target, r.Intent})
	return sum(content)
}

// newest tells if a request names no moment and no different source.
func (r Request) newest(own Place) bool {
	same := r.Source == nil
	if !same {
		same, _ = own.same(*r.Source)
	}
	return same && r.Target.IsZero()
}

func sum(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
