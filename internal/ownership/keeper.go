package ownership

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
)

var (
	// ErrConfig means that a part is missing or not valid.
	ErrConfig = errors.New("ownership: the backend, the marker, or the holder is missing or not valid")
	// ErrGuarantees means that this backend cannot select one owner.
	ErrGuarantees = errors.New("ownership: the backend is not proven to be atomic and fresh")
	// ErrOrder means that the keeper is not in the right state for this call.
	ErrOrder = errors.New("ownership: this keeper cannot do this step now")
	// ErrUnverified: the database can continue, but nobody may write to S3 now.
	ErrUnverified = errors.New("ownership: cannot confirm the ownership now")
	// ErrLost: the caller must stop the database and all workers now.
	ErrLost = errors.New("ownership: a different instance is the owner")
	// ErrStillRunning means that the release did not begin.
	ErrStillRunning = errors.New("ownership: the database or a worker did not end cleanly")
	// ErrMarker and ErrUncertain: the caller can call Release again.
	ErrMarker    = errors.New("ownership: cannot write the marker on the volume")
	ErrUncertain = errors.New("ownership: cannot confirm the release")
)

// Refusal is the error of Acquire. The database must not start.
type Refusal struct{ Reason Reason }

func (r *Refusal) Error() string { return "ownership: refused: " + r.Reason.String() }

// Standing is what an instance knows about its own ownership.
type Standing int

const (
	// NotOwner is the zero value. It is also the standing during a release.
	NotOwner Standing = iota
	Confirmed
	// Unverified means that the last check had no clear answer.
	Unverified
	// Lost is final.
	Lost
)

// MayRun tells if the database may run. An owner without a clear answer
// continues, because nobody can become the owner without its release or its
// proven end.
func (s Standing) MayRun() bool { return s == Confirmed || s == Unverified }

// judge compares a read with the own claim. Only a valid record that is not
// older proves a loss.
func judge(own Claim, s snapshot) Standing {
	switch {
	case s.state != Found || !s.record.valid() || s.record.Claim.Generation < own.Generation:
		return Unverified
	case s.record == Record{format, Held, own}:
		return Confirmed
	}
	return Lost
}

// Stopped is the statement of the caller before a release. The caller sets a
// field only after it saw the end of the processes.
type Stopped struct {
	// DatabaseClean: Postgres ended with a clean stop, and not with a crash.
	DatabaseClean bool
	// WorkersEnded: no backup, archive, restore, or deletion runs or starts.
	WorkersEnded bool
}

// Config has the parts of a Keeper.
type Config struct {
	Backend Backend
	Markers Markers
	// Fence is empty if the platform has no such proof.
	Fence Fence
	// Holder is the name of this instance on the platform, or empty. Without it,
	// Fence can never help after a crash of this instance.
	Holder string
}

// Keeper is the ownership of one start of one instance. It is safe for parallel
// use. It never repeats a request on its own, and starts nothing in the
// background.
type Keeper struct {
	config Config

	// step allows one Acquire or Release at a time. It protects the next fields.
	step sync.Mutex
	// claim is the own claim. Before the ownership, it is the claim of a try with
	// an unknown outcome.
	claim Claim
	// base is the version that the claim replaces, or empty for a create.
	base Version
	// version is the own write in the backend.
	version Version

	mu       sync.Mutex
	phase    phase
	standing Standing
}

// phase only goes forward.
type phase int

const (
	idle phase = iota
	owning
	releasing
	done
)

// New needs a backend with all guarantees.
func New(c Config) (*Keeper, error) {
	if c.Backend == nil || c.Markers == nil || !text(c.Holder) {
		return nil, ErrConfig
	}
	if c.Backend.Guarantees() != (Guarantees{AtomicCreate: true, AtomicReplace: true, FreshRead: true}) {
		return nil, ErrGuarantees
	}
	return &Keeper{config: c}, nil
}

// snapshot is one read. The record is the zero value if the content is not
// valid.
type snapshot struct {
	state   ReadState
	version Version
	record  Record
}

func (k *Keeper) read(ctx context.Context) snapshot {
	r := k.config.Backend.Read(ctx)
	switch {
	case r.State == Absent:
		return snapshot{state: Absent}
	case r.State != Found || r.Version == "":
		return snapshot{}
	}
	record, _ := decode(r.Body)
	return snapshot{Found, r.Version, record}
}

