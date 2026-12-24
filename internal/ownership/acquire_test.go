package ownership_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	. "github.com/BunnyWay/magic-postgres/internal/ownership"
	"github.com/BunnyWay/magic-postgres/internal/ownership/memory"
)

func TestFirstOwnerAndCleanRestarts(t *testing.T) {
	b, d := &memory.Backend{}, &disk{}
	volume, ids := VolumeEmpty, map[string]bool{}
	for generation := uint64(1); generation <= 4; generation++ {
		k := boot(t, b, d)
		acquire(t, k, volume)
		r := record(t, b)
		if r.Phase != Held || r.Claim.Generation != generation || r.Claim.Holder != "instance" || ids[r.Claim.ID] {
			t.Fatalf("start %d: %+v", generation, r)
		}
		ids[r.Claim.ID] = true
		release(t, k)
		if after := record(t, b); after.Phase != Released || after.Claim != r.Claim {
			t.Fatalf("release %d: %+v", generation, after)
		}
		volume = VolumeData
	}
}

func TestBackendNeedsEachGuarantee(t *testing.T) {
	for _, g := range []Guarantees{{}, {false, true, true}, {true, false, true}, {true, true, false}} {
		n := &network{Backend: &memory.Backend{}, guarantees: &g}
		if k, err := New(Config{Backend: n, Markers: &disk{}}); !errors.Is(err, ErrGuarantees) || k != nil {
			t.Errorf("%+v: %v", g, err)
		}
		if n.reads+n.writes > 0 {
			t.Errorf("%+v: used the backend", g)
		}
	}
	if _, err := New(Config{Markers: &disk{}}); err == nil {
		t.Error("no backend: accepted")
	}
	if _, err := New(Config{Backend: &memory.Backend{}}); err == nil {
		t.Error("no volume: accepted")
	}
	if _, err := New(Config{Backend: &memory.Backend{}, Markers: &disk{}, Holder: "a\nb"}); err == nil {
		t.Error("a holder that the record cannot keep: accepted")
	}
}

// TestSilenceIsNoProof: ten years without a sign of the owner change nothing.
func TestSilenceIsNoProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, d := &memory.Backend{}, &disk{}
		owner := boot(t, b, d)
		acquire(t, owner, VolumeEmpty)
		before := b.Read(t.Context()).Version
		time.Sleep(10 * 365 * 24 * time.Hour)

		refused(t, boot(t, b, &disk{}), VolumeEmpty, HeldByOther)
		refused(t, boot(t, b, d.copy()), VolumeData, UncleanEnd)
		if b.Read(t.Context()).Version != before {
			t.Error("a refused instance changed the record")
		}
		if err := owner.Check(t.Context()); err != nil {
			t.Errorf("the owner: %v", err)
		}
	})
}

// TestCopyOfVolume: a copy has all files of the original, also the marker.
func TestCopyOfVolume(t *testing.T) {
	b, d := &memory.Backend{}, &disk{}
	owner := boot(t, b, d)
	acquire(t, owner, VolumeEmpty)
	running := d.copy()
	refused(t, boot(t, b, running), VolumeData, UncleanEnd)

	release(t, owner)
	refused(t, boot(t, b, running), VolumeData, UncleanEnd)

	// The copy after the stop has the same data. Only one of both can start.
	after := d.copy()
	acquire(t, boot(t, b, after), VolumeData)
	refused(t, boot(t, b, d), VolumeData, HeldByOther)
}

func TestRestartWithoutRelease(t *testing.T) {
	b, d := &memory.Backend{}, &disk{}
	acquire(t, boot(t, b, d), VolumeEmpty)
	refused(t, boot(t, b, d), VolumeData, UncleanEnd)
	refused(t, boot(t, b, d), VolumeEmpty, UncleanEnd)
}

func TestOldVolumeAfterNewOwner(t *testing.T) {
	b, old, fresh := &memory.Backend{}, &disk{}, &disk{}
	k := boot(t, b, old)
	acquire(t, k, VolumeEmpty)
	release(t, k)
	k = boot(t, b, fresh)
	acquire(t, k, VolumeEmpty)
	release(t, k)
	refused(t, boot(t, b, old), VolumeData, VolumeStale)
	acquire(t, boot(t, b, fresh), VolumeData)
}

// TestMarkerComesFirst: after a crash at each moment, the volume knows its try.
func TestMarkerComesFirst(t *testing.T) {
	b, d := &memory.Backend{}, &disk{}
	n := &network{Backend: b}
	d.wrote = func() {
		if n.writes > 0 {
			t.Error("the record came before the marker")
		}
	}
	acquire(t, boot(t, n, d), VolumeEmpty)
	if d.marker.Next != record(t, b).Claim || d.marker.Clean {
		t.Errorf("marker: %+v", d.marker)
	}

	for name, broken := range map[string]*disk{"write": {writeFails: true}, "read": {readFails: true}} {
		n := &network{Backend: &memory.Backend{}}
		refused(t, boot(t, n, broken), VolumeEmpty, MarkerInvalid)
		if n.writes > 0 {
			t.Errorf("%s fails: the record changed", name)
		}
	}
}

