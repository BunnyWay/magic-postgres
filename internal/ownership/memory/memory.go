// Package memory keeps a record of ownership in the memory of one process. It
// is for tests. It cannot protect a real database, because no other instance
// sees it.
package memory

import (
	"bytes"
	"context"
	"strconv"
	"sync"

	"github.com/BunnyWay/magic-postgres/internal/ownership"
)

// Backend is one record. The zero value has no record.
type Backend struct {
	mu   sync.Mutex
	body []byte
	// writes counts the writes, and is also the version. Zero means no record.
	writes uint64
}

var _ ownership.Backend = (*Backend)(nil)

// Guarantees are true here because of the mutex.
func (b *Backend) Guarantees() ownership.Guarantees {
	return ownership.Guarantees{AtomicCreate: true, AtomicReplace: true, FreshRead: true}
}

func (b *Backend) Read(ctx context.Context) ownership.Reading {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		return ownership.Reading{}
	case b.writes == 0:
		return ownership.Reading{State: ownership.Absent}
	}
	return ownership.Reading{State: ownership.Found, Version: b.version(), Body: bytes.Clone(b.body)}
}

func (b *Backend) Create(ctx context.Context, body []byte) ownership.Writing {
	return b.write(ctx, func() bool { return b.writes == 0 }, body)
}

func (b *Backend) Replace(ctx context.Context, version ownership.Version, body []byte) ownership.Writing {
	return b.write(ctx, func() bool { return b.writes > 0 && b.version() == version }, body)
}

// write checks the condition and writes in one step.
func (b *Backend) write(ctx context.Context, allowed func() bool, body []byte) ownership.Writing {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		return ownership.Writing{}
	case !allowed():
		return ownership.Writing{State: ownership.Refused}
	}
	b.writes++
	b.body = bytes.Clone(body)
	return ownership.Writing{State: ownership.Written, Version: b.version()}
}

func (b *Backend) version() ownership.Version {
	return ownership.Version(strconv.FormatUint(b.writes, 10))
}
