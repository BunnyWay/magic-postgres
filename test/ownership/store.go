// Package ownership checks how an S3 server handles conditional writes, fresh
// reads and lists. The later owner record needs these answers.
//
// A good result is one observation. It is not a guarantee, not a lock, and not
// a fence. See README.md.
package ownership

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// Store is one S3 client with one zone. A different client library can
// implement it. Each call sends one request at most, and never repeats it.
type Store interface {
	Put(ctx context.Context, key string, body []byte, when Condition) Result
	Get(ctx context.Context, key string) Result
	List(ctx context.Context, prefix, token string, limit int) Result
	Delete(ctx context.Context, key string) Result
}

// Outcome is what the caller knows after a request.
type Outcome int

const (
	// Unknown is the zero value. The request can have an effect now, later,
	// or never.
	Unknown Outcome = iota
	Done
	PreconditionFailed
	// Conflict means that S3 refused the write because of a parallel write.
	Conflict
	Missing
	Unsupported
	NotSent
)

func (o Outcome) String() string {
	names := [...]string{"unknown", "done", "precondition failed", "conflict", "missing", "unsupported", "not sent"}
	if o < 0 || int(o) >= len(names) {
		return names[Unknown]
	}
	return names[o]
}

// Result is the answer to one request. It never contains an error text,
// because such a text can contain the endpoint or the zone.
type Result struct {
	Outcome Outcome
	// Status is 0 if no full answer arrived.
	Status int
	ETag   string
	Body   []byte
	// Keys and Next are one page of a list.
	Keys []string
	Next string
	// The request was on its way between Sent and Answered.
	Sent, Answered time.Time
}

// Condition decides if a PUT may write. The zero value is not valid, so a lost
// condition never becomes a write without a condition.
type Condition struct{ header, value string }

// Always writes without a condition.
func Always() Condition { return Condition{header: "none"} }

// IfAbsent writes only if the object does not exist.
func IfAbsent() Condition { return Condition{"If-None-Match", "*"} }

// IfMatch writes only if the object still has this ETag.
func IfMatch(etag string) Condition { return Condition{"If-Match", etag} }

// Header returns the HTTP header of the condition. The name is empty for a
// write without a condition.
func (c Condition) Header() (name, value string, valid bool) {
	switch c.header {
	case "none":
		return "", "", true
	case "If-None-Match":
		return c.header, c.value, c.value == "*"
	case "If-Match":
		return c.header, c.value, strongETag(c.value)
	}
	return "", "", false
}

// strongETag accepts only a quoted text. If-Match does not accept a weak ETag.
func strongETag(etag string) bool {
	if len(etag) < 3 || len(etag) > 130 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		return false
	}
	return !strings.ContainsFunc(etag[1:len(etag)-1], func(c rune) bool { return c <= ' ' || c == '"' || c > '~' })
}

// Secret holds a key and never prints it.
type Secret struct{ reveal func() string }

func NewSecret(value string) Secret { return Secret{func() string { return value }} }

func (s Secret) value() string {
	if s.reveal == nil {
		return ""
	}
	return s.reveal()
}

func (Secret) String() string               { return "[secret]" }
func (Secret) MarshalJSON() ([]byte, error) { return json.Marshal("[secret]") }
