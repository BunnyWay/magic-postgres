package backup

import "testing"

// TestSpace decides when the image gives up changes: only if the volume is
// almost full, and only if the changes are the reason.
func TestSpace(t *testing.T) {
	const gb = 1 << 30
	for name, c := range map[string]struct {
		total, free, queue int64
		low, high          bool
	}{
		"much space, long queue":  {10 * gb, 5 * gb, 4 * gb, false, false},
		"at the limit":            {10 * gb, gb, 4 * gb, false, false},
		"under the limit":         {10 * gb, gb - 1, 4 * gb, true, true},
		"full, but no queue":      {10 * gb, 0, 0, true, false},
		"full, short queue":       {10 * gb, 0, 255 * mb, true, false},
		"full, queue is a reason": {10 * gb, 0, 256 * mb, true, true},
		"small volume":            {gb, 255 * mb, 64 * mb, true, true},
		"small volume, enough":    {gb, 256 * mb, 700 * mb, false, false},
		"very small volume":       {400 * mb, 100 * mb, 200 * mb, false, false},
		"very large volume":       {1000 * gb, 4 * gb, 100 * gb, false, false},
		// Without a size, nobody knows anything.
		"size is not known": {0, 0, 100 * gb, false, false},
		"size is wrong":     {-1, -1, 100 * gb, false, false},
	} {
		s := Space{Total: c.total, Free: c.free, Queue: Queue{Bytes: c.queue}}
		if s.ReleaseSlot(c.queue) != c.high {
			t.Errorf("%s: wrong threshold for the replication slot", name)
		}
		if s.Low() != c.low || s.High() != c.high {
			t.Errorf("%s: low %v, high %v", name, s.Low(), s.High())
		}
	}
	if s := (Space{Total: gb, Free: 127 * mb}); !s.urgent() {
		t.Error("half of the limit is not urgent")
	}
	if _, err := ReadSpace(t.TempDir()+"/missing", mb); err == nil {
		t.Error("a missing folder has a size")
	}
}
