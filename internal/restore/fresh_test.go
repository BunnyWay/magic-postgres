package restore

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"time"
)

type stored struct {
	content []byte
	err     error
}

func (stored) Place() Place                           { return Place{"s3.example.com", "zone", "shop"} }
func (s stored) Read(context.Context) ([]byte, error) { return s.content, s.err }
func (stored) Write(context.Context, []byte) error    { return errors.New("no write") }

func TestFresh(t *testing.T) {
	r := newReceipt(stored{}.Place())
	empty := r.encode()
	r.claim(Attempt{ID: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", Request: r1, Kind: Moment, Source: "zone/shop", Target: time.Unix(1, 0), At: time.Unix(2, 0)})
	for name, c := range map[string]struct {
		s      stored
		reason Reason
	}{
		"no record":     {stored{err: fs.ErrNotExist}, ""},
		"empty record":  {stored{content: empty}, ""},
		"an attempt":    {stored{content: r.encode()}, ReasonConflict},
		"damaged":       {stored{content: []byte("{")}, ReasonReceipt},
		"no permission": {stored{err: errors.New("denied")}, ReasonReceipt},
	} {
		err := (&Engine{Receipts: c.s}).Fresh(t.Context())
		var p *Problem
		if errors.As(err, &p); (c.reason == "") != (err == nil) || p != nil && p.Reason != c.reason {
			t.Errorf("%s: %v, want %q", name, err, c.reason)
		}
	}
	// Without backups, there is no place.
	if err := (&Engine{}).Fresh(t.Context()); err != nil {
		t.Error(err)
	}
}

const r1 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
