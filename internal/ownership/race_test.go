package ownership_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	. "github.com/BunnyWay/magic-postgres/internal/ownership"
	"github.com/BunnyWay/magic-postgres/internal/ownership/memory"
)

// TestStartTogether: of many instances, exactly one becomes the owner.
func TestStartTogether(t *testing.T) {
	const instances = 16
	for round := range 200 {
		b, d := &memory.Backend{}, &disk{}
		volume := VolumeEmpty
		if round%2 == 1 {
			// All have a copy of the same released volume.
			k := boot(t, b, d)
			acquire(t, k, VolumeEmpty)
			release(t, k)
			volume = VolumeData
		}
		all, errs, start := make([]*Keeper, instances), make([]error, instances), make(chan struct{})
		var starts sync.WaitGroup
		for i := range all {
			all[i] = boot(t, b, d.copy())
			starts.Go(func() {
				<-start
				errs[i] = all[i].Acquire(t.Context(), volume, PlaceUnused)
			})
		}
		close(start)
		starts.Wait()
		owners := 0
		for i, k := range all {
			var r *Refusal
			switch {
			case errs[i] == nil && k.Check(t.Context()) == nil:
				owners++
			case !errors.As(errs[i], &r) || r.Reason != Raced && r.Reason != HeldByOther:
				t.Errorf("round %d: %v", round, errs[i])
			}
		}
		if owners != 1 {
			t.Fatalf("round %d: %d owners", round, owners)
		}
	}
}

// TestOneKeeperInParallel uses all methods of one keeper together. After the
// release began, no check may confirm the ownership.
func TestOneKeeperInParallel(t *testing.T) {
	for range 200 {
		b, d := &memory.Backend{}, &disk{}
		k := boot(t, b, d)
		var owners atomic.Int32
		var calls sync.WaitGroup
		for range 4 {
			calls.Go(func() {
				if k.Acquire(t.Context(), VolumeEmpty, PlaceUnused) == nil {
					owners.Add(1)
				}
			})
		}
		calls.Wait()
		if owners.Load() != 1 {
			t.Fatalf("%d calls got the ownership", owners.Load())
		}
		var ended atomic.Bool
		for range 4 {
			calls.Go(func() {
				before := ended.Load()
				if err := k.Check(t.Context()); err != nil && !errors.Is(err, ErrOrder) || err == nil && before {
					t.Errorf("check: %v, after the release: %v", err, before)
				}
				k.Standing()
			})
			calls.Go(func() {
				if err := k.Release(t.Context(), stopped); err != nil {
					t.Error(err)
				}
				ended.Store(true)
			})
		}
		calls.Wait()
		if r := record(t, b); r.Phase != Released || r.Claim.Generation != 1 {
			t.Fatalf("record: %+v", r)
		}
	}
}

// world is what really happens, next to what the instances believe.
type world struct {
	backend memory.Backend
	// running counts the databases that run now.
	running atomic.Int32
	// newest is the last change of the database. Only the owner changes it.
	newest                             atomic.Int64
	starts, copies, crashes, takeovers atomic.Int64

	mu sync.Mutex
	// ended has the volume of each instance that the platform saw ending.
	ended map[Claim]*volume
	late  sync.WaitGroup
}

// volume is a disk with a database.
type volume struct {
	mu     sync.Mutex
	marker Marker
	state  Volume
	data   int64
}

func (v *volume) Read() (Marker, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.marker, nil
}

func (v *volume) Write(m Marker) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.marker = m
	return nil
}

func (v *volume) copy() *volume {
	v.mu.Lock()
	defer v.mu.Unlock()
	return &volume{marker: v.marker, state: v.state, data: v.data}
}

// local is the platform, for the instance with this volume.
type local struct {
	w *world
	v *volume
}

func (l local) Confirm(_ context.Context, old Claim) (Proof, error) {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()
	at, ended := l.w.ended[old]
	return Proof{Claim: old, Ended: ended, SameVolume: at == l.v}, nil
}

// end reports the end of an instance. It has a claim only if it changed the
// marker. If not, the claim there belongs to the original of a copy.
func (w *world) end(v *volume, before Claim) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if v.marker.Next != before {
		w.ended[v.marker.Next] = v
	}
}

// badNetwork loses answers, repeats requests, and delays writes.
type badNetwork struct {
	w    *world
	dice *rand.Rand
}

func (n badNetwork) Guarantees() Guarantees { return n.w.backend.Guarantees() }

func (n badNetwork) Read(ctx context.Context) Reading {
	if n.dice.IntN(8) == 0 {
		return Reading{}
	}
	return n.w.backend.Read(ctx)
}

