package ownership_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	. "github.com/BunnyWay/magic-postgres/internal/ownership"
	"github.com/BunnyWay/magic-postgres/internal/ownership/memory"
)

var errDisk = errors.New("disk")

// network is the way of one instance to the backend. The hooks see each
// request, and decide if and when it arrives.
type network struct {
	*memory.Backend
	guarantees    *Guarantees
	read          func(arrive func() Reading) Reading
	write         func(arrive func() Writing) Writing
	reads, writes int
}

func (n *network) Guarantees() Guarantees {
	if n.guarantees != nil {
		return *n.guarantees
	}
	return n.Backend.Guarantees()
}

func (n *network) Read(ctx context.Context) Reading {
	n.reads++
	arrive := func() Reading { return n.Backend.Read(ctx) }
	if n.read != nil {
		return n.read(arrive)
	}
	return arrive()
}

func (n *network) Create(ctx context.Context, body []byte) Writing {
	return n.send(func() Writing { return n.Backend.Create(ctx, body) })
}

func (n *network) Replace(ctx context.Context, v Version, body []byte) Writing {
	return n.send(func() Writing { return n.Backend.Replace(ctx, v, body) })
}

func (n *network) send(arrive func() Writing) Writing {
	n.writes++
	if n.write != nil {
		return n.write(arrive)
	}
	return arrive()
}

// The ways a write can go wrong.
func replyLost(arrive func() Writing) Writing { arrive(); return Writing{} }
func neverSent(func() Writing) Writing        { return Writing{} }

// repeated is a client that sends the same request two times.
func repeated(arrive func() Writing) Writing { arrive(); return arrive() }

func outage(func() Reading) Reading { return Reading{} }

// disk is one volume.
type disk struct {
	mu                    sync.Mutex
	marker                Marker
	readFails, writeFails bool
	wrote                 func()
}

func (d *disk) Read() (Marker, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.readFails {
		return Marker{}, errDisk
	}
	return d.marker, nil
}

func (d *disk) Write(m Marker) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.writeFails {
		return errDisk
	}
	d.marker = m
	if d.wrote != nil {
		d.wrote()
	}
	return nil
}

func (d *disk) copy() *disk {
	d.mu.Lock()
	defer d.mu.Unlock()
	return &disk{marker: d.marker}
}

// platform is a Fence with fixed answers.
type platform struct {
	ended      map[Claim]bool
	sameVolume bool
	err        error
	asked      []Claim
}

func (p *platform) Confirm(_ context.Context, old Claim) (Proof, error) {
	p.asked = append(p.asked, old)
	return Proof{Claim: old, Ended: p.ended[old], SameVolume: p.sameVolume}, p.err
}

// boot is one start of an instance.
func boot(t *testing.T, b Backend, d *disk) *Keeper { return bootWith(t, b, d, nil) }

func bootWith(t *testing.T, b Backend, d *disk, f Fence) *Keeper {
	t.Helper()
	k, err := New(Config{Backend: b, Markers: d, Fence: f, Holder: "instance"})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func acquire(t *testing.T, k *Keeper, v Volume) {
	t.Helper()
	if err := k.Acquire(t.Context(), v, PlaceUnused); err != nil {
		t.Fatal(err)
	}
	if k.Standing() != Confirmed {
		t.Fatalf("a new owner has the standing %d", k.Standing())
	}
}

func refused(t *testing.T, k *Keeper, v Volume, want Reason) {
	t.Helper()
	err := k.Acquire(t.Context(), v, PlaceUnused)
	var r *Refusal
	if !errors.As(err, &r) || r.Reason != want {
		t.Fatalf("got %v, want the reason %q", err, want)
	}
	if k.Standing() != NotOwner || k.Standing().MayRun() {
		t.Fatalf("a refused instance has the standing %d", k.Standing())
	}
}

var stopped = Stopped{DatabaseClean: true, WorkersEnded: true}

func release(t *testing.T, k *Keeper) {
	t.Helper()
	if err := k.Release(t.Context(), stopped); err != nil {
		t.Fatal(err)
	}
	if k.Standing() != NotOwner {
		t.Fatalf("after a release, the standing is %d", k.Standing())
	}
}

// record reads the object without the code of the package.
func record(t *testing.T, b *memory.Backend) (r Record) {
	t.Helper()
	if err := json.Unmarshal(b.Read(t.Context()).Body, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// overwrite puts content into the record, as a broken backend or a person can.
func overwrite(t *testing.T, b *memory.Backend, body []byte) {
	t.Helper()
	if w := b.Replace(t.Context(), b.Read(t.Context()).Version, body); w.State != Written {
		t.Fatal("cannot overwrite the record")
	}
}

func text(t *testing.T, r Record) []byte {
	t.Helper()
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return body
}
