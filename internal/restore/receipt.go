package restore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"time"
)

// formatVersion is the version of all files that this package writes. A file
// with a different version is not readable, so the restore refuses.
const formatVersion = 1

// maxDocument limits what the package reads into memory.
const maxDocument = 1 << 20

var (
	idPattern     = regexp.MustCompile(`^[A-Z2-7]{26}$`)
	digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Receipt is the record of the requests of one place. It is in S3, at
// Place.Receipt, so it survives the volume.
//
// The order of the steps gives its meaning. Open comes before the first byte on
// the volume. Done comes after the database is on the volume, and before
// anybody can connect. So nobody ever used the result of an open attempt, and
// it is safe to run the same request again.
type Receipt struct {
	Version int    `json:"version"`
	Place   string `json:"place"`
	// Open is a request that began.
	Open *Attempt `json:"open,omitempty"`
	// Done is the last request that ended well.
	Done *Done `json:"done,omitempty"`
	// Consumed has each request and each approval that ended well. They never
	// run again.
	Consumed []string `json:"consumed"`
	// GivenUp has the approval of each open attempt that a later approval
	// replaced. Their volumes can never continue.
	GivenUp []string `json:"given_up,omitempty"`
	// Adopted is the ID of the copy that the customer accepted.
	Adopted string `json:"adopted,omitempty"`

	// stored is the content in S3 that this receipt comes from.
	stored []byte
}

// Attempt is one try of a request.
type Attempt struct {
	ID      string `json:"id"`
	Request string `json:"request"`
	// Approval permits this attempt. A different one cannot continue it.
	Approval string    `json:"approval,omitempty"`
	Kind     Kind      `json:"kind"`
	Source   string    `json:"source"`
	Target   time.Time `json:"target,omitzero"`
	At       time.Time `json:"at"`
	// Failed means that the attempt ended without a database. A different
	// request can then follow.
	Failed bool `json:"failed,omitempty"`
}

// Done is the result of a request.
type Done struct {
	ID       string    `json:"id"`
	Request  string    `json:"request"`
	SystemID uint64    `json:"system_id,string"`
	Timeline uint32    `json:"timeline"`
	Approval string    `json:"approval,omitempty"`
	At       time.Time `json:"at"`
}

func newReceipt(p Place) *Receipt {
	return &Receipt{Version: formatVersion, Place: p.String(), Consumed: []string{}}
}

func parseReceipt(content []byte, p Place) (*Receipt, error) {
	var r *Receipt
	if err := decode(content, &r); err != nil || r == nil || !r.valid() {
		return nil, because(ReasonReceipt, "it is damaged, or from a different version of the image", err)
	}
	if r.Place != p.String() {
		return nil, problem(ReasonReceipt, "it belongs to a different place")
	}
	return r, nil
}

func (r *Receipt) valid() bool {
	seen := map[string]bool{}
	for _, digest := range slices.Concat(r.Consumed, r.GivenUp) {
		if seen[digest] || !digestPattern.MatchString(digest) {
			return false
		}
		seen[digest] = true
	}
	if o := r.Open; o != nil && (!idPattern.MatchString(o.ID) || !digestPattern.MatchString(o.Request) || seen[o.Request] ||
		o.Approval != "" && !digestPattern.MatchString(o.Approval) || seen[o.Approval] ||
		o.Kind != Moment && o.Kind != Copy && o.Kind != Recovery || o.Source == "" || o.At.IsZero()) {
		return false
	}
	// A restore always begins a new timeline, so the first one is 2.
	if d := r.Done; d != nil && (!idPattern.MatchString(d.ID) || !seen[d.Request] || d.Approval != "" && !seen[d.Approval] || d.SystemID == 0 || d.Timeline < 2 || d.At.IsZero()) {
		return false
	}
	return r.Version == formatVersion && (r.Done != nil) == (len(r.Consumed) > 0) && (r.Adopted == "" || idPattern.MatchString(r.Adopted))
}

func (r *Receipt) encode() []byte { return encode(r) }

func (r *Receipt) consumed(request string) bool { return slices.Contains(r.Consumed, request) }

// fits tells if the backups of the own place have the last result.
func (r *Receipt) fits(p Plan) error {
	switch d := r.Done; {
	case d == nil:
	case d.SystemID != p.SystemID:
		return problem(ReasonIdentity, "the last restore had a different one")
	case d.Timeline > p.Highest:
		return problem(ReasonLostResult, fmt.Sprintf("timeline %d is missing", d.Timeline))
	}
	return nil
}

func (r *Receipt) givenUp(approval string) bool { return slices.Contains(r.GivenUp, approval) }

// claim begins an attempt. If a different one is open, this gives it up.
func (r *Receipt) claim(a Attempt) {
	if o := r.Open; o != nil && !o.Failed && o.Approval != "" && o.Approval != a.Approval {
		r.GivenUp = append(r.GivenUp, o.Approval)
	}
	r.Open = &a
}

// complete records a result. It ends the open attempt only if it is the same.
func (r *Receipt) complete(d Done) {
	if r.Open != nil && r.Open.ID == d.ID {
		r.Open = nil
	}
	r.Done = &d
	for _, used := range []string{d.Request, d.Approval} {
		if used != "" && !r.consumed(used) {
			r.Consumed = append(r.Consumed, used)
		}
	}
}

func encode(v any) []byte {
	content, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		// The types have only simple fields.
		panic(err)
	}
	return append(content, '\n')
}

// decode reads exactly one value without unknown fields. An unknown field can
// be a rule of a newer version.
func decode(content []byte, v any) error {
	if len(content) > maxDocument {
		return errTooLarge
	}
	d := json.NewDecoder(bytes.NewReader(content))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errMoreContent
	}
	return nil
}
