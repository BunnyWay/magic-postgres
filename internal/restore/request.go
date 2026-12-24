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
	// Newest repeats all changes of the own backups.
	Newest Kind = "newest"
	// Moment returns the own database to an earlier state.
	Moment Kind = "moment"
	// Copy takes the data of a different database, with or without a moment.
	Copy Kind = "copy"
)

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
	return kind, nil
}

// digest names a request in the receipt. It has no address, because a different
// address for the same zone does not make a new request.
func (r Request) digest(own Place) string {
	source := own
	if r.Source != nil {
		source = *r.Source
	}
	var target int64
	if !r.Target.IsZero() {
		target = r.Target.UnixMicro()
	}
	content, _ := json.Marshal([]any{1, source.Bucket, source.Name, target, r.Intent})
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
