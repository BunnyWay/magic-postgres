// Package ownership decides which instance may run the database of one place.
//
// One object, the record, names the owner. A new owner is possible only after a
// clean release, or after the platform proves that the old owner ended. Time is
// never a proof: the package has no clock, no heartbeat, and no expiry.
//
// The record is not a fence. It cannot stop a database that already runs. Only
// the platform, or an instance that stops itself, can do that.
package ownership

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// Guarantees are what a backend is proven to do. The proof must come from an
// independent check of the real service, and never from a probe at the start.
// One missing guarantee makes the backend useless for ownership.
type Guarantees struct {
	// AtomicCreate: of all parallel creates, exactly one succeeds.
	AtomicCreate bool
	// AtomicReplace: of all parallel replaces of one version, exactly one
	// succeeds.
	AtomicReplace bool
	// FreshRead: a read shows each write that ended before the read began.
	FreshRead bool
}

// Version names one write of the record. Two writes never have the same version.
type Version string

// ReadState is what a read proves.
type ReadState int

const (
	// ReadUnknown is the zero value: no answer, or not a clear one.
	ReadUnknown ReadState = iota
	Found
	// Absent means that the backend proves that there is no record.
	Absent
)

// Reading is the answer to a read.
type Reading struct {
	State   ReadState
	Version Version
	Body    []byte
}

// WriteState is what the answer to a write proves.
type WriteState int

const (
	// WriteUnknown is the zero value. The write can have an effect now, later,
	// or never.
	WriteUnknown WriteState = iota
	Written
	// Refused means that the condition was not true. A client that repeats a
	// request can also get it for its own write.
	Refused
)

// Writing is the answer to a write. Version is only for Written.
type Writing struct {
	State   WriteState
	Version Version
}

// Backend keeps the one record of one place. It has no write without a
// condition, and no delete. Each call must end when its context ends.
type Backend interface {
	Guarantees() Guarantees
	Read(ctx context.Context) Reading
	// Create writes only if there is no record.
	Create(ctx context.Context, body []byte) Writing
	// Replace writes only if the record still has this version.
	Replace(ctx context.Context, version Version, body []byte) Writing
}

// Markers keeps the marker on the volume of the database.
//
//   - The caller holds the lock of the volume from before Read until the
//     container ends.
//   - Write is atomic, and returns only after the marker is safe on the disk.
//   - The marker is outside PGDATA, so that no backup contains it.
//   - Read returns the zero Marker only if there is proof that none exists.
type Markers interface {
	Read() (Marker, error)
	Write(Marker) error
}

// Fence asks the platform about an old owner. No implementation exists yet.
// Without one, only a clean release makes a new owner possible.
type Fence interface {
	// Confirm reports what the platform already guarantees. It must not stop an
	// instance, because a second instance could then stop a healthy owner.
	Confirm(ctx context.Context, old Claim) (Proof, error)
}

// Proof is a guarantee of the platform about one claim.
type Proof struct {
	Claim Claim
	// Ended: the instance with this claim ended, and can never write again to
	// its volume or to S3. Silence, or a failed health check, is not a proof.
	Ended bool
	// SameVolume: the volume here is the volume of that instance, and not a copy
	// of it. Files on the volume cannot prove this, because a copy has them too.
	SameVolume bool
}

// Claim is one period of ownership by one start of one instance.
type Claim struct {
	// Generation goes up by one with each new owner.
	Generation uint64 `json:"generation"`
	// ID is random, and new for each start. It is never read back from the
	// volume as an own ID, because a copy of the volume has it too.
	ID string `json:"id"`
	// Holder is the name of the instance on the platform. It is only for Fence.
	Holder string `json:"holder,omitempty"`
}

// Phase is the state of a claim.
type Phase string

const (
	Held Phase = "held"
	// Released means that the database and all workers ended before.
	Released Phase = "released"
)

// Record is the content of the object.
type Record struct {
	Format int   `json:"format"`
	Phase  Phase `json:"phase"`
	Claim  Claim `json:"claim"`
}

// Marker connects the data on a volume with the record. It never proves that an
// instance ended.
type Marker struct {
	// Base is the claim that the data on the volume comes from.
	Base Claim `json:"base"`
	// Clean means that the database and all workers ended under Base.
	Clean bool `json:"clean"`
	// Next is the claim that this volume tried to get. The database can have run
	// with it.
	Next Claim `json:"next"`
}

const (
	format = 1
	// maxRecord is the largest record that the package reads.
	maxRecord = 1024
	maxText   = 200
)

var errRecord = errors.New("ownership: the record is not valid")

// valid accepts a claim that an owner can have.
func (c Claim) valid() bool {
	return c.Generation > 0 && c.ID != "" && text(c.ID) && text(c.Holder)
}

// text accepts only what JSON keeps without a change.
func text(s string) bool {
	return len(s) <= maxText && !strings.ContainsFunc(s, func(c rune) bool { return c <= ' ' || c > '~' })
}

func (r Record) valid() bool {
	return r.Format == format && (r.Phase == Held || r.Phase == Released) && r.Claim.valid()
}

func (m Marker) valid() bool {
	none := Claim{}
	return (m.Base == none || m.Base.valid()) && (m.Next == none || m.Next.valid()) && !(m.Clean && m.Base == none)
}

func encode(r Record) []byte {
	// These types have no value that JSON refuses.
	body, _ := json.Marshal(r)
	return body
}

// decode accepts only the exact bytes that encode writes. So a field of a newer
// version is never lost silently.
func decode(body []byte) (Record, error) {
	var r Record
	if len(body) > maxRecord || json.Unmarshal(body, &r) != nil || !r.valid() || !bytes.Equal(encode(r), body) {
		return Record{}, errRecord
	}
	return r, nil
}