// Acquire gets the ownership, or returns a Refusal. The database may start only
// after nil. After Raced or Uncertain, the caller can call it again.
//
// After Uncertain, the claim can still arrive. If the instance ends then, the
// record can name an owner that does not exist. This blocks each later start,
// but never gives two owners. So the caller tries again before it gives up.
func (k *Keeper) Acquire(ctx context.Context, volume Volume, place Place) error {
	k.step.Lock()
	defer k.step.Unlock()
	if k.now() != idle {
		return ErrOrder
	}
	seen := k.read(ctx)
	if k.mine(seen) {
		return k.own(seen.version)
	}
	marker, err := k.config.Markers.Read()
	if err != nil {
		return &Refusal{MarkerInvalid}
	}
	action, reason := Decide(Facts{
		Reading: seen.state, Record: seen.record, Volume: volume, Place: place,
		Marker: marker, Proof: k.proof(ctx, seen.record),
	})
	if action == Refuse {
		return &Refusal{reason}
	}

	// A try with an unknown outcome can still arrive while the version is the
	// same. The next try then is the same claim, so both are one owner.
	last := seen.record.Claim
	if k.claim == (Claim{}) || k.base != seen.version {
		k.claim = Claim{Generation: last.Generation + 1, ID: rand.Text(), Holder: k.config.Holder}
		k.base = seen.version
	}
	// The marker comes first. If not, a crash after the record leaves a volume
	// that does not know its own claim.
	marker = Marker{Base: last, Clean: seen.record.Phase == Released, Next: k.claim}
	if k.config.Markers.Write(marker) != nil {
		return &Refusal{MarkerInvalid}
	}
	body := encode(Record{format, Held, k.claim})
	var w Writing
	if action == CreateFirst {
		w = k.config.Backend.Create(ctx, body)
	} else {
		w = k.config.Backend.Replace(ctx, seen.version, body)
	}
	if w.State == Written && w.Version != "" {
		return k.own(w.Version)
	}
	// Also a refusal can be the answer to an own write that a client repeated.
	after := k.read(ctx)
	switch {
	case k.mine(after):
		return k.own(after.version)
	case after.state == Found && after.version != seen.version:
		return &Refusal{Raced}
	}
	return &Refusal{Uncertain}
}

// mine tells if the record has the claim of this keeper. The claim is only in
// the memory of this process, so a copy of the volume cannot have it.
func (k *Keeper) mine(s snapshot) bool {
	return k.claim != Claim{} && s.record == Record{format, Held, k.claim}
}

// proof asks the platform about an owner that did not release.
func (k *Keeper) proof(ctx context.Context, r Record) Proof {
	if k.config.Fence == nil || r.Phase != Held || r.Claim.Holder == "" {
		return Proof{}
	}
	p, err := k.config.Fence.Confirm(ctx, r.Claim)
	if err != nil {
		return Proof{}
	}
	return p
}

func (k *Keeper) own(v Version) error {
	k.version = v
	k.set(owning, Confirmed)
	return nil
}

func (k *Keeper) set(p phase, s Standing) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.phase, k.standing = p, s
}

func (k *Keeper) now() phase {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.phase
}

// Standing returns the result of the last step, without a request.
func (k *Keeper) Standing() Standing {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.standing
}

// Check reads the record. Only nil allows a write to S3. ErrUnverified lets the
// database continue. After ErrLost, the caller must stop it.
//
// The answer is about the moment of the read. A write that follows can be later
// than a change of the owner, so nil is not a fence.
func (k *Keeper) Check(ctx context.Context) error {
	k.mu.Lock()
	phase, standing := k.phase, k.standing
	k.mu.Unlock()
	if standing == Lost {
		return ErrLost
	}
	if phase != owning {
		return ErrOrder
	}
	// The claim does not change after the phase owning begins.
	found := judge(k.claim, k.read(ctx))

	k.mu.Lock()
	defer k.mu.Unlock()
	if k.standing == Lost {
		return ErrLost
	}
	if k.phase != owning {
		return ErrOrder
	}
	k.standing = found
	switch found {
	case Confirmed:
		return nil
	case Lost:
		return ErrLost
	}
	return ErrUnverified
}

// Release ends the ownership. A different instance can then become the owner.
// Without the end of all work, it changes nothing. After it begins, this
// instance must never start the database again.
//
// After ErrMarker or ErrUncertain, the caller can call it again. ErrLost is
// final. After an uncertain release it can also mean that the release arrived,
// and that the next owner already started.
//
// It does not know if the last changes reached the backup. An owner with a new
// volume must check that itself.
func (k *Keeper) Release(ctx context.Context, s Stopped) error {
	k.step.Lock()
	defer k.step.Unlock()
	k.mu.Lock()
	phase, standing := k.phase, k.standing
	if phase == owning && standing != Lost && s.DatabaseClean && s.WorkersEnded {
		k.phase, k.standing = releasing, NotOwner
	}
	k.mu.Unlock()
	switch {
	case standing == Lost:
		return ErrLost
	case phase == idle:
		return ErrOrder
	case phase == done:
		return nil
	case !s.DatabaseClean || !s.WorkersEnded:
		return ErrStillRunning
	}

	if k.config.Markers.Write(Marker{Base: k.claim, Clean: true}) != nil {
		return ErrMarker
	}
	free := Record{format, Released, k.claim}
	if w := k.config.Backend.Replace(ctx, k.version, encode(free)); w.State == Written {
		k.set(done, NotOwner)
		return nil
	}
	after := k.read(ctx)
	if after.record == free {
		k.set(done, NotOwner)
		return nil
	}
	switch judge(k.claim, after) {
	case Lost:
		k.set(releasing, Lost)
		return ErrLost
	case Confirmed:
		k.version = after.version
	}
	return ErrUncertain
}
