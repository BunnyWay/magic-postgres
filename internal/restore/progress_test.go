package restore

import (
	"sync"
	"testing"
	"time"
)

func TestProgress(t *testing.T) {
	now := noon
	var got []Progress
	m := newMeter(func(p Progress) { got = append(got, p) }, func() time.Time { return now }, 10*time.Second)
	report := m.phase(Download)
	step := func(after time.Duration, done, total int64) { now = now.Add(after); report(done, total) }
	step(time.Second, 5, 100)       // Too early.
	step(10*time.Second, 20, 100)   // Reported.
	step(time.Second, 30, 100)      // Too early.
	step(10*time.Second, 10, 100)   // Back: it stays at 30.
	step(10*time.Second, 200, 100)  // Too much.
	step(10*time.Second, -1, -1)    // Not possible.
	step(10*time.Second, 1000, 400) // A source that works grows.
	next := m.phase(Replay)
	step(20*time.Second, 1, 1) // The old phase has ended.
	now = now.Add(20 * time.Second)
	next(7, 0)
	want := []Progress{
		{Phase: Download},
		{Phase: Download, Done: 20, Total: 100, Elapsed: 11 * time.Second, Left: 44 * time.Second},
		{Phase: Download, Done: 30, Total: 100, Elapsed: 22 * time.Second, Left: 51 * time.Second},
		{Phase: Download, Done: 100, Total: 100, Elapsed: 32 * time.Second},
		{Phase: Download, Done: 100, Total: 100, Elapsed: 42 * time.Second},
		{Phase: Download, Done: 400, Total: 400, Elapsed: 52 * time.Second},
		{Phase: Replay},
		{Phase: Replay, Done: 7, Elapsed: 40 * time.Second},
	}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got[i].Left = got[i].Left.Truncate(time.Second); got[i] != want[i] {
			t.Errorf("%d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestProgressParallel is for the race detector.
func TestProgressParallel(t *testing.T) {
	var last int64
	m := newMeter(func(p Progress) {
		if p.Done < last {
			t.Errorf("%d after %d", p.Done, last)
		}
		last = p.Done
	}, time.Now, 0)
	report := m.phase(Download)
	var all sync.WaitGroup
	for i := range 8 {
		all.Go(func() {
			for n := range 200 {
				report(int64(i*n), 2000)
			}
		})
	}
	all.Wait()
	newMeter(nil, time.Now, 0).phase(Download)(1, 2)
}
