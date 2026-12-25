package ownership_test

import (
	"context"
	"errors"
	"testing"

	. "github.com/BunnyWay/magic-postgres/internal/ownership"
	"github.com/BunnyWay/magic-postgres/internal/ownership/memory"
)

// internal/restore asks for ownership with this method.
var _ interface{ Check(context.Context) error } = (*Keeper)(nil)

func TestCheckBeforeAcquire(t *testing.T) {
	if err := boot(t, &memory.Backend{}, &disk{}).Check(t.Context()); !errors.Is(err, ErrOrder) {
		t.Error(err)
	}
}

// TestUnverifiedOwnerContinues: without a clear answer the database runs on,
// but no part may write to S3 on the word of the keeper.
func TestUnverifiedOwnerContinues(t *testing.T) {
	b := &memory.Backend{}
	n := &network{Backend: b}
	k := boot(t, n, &disk{})
	old := boot(t, b, &disk{})
	acquire(t, old, VolumeEmpty)
	earlier := b.Read(t.Context())
	release(t, old)
	acquire(t, k, VolumeEmpty)
	writes := n.writes

	for name, read := range map[string]func(func() Reading) Reading{
		"outage":     outage,
		"absent":     func(func() Reading) Reading { return Reading{State: Absent} },
		"not valid":  func(func() Reading) Reading { return Reading{State: Found, Version: "9", Body: []byte("?")} },
		"older":      func(func() Reading) Reading { return earlier },
		"no version": func(arrive func() Reading) Reading { r := arrive(); r.Version = ""; return r },
	} {
		n.read = read
		for range 3 {
			if err := k.Check(t.Context()); !errors.Is(err, ErrUnverified) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if k.Standing() != Unverified || !k.Standing().MayRun() {
			t.Errorf("%s: standing %d", name, k.Standing())
		}
		n.read = nil
		if err := k.Check(t.Context()); err != nil || k.Standing() != Confirmed || !k.Standing().MayRun() {
			t.Errorf("after %s: %v, standing %d", name, err, k.Standing())
		}
	}
	if n.writes != writes {
		t.Error("a check wrote")
	}
}

func TestLostIsFinal(t *testing.T) {
	for name, change := range map[string]func(*Record){
		"new owner":       func(r *Record) { r.Claim = Claim{Generation: r.Claim.Generation + 1, ID: "x"} },
		"same generation": func(r *Record) { r.Claim.ID = "x" },
		"foreign release": func(r *Record) { r.Phase = Released },
	} {
		b, d := &memory.Backend{}, &disk{}
		k := boot(t, b, d)
		acquire(t, k, VolumeEmpty)
		mine := b.Read(t.Context()).Body
		foreign := record(t, b)
		change(&foreign)
		overwrite(t, b, text(t, foreign))

		if err := k.Check(t.Context()); !errors.Is(err, ErrLost) || k.Standing() != Lost || k.Standing().MayRun() {
			t.Errorf("%s: %v, standing %d", name, err, k.Standing())
		}
		marker := d.marker
		if err := k.Release(t.Context(), stopped); !errors.Is(err, ErrLost) {
			t.Errorf("%s: release: %v", name, err)
		}
		if record(t, b) != foreign || d.marker != marker {
			t.Errorf("%s: a lost owner changed something", name)
		}
		overwrite(t, b, mine)
		if err := k.Check(t.Context()); !errors.Is(err, ErrLost) {
			t.Errorf("%s: came back: %v", name, err)
		}
		if err := k.Acquire(t.Context(), VolumeData, PlaceUnused); !errors.Is(err, ErrOrder) {
			t.Errorf("%s: acquired again: %v", name, err)
		}
	}
}

func TestReleaseNeedsTheEndOfAllWork(t *testing.T) {
	b, d := &memory.Backend{}, &disk{}
	k := boot(t, b, d)
	acquire(t, k, VolumeEmpty)
	marker := d.marker
	for _, s := range []Stopped{{}, {DatabaseClean: true}, {WorkersEnded: true}} {
		if err := k.Release(t.Context(), s); !errors.Is(err, ErrStillRunning) {
			t.Errorf("%+v: %v", s, err)
		}
	}
	if record(t, b).Phase != Held || d.marker != marker || k.Standing() != Confirmed {
		t.Error("something changed")
	}
	refused(t, boot(t, b, &disk{}), VolumeEmpty, HeldByOther)
	release(t, k)
}

func TestReleaseWritesMarkerFirst(t *testing.T) {
	b, d := &memory.Backend{}, &disk{}
	n := &network{Backend: b}
	k := boot(t, n, d)
	acquire(t, k, VolumeEmpty)
	claim := record(t, b).Claim

	d.writeFails = true
	if err := k.Release(t.Context(), stopped); !errors.Is(err, ErrMarker) || record(t, b).Phase != Held {
		t.Errorf("%v, record %+v", err, record(t, b))
	}
	// The database ended, so the standing never comes back.
	if err := k.Check(t.Context()); !errors.Is(err, ErrOrder) || k.Standing() != NotOwner {
		t.Errorf("%v, standing %d", err, k.Standing())
	}
	d.writeFails = false
	d.wrote = func() {
		if n.writes != 1 {
			t.Error("the record came before the marker")
		}
	}
	release(t, k)
	if d.marker != (Marker{Base: claim, Clean: true}) {
		t.Errorf("marker: %+v", d.marker)
	}
}

func TestReleaseEndsTheKeeper(t *testing.T) {
	b, d := &memory.Backend{}, &disk{}
	k := boot(t, b, d)
	if err := k.Release(t.Context(), stopped); !errors.Is(err, ErrOrder) {
		t.Errorf("before acquire: %v", err)
	}
	acquire(t, k, VolumeEmpty)
	if err := k.Acquire(t.Context(), VolumeData, PlaceUnused); !errors.Is(err, ErrOrder) || k.Standing() != Confirmed {
		t.Errorf("second acquire: %v", err)
	}
	release(t, k)
	acquire(t, boot(t, b, d), VolumeData)
	before := record(t, b)
	// A second release does nothing, also when there is a new owner.
	release(t, k)
	if record(t, b) != before {
		t.Error("a second release changed the record")
	}
	if err := k.Check(t.Context()); !errors.Is(err, ErrOrder) {
		t.Errorf("check: %v", err)
	}
	if err := k.Acquire(t.Context(), VolumeData, PlaceUnused); !errors.Is(err, ErrOrder) {
		t.Errorf("acquire: %v", err)
	}
}

func TestAmbiguousRelease(t *testing.T) {
	for name, write := range map[string]func(func() Writing) Writing{"reply lost": replyLost, "client repeats": repeated} {
		b, d := &memory.Backend{}, &disk{}
		n := &network{Backend: b}
		k := boot(t, n, d)
		acquire(t, k, VolumeEmpty)
		n.write = write
		if err := k.Release(t.Context(), stopped); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		acquire(t, boot(t, b, d), VolumeData)
	}
}

// TestReleaseDuringOutage: the volume stopped cleanly, but S3 does not know it.
// A copy of the volume has the same marker, so the next start refuses.
func TestReleaseDuringOutage(t *testing.T) {
	b, d := &memory.Backend{}, &disk{}
	n := &network{Backend: b}
	k := boot(t, n, d)
	acquire(t, k, VolumeEmpty)

	var late []func() Writing
	n.write = func(arrive func() Writing) Writing { late = append(late, arrive); return Writing{} }
	if err := k.Release(t.Context(), stopped); !errors.Is(err, ErrUncertain) {
		t.Fatal(err)
	}
	n.read = outage
	if err := k.Release(t.Context(), stopped); !errors.Is(err, ErrUncertain) {
		t.Fatal(err)
	}
	refused(t, boot(t, b, d), VolumeData, StopNotPublished)
	refused(t, boot(t, b, &disk{}), VolumeEmpty, HeldByOther)

	// The first write arrives. The next release sees it.
	late[0]()
	n.read, n.write = nil, nil
	release(t, k)
	next := boot(t, b, d)
	acquire(t, next, VolumeData)
	// The second write arrives after the new owner.
	if w := late[1](); w.State != Refused {
		t.Errorf("a late release had an effect: %+v", w)
	}
	if err := next.Check(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestReleaseFindsNewVersion: the record is the same, but has a new version.
func TestReleaseFindsNewVersion(t *testing.T) {
	b := &memory.Backend{}
	k := boot(t, b, &disk{})
	acquire(t, k, VolumeEmpty)
	overwrite(t, b, b.Read(t.Context()).Body)
	if err := k.Release(t.Context(), stopped); !errors.Is(err, ErrUncertain) {
		t.Fatal(err)
	}
	release(t, k)
}

func TestReleaseFindsNewOwner(t *testing.T) {
	b := &memory.Backend{}
	k := boot(t, b, &disk{})
	acquire(t, k, VolumeEmpty)
	foreign := record(t, b)
	foreign.Claim = Claim{Generation: 2, ID: "x"}
	overwrite(t, b, text(t, foreign))
	if err := k.Release(t.Context(), stopped); !errors.Is(err, ErrLost) || k.Standing() != Lost {
		t.Errorf("%v, standing %d", err, k.Standing())
	}
	if record(t, b) != foreign {
		t.Error("the release changed the record of a new owner")
	}
	if err := k.Check(t.Context()); !errors.Is(err, ErrLost) {
		t.Errorf("a check after it: %v", err)
	}
}

// TestReleaseArrivedAndNewOwner: the release arrived, but nobody heard it. The
// next try finds a new owner, and must not touch its record.
func TestReleaseArrivedAndNewOwner(t *testing.T) {
	b, d := &memory.Backend{}, &disk{}
	n := &network{Backend: b}
	k := boot(t, n, d)
	acquire(t, k, VolumeEmpty)
	n.write, n.read = replyLost, outage
	if err := k.Release(t.Context(), stopped); !errors.Is(err, ErrUncertain) {
		t.Fatal(err)
	}
	next := boot(t, b, &disk{})
	acquire(t, next, VolumeEmpty)
	n.write, n.read = nil, nil
	for range 2 {
		if err := k.Release(t.Context(), stopped); !errors.Is(err, ErrLost) {
			t.Error(err)
		}
	}
	if err := next.Check(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestSlowCheck: the read saw the owner, but its answer comes after a release or
// after a loss. The old answer must not bring the ownership back.
func TestSlowCheck(t *testing.T) {
	for name, c := range map[string]struct {
		change   func(*memory.Backend, *Keeper)
		want     error
		standing Standing
	}{
		"release": {func(_ *memory.Backend, k *Keeper) { release(t, k) }, ErrOrder, NotOwner},
		"loss": {func(b *memory.Backend, k *Keeper) {
			foreign := record(t, b)
			foreign.Claim = Claim{Generation: 2, ID: "x"}
			overwrite(t, b, text(t, foreign))
			if err := k.Check(t.Context()); !errors.Is(err, ErrLost) {
				t.Error(err)
			}
		}, ErrLost, Lost},
	} {
		b := &memory.Backend{}
		n := &network{Backend: b}
		k := boot(t, n, &disk{})
		acquire(t, k, VolumeEmpty)
		n.read = func(arrive func() Reading) Reading {
			seen := arrive()
			n.read = nil
			c.change(b, k)
			return seen
		}
		if err := k.Check(t.Context()); !errors.Is(err, c.want) || k.Standing() != c.standing {
			t.Errorf("%s: %v, standing %d", name, err, k.Standing())
		}
	}
	if (&Refusal{HeldByOther}).Error() == (&Refusal{VolumeStale}).Error() {
		t.Error("the error does not name the reason")
	}
}