func (n badNetwork) Create(ctx context.Context, body []byte) Writing {
	return n.send(func() Writing { return n.w.backend.Create(ctx, body) })
}

func (n badNetwork) Replace(ctx context.Context, v Version, body []byte) Writing {
	return n.send(func() Writing { return n.w.backend.Replace(ctx, v, body) })
}

func (n badNetwork) send(arrive func() Writing) Writing {
	switch n.dice.IntN(8) {
	case 0:
		return replyLost(arrive)
	case 1:
		return neverSent(arrive)
	case 2:
		return repeated(arrive)
	case 3:
		wait := n.dice.IntN(200)
		n.w.late.Go(func() {
			for range wait {
				runtime.Gosched()
			}
			arrive()
		})
		return Writing{}
	}
	return arrive()
}

// TestManyInstances: with each mix of races, copies, crashes, and bad networks,
// there are never two databases, and none starts with old data.
func TestManyInstances(t *testing.T) {
	const instances, starts = 12, 1000
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	w := &world{ended: map[Claim]*volume{}}
	var volumes [instances]atomic.Pointer[volume]
	for i := range volumes {
		volumes[i].Store(&volume{state: VolumeEmpty})
	}
	// Each end here is a release or a proven end, so the place never blocks.
	deadline := time.Now().Add(time.Minute)
	var all sync.WaitGroup
	for i := range instances {
		dice := rand.New(rand.NewPCG(seed, uint64(i)))
		all.Go(func() {
			for w.starts.Load() < starts && !t.Failed() {
				if time.Now().After(deadline) {
					t.Errorf("only %d starts", w.starts.Load())
					return
				}
				switch dice.IntN(6) {
				case 0:
					volumes[i].Store(volumes[dice.IntN(instances)].Load().copy())
					w.copies.Add(1)
				case 1:
					volumes[i].Store(&volume{state: VolumeEmpty})
				}
				w.live(t, volumes[i].Load(), dice)
			}
		})
	}
	all.Wait()
	w.late.Wait()
	t.Logf("%d starts, %d takeovers after a crash, %d crashes, %d copies", w.starts.Load(), w.takeovers.Load(), w.crashes.Load(), w.copies.Load())
	if w.takeovers.Load() == 0 || w.crashes.Load() == 0 || w.copies.Load() == 0 {
		t.Error("too few events, so this test proves nothing")
	}
}

// live is one start of one instance, until its end.
func (w *world) live(t *testing.T, v *volume, dice *rand.Rand) {
	ctx, before := t.Context(), v.marker.Next
	k, err := New(Config{Backend: badNetwork{w, dice}, Markers: v, Fence: local{w, v}, Holder: "x"})
	if err != nil {
		t.Error(err)
		return
	}
	for try := 0; ; try++ {
		err := k.Acquire(ctx, v.state, PlaceUnused)
		if err == nil {
			break
		}
		var r *Refusal
		if !errors.As(err, &r) {
			t.Error(err)
			return
		}
		if r.Reason != Uncertain && r.Reason != RecordUnknown || try > 3 {
			// Its last write can still arrive.
			w.end(v, before)
			runtime.Gosched()
			return
		}
	}

	w.starts.Add(1)
	if n := w.running.Add(1); n != 1 {
		t.Errorf("%d databases run", n)
	}
	v.mu.Lock()
	if v.state == VolumeEmpty {
		v.state, v.data = VolumeData, w.newest.Load()
	}
	if newest := w.newest.Load(); v.data != newest {
		t.Errorf("started with the data %d, but the newest is %d", v.data, newest)
	}
	if !v.marker.Clean && v.marker.Base != (Claim{}) {
		w.takeovers.Add(1)
	}
	v.mu.Unlock()

	for range dice.IntN(20) {
		v.mu.Lock()
		v.data = w.newest.Add(1)
		v.mu.Unlock()
		if err := k.Check(ctx); err != nil && !errors.Is(err, ErrUnverified) {
			t.Errorf("the owner: %v", err)
		}
		runtime.Gosched()
	}
	w.running.Add(-1)

	if dice.IntN(4) == 0 {
		w.crashes.Add(1)
		w.end(v, before)
		return
	}
	for {
		switch err := k.Release(ctx, stopped); {
		case err == nil, errors.Is(err, ErrLost):
			// Lost: an earlier release arrived, and there is a new owner already.
			return
		case !errors.Is(err, ErrUncertain):
			t.Errorf("release: %v", err)
			return
		}
		runtime.Gosched()
	}
}