// TestCrashBeforeRecord: the marker is there, but the record is not.
func TestCrashBeforeRecord(t *testing.T) {
	b, d := &memory.Backend{}, &disk{}
	refused(t, boot(t, &network{Backend: b, write: neverSent}, d), VolumeEmpty, Uncertain)
	k := boot(t, b, d)
	acquire(t, k, VolumeEmpty)
	release(t, k)
	refused(t, boot(t, &network{Backend: b, write: neverSent}, d), VolumeData, Uncertain)
	acquire(t, boot(t, b, d), VolumeData)
}

func TestAmbiguousAcquire(t *testing.T) {
	noVersion := func(arrive func() Writing) Writing { arrive(); return Writing{State: Written} }
	for name, write := range map[string]func(func() Writing) Writing{
		"reply lost": replyLost, "client repeats": repeated, "no version": noVersion,
	} {
		for _, taken := range []bool{false, true} {
			b := &memory.Backend{}
			if taken {
				k := boot(t, b, &disk{})
				acquire(t, k, VolumeEmpty)
				release(t, k)
			}
			n := &network{Backend: b, write: write}
			k := boot(t, n, &disk{})
			if err := k.Acquire(t.Context(), VolumeEmpty, PlaceUnused); err != nil {
				t.Errorf("%s, taken %v: %v", name, taken, err)
				continue
			}
			// The keeper knows the version, so that a release works.
			n.write = nil
			release(t, k)
			acquire(t, boot(t, b, &disk{}), VolumeEmpty)
		}
	}
}

// TestLateAcquire: the write arrives after the answer was unknown.
func TestLateAcquire(t *testing.T) {
	for _, taken := range []bool{false, true} {
		start := func() (*memory.Backend, *Keeper, *network, *[]func() Writing) {
			b := &memory.Backend{}
			if taken {
				k := boot(t, b, &disk{})
				acquire(t, k, VolumeEmpty)
				release(t, k)
			}
			late := &[]func() Writing{}
			n := &network{Backend: b, write: func(arrive func() Writing) Writing {
				*late = append(*late, arrive)
				return Writing{}
			}}
			k := boot(t, n, &disk{})
			refused(t, k, VolumeEmpty, Uncertain)
			return b, k, n, late
		}

		// It arrives before the next try.
		b, k, n, late := start()
		(*late)[0]()
		writes := n.writes
		acquire(t, k, VolumeEmpty)
		if n.writes != writes {
			t.Error("the keeper wrote again, but was already the owner")
		}

		// It arrives after the next try. Both are the same claim.
		b, k, n, late = start()
		n.write = nil
		acquire(t, k, VolumeEmpty)
		mine := record(t, b)
		if w := (*late)[0](); w.State != Refused || record(t, b) != mine {
			t.Errorf("the late write had an effect: %+v", w)
		}
		if err := k.Check(t.Context()); err != nil {
			t.Error(err)
		}

		// A different instance is faster than the late write.
		b, k, n, late = start()
		other := boot(t, b, &disk{})
		acquire(t, other, VolumeEmpty)
		if w := (*late)[0](); w.State != Refused {
			t.Errorf("the late write had an effect: %+v", w)
		}
		refused(t, k, VolumeEmpty, HeldByOther)
		if err := other.Check(t.Context()); err != nil {
			t.Error(err)
		}
		// After its release, the first instance makes a new claim.
		release(t, other)
		n.write = nil
		acquire(t, k, VolumeEmpty)
		if record(t, b).Claim.Generation != 2+map[bool]uint64{true: 1}[taken] {
			t.Errorf("generation: %+v", record(t, b))
		}
	}
}

// TestRetryKeepsTheClaim: a second try is the same write, so that both cannot
// become two owners.
func TestRetryKeepsTheClaim(t *testing.T) {
	d := &disk{}
	k := boot(t, &network{Backend: &memory.Backend{}, write: neverSent}, d)
	refused(t, k, VolumeEmpty, Uncertain)
	first := d.marker.Next
	refused(t, k, VolumeEmpty, Uncertain)
	if first.ID == "" || d.marker.Next != first {
		t.Errorf("%+v, then %+v", first, d.marker.Next)
	}
}

// TestClaimFromVolumeIsNotMine: a copy that starts during the first try sees
// the claim in the marker and in the record. It is still not the owner.
func TestClaimFromVolumeIsNotMine(t *testing.T) {
	b, d := &memory.Backend{}, &disk{}
	var twin *disk
	n := &network{Backend: b, write: func(arrive func() Writing) Writing {
		twin = d.copy()
		return arrive()
	}}
	acquire(t, boot(t, n, d), VolumeEmpty)
	if twin.marker.Next != record(t, b).Claim {
		t.Fatal("the copy does not have the claim, so this test proves nothing")
	}
	refused(t, boot(t, b, twin), VolumeEmpty, UncleanEnd)
	refused(t, boot(t, b, twin), VolumeData, UncleanEnd)
}

func TestOtherIsFaster(t *testing.T) {
	b := &memory.Backend{}
	var other *Keeper
	n := &network{Backend: b, write: func(arrive func() Writing) Writing {
		if other == nil {
			other = boot(t, b, &disk{})
			acquire(t, other, VolumeEmpty)
		}
		return arrive()
	}}
	k := boot(t, n, &disk{})
	refused(t, k, VolumeEmpty, Raced)
	refused(t, k, VolumeEmpty, HeldByOther)
	if err := other.Check(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestAcquireWithoutClearAnswer(t *testing.T) {
	d := &disk{}
	n := &network{Backend: &memory.Backend{}, read: outage}
	refused(t, boot(t, n, d), VolumeEmpty, RecordUnknown)
	n.read = func(func() Reading) Reading { return Reading{State: Found, Body: []byte("{}")} }
	refused(t, boot(t, n, d), VolumeEmpty, RecordUnknown)
	n.read = func(func() Reading) Reading { return Reading{State: Found, Version: "1", Body: []byte("{}")} }
	refused(t, boot(t, n, d), VolumeEmpty, RecordInvalid)
	if n.writes > 0 || d.marker != (Marker{}) {
		t.Error("something changed")
	}

	// The backend refuses the write, but the record is still the same.
	n = &network{Backend: &memory.Backend{}, write: func(func() Writing) Writing { return Writing{State: Refused} }}
	refused(t, boot(t, n, d), VolumeEmpty, Uncertain)
	// The record is there, but nobody can read it after the write.
	n = &network{Backend: &memory.Backend{}, write: replyLost}
	n.read = func(arrive func() Reading) Reading {
		if n.writes > 0 {
			return Reading{}
		}
		return arrive()
	}
	k := boot(t, n, d)
	refused(t, k, VolumeEmpty, Uncertain)
	n.read = nil
	acquire(t, k, VolumeEmpty)
}

func TestPlaceMustBeUnused(t *testing.T) {
	for _, place := range []Place{PlaceUnknown, PlaceUsed} {
		n := &network{Backend: &memory.Backend{}}
		var r *Refusal
		if err := boot(t, n, &disk{}).Acquire(t.Context(), VolumeEmpty, place); !errors.As(err, &r) || r.Reason != PlaceNotUnused {
			t.Errorf("place %d: %v", place, err)
		}
		if n.writes > 0 {
			t.Errorf("place %d: wrote", place)
		}
	}
}

func TestFence(t *testing.T) {
	start := func() (*memory.Backend, *disk, *platform, Claim) {
		b, d := &memory.Backend{}, &disk{}
		acquire(t, boot(t, b, d), VolumeEmpty)
		claim := record(t, b).Claim
		return b, d, &platform{ended: map[Claim]bool{claim: true}}, claim
	}

	b, _, p, claim := start()
	acquire(t, bootWith(t, b, &disk{}, p), VolumeEmpty)
	if !slices.Equal(p.asked, []Claim{claim}) || record(t, b).Claim.Generation != 2 {
		t.Errorf("asked %+v, record %+v", p.asked, record(t, b))
	}
	// The proof is for the old claim, and not for the new one.
	refused(t, bootWith(t, b, &disk{}, p), VolumeEmpty, HeldByOther)

	b, d, p, _ := start()
	refused(t, bootWith(t, b, d.copy(), p), VolumeData, VolumeNotProven)
	p.sameVolume = true
	// A crash before the record keeps the volume usable.
	refused(t, bootWith(t, &network{Backend: b, write: neverSent}, d, p), VolumeData, Uncertain)
	acquire(t, bootWith(t, b, d, p), VolumeData)

	b, _, p, _ = start()
	p.err = context.DeadlineExceeded
	refused(t, bootWith(t, b, &disk{}, p), VolumeEmpty, HeldByOther)
	p.err, p.ended = nil, nil
	refused(t, bootWith(t, b, &disk{}, p), VolumeEmpty, HeldByOther)

	// The platform cannot know an owner without a name.
	b, p = &memory.Backend{}, &platform{ended: map[Claim]bool{}}
	k, err := New(Config{Backend: b, Markers: &disk{}})
	if err != nil {
		t.Fatal(err)
	}
	acquire(t, k, VolumeEmpty)
	p.ended[record(t, b).Claim] = true
	refused(t, bootWith(t, b, &disk{}, p), VolumeEmpty, HeldByOther)
	if len(p.asked) > 0 {
		t.Error("asked the platform about an owner without a name")
	}
}
