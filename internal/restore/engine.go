// Package restore brings a database back from the backups in S3. It decides
// what to restore, and proves the result. It does not know how to reach S3, and
// does not start a program: the interfaces below do this.
//
// A restore works in a second folder on the volume. The database gets its name
// in the last step, and only if Postgres itself proves that it repeated all
// changes that the plan asks for. If anything is not clear, there is no
// restore.
package restore

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Repository reads one place in S3, and never writes to it. A copy needs only
// a key that can read. Each method waits while S3 does not answer.
type Repository interface {
	Place() Place
	Look(ctx context.Context) (Archive, error)
	// Describe gives the details of one backup.
	Describe(ctx context.Context, label string) (Contents, error)
}

// Receipts keeps the record of the own place, at Place.Receipt.
type Receipts interface {
	Place() Place
	// Read returns fs.ErrNotExist only if S3 proves that there is no record.
	Read(ctx context.Context) ([]byte, error)
	Write(ctx context.Context, content []byte) error
}

// Tool writes a backup into an empty folder. It must follow Plan.ToolArgs, and
// must return only after all its processes ended. A warning about a damaged page
// must be an error, because pgBackRest can end with 0 after it.
type Tool interface {
	Restore(ctx context.Context, p Plan, folder string, report func(done, total int64)) error
}

// Postgres repeats the changes in a folder, with ReplayOptions, and without
// access for anybody. After the promotion it collects the evidence, and stops
// cleanly. It must return only after all its processes ended.
type Postgres interface {
	Replay(ctx context.Context, p Plan, folder string, report func(done, total int64)) (Evidence, error)
}

// Engine restores one database.
type Engine struct {
	Volume Volume
	// Major is the version of the Postgres programs.
	Major string
	// AutoRestore is the setting of the customer. If it is off, a request must
	// name both a source and a moment. It never replaces an Approval.
	AutoRestore bool
	// App is the ID of the app on the platform. Each Approval names it.
	App string
	// Own is the place of the database. Source is the place for a copy, with its
	// own key. It is empty without a copy.
	Own, Source Repository
	// Receipts is empty only if backups are off. Then no restore is possible.
	Receipts Receipts
	Owner    Owner
	Tool     Tool
	Postgres Postgres
	// Report receives the progress, at most one time in each period Every, and at
	// the begin of each phase. It must return quickly. Zero means 10 seconds.
	Report func(Progress)
	Every  time.Duration
	Now    func() time.Time
	// OnPlan hears about the plan of an approved restore, before the first change.
	// It is optional.
	OnPlan func(Plan)
	// OnGap hears about a gap one time, before the engine looks again. It is
	// optional.
	OnGap func(Gap)
	// Pause waits between two looks. It is optional.
	Pause func(ctx context.Context, d time.Duration) error
	// Free gives the free space for a folder. It is optional.
	Free func(folder string) (int64, error)
}

// Status is what the start of Postgres must know.
type Status struct {
	// Restored means that the database came from a restore.
	Restored bool
	// Copy is the ID of a copy, or empty.
	Copy string
	// Held means that nobody adopted the copy. Postgres must start with
	// HeldOptions.
	Held bool
}

// Result is a restore that ended well.
type Result struct {
	Plan   Plan
	Status Status
	// Timeline is the new timeline of the database.
	Timeline uint32
	// Subscriptions is the number of logical subscriptions. After a restore,
	// they can miss changes.
	Subscriptions int
	// Consumed means that the request already ran one time, so this is the
	// newest data.
	Consumed bool
}

// Run restores a database to an empty volume. After an error, the volume has no
// database, except if the problem says Published.
func (e *Engine) Run(ctx context.Context, r Request) (Result, error) {
	result, err := e.run(ctx, r)
	if err == nil {
		return result, nil
	}
	var p *Problem
	if ctx.Err() != nil && !(errors.As(err, &p) && p.Published) {
		// Somebody stopped the container. The next start begins again.
		return Result{}, ctx.Err()
	}
	return Result{}, err
}

func (e *Engine) run(ctx context.Context, r Request) (Result, error) {
	if err := e.setup(); err != nil {
		return Result{}, err
	}
	if _, err := e.Volume.inspect(); err != nil {
		return Result{}, err
	}
	receipt, err := e.receipt(ctx)
	if err != nil {
		return Result{}, err
	}
	p, consumed, err := e.plan(ctx, r, receipt)
	if err != nil {
		return Result{}, err
	}

	// Only from here on, something changes.
	if e.OnPlan != nil {
		e.OnPlan(p)
	}
	if err := e.owns(ctx, p.approval, receipt); err != nil {
		return Result{}, err
	}
	if err := e.Volume.clear(); err != nil {
		return Result{}, err
	}
	if err := e.space(p.Size); err != nil {
		return Result{}, err
	}
	receipt.claim(Attempt{ID: p.Attempt, Request: p.request, Approval: p.approval, Kind: p.Kind, Source: p.Source.String(), Target: p.Target, At: e.now()})
	if err := e.save(ctx, p.approval, receipt); err != nil {
		return Result{}, err
	}
	record := Record{ID: p.Attempt, Kind: p.Kind, Request: p.request, Approval: p.approval, Place: p.Own.String(), SystemID: p.SystemID, Backup: p.Backup}
	evidence, err := e.stage(ctx, p, &record, receipt)
	if err != nil {
		if !published(err) {
			err = e.fail(ctx, receipt, err)
		}
		return Result{}, err
	}
	status, err := e.Settle(ctx)
	if err != nil {
		return Result{}, err
	}
	return Result{Plan: p, Status: status, Timeline: evidence.Timeline, Subscriptions: *evidence.Subscriptions, Consumed: consumed}, nil
}

func (e *Engine) setup() error {
	if e.Own == nil || e.Receipts == nil || e.Owner == nil || e.Tool == nil || e.Postgres == nil || e.Major == "" {
		return problem(ReasonSetup, "")
	}
	if err := e.Own.Place().check(); err != nil {
		return err
	}
	if same, _ := e.Own.Place().same(e.Receipts.Place()); !same {
		return problem(ReasonSetup, "the record belongs to a different place")
	}
	return nil
}

// plan makes all decisions, and changes nothing.
func (e *Engine) plan(ctx context.Context, r Request, receipt *Receipt) (p Plan, consumed bool, err error) {
	own := e.Own.Place()
	r, kind, consumed, err := e.resolve(r, receipt)
	if err != nil {
		return p, false, err
	}
	// No setting and no owner replaces the decision of an operator.
	if r.Approval == nil {
		return p, false, problem(ReasonNoApproval, "")
	}
	// A used approval never falls back to the newest data: a new loss needs a new
	// decision.
	o, request, approval := receipt.Open, r.digest(own), r.Approval.digest(own)
	mine := o != nil && o.Approval == approval
	switch {
	case receipt.consumed(approval) || mine && o.Failed:
		return p, false, problem(ReasonApprovalEnd, "")
	case receipt.givenUp(approval):
		return p, false, problem(ReasonApprovalEnd, "a later approval gave this restore up")
	}
	approved, err := e.approved(*r.Approval)
	if err != nil {
		return p, false, err
	}
	if o != nil && !o.Failed && o.ID != approved.GivesUp && !(mine && o.Request == request) {
		return p, false, problem(ReasonConflict, "its ID is "+o.ID)
	}

	p, from, err := e.find(ctx, r, kind, receipt)
	if err != nil {
		return Plan{}, false, err
	}
	p.Kind, p.Attempt, p.Source, p.Own = kind, rand.Text(), from.Place(), own
	p.request, p.approval = request, approval
	now := e.facts(p, r, receipt)
	p.GivesUp = now.GivesUp
	if mine {
		// The own attempt already replaced the one that the approval gives up.
		p.GivesUp, now.GivesUp = "", approved.GivesUp
	}
	if now.ID = approved.ID; now != approved {
		return Plan{}, false, problem(ReasonApproval, "the request, the backups, or the record changed after this volume issued it")
	}

	contents, err := from.Describe(ctx, p.Backup)
	switch {
	case err != nil:
		return Plan{}, false, because(ReasonUnreadable, "", err)
	case contents.Label != p.Backup || contents.Size <= 0:
		return Plan{}, false, problem(ReasonDamaged, "the details of the backup are not correct")
	case contents.Tablespaces != 0:
		return Plan{}, false, problem(ReasonTablespace, "")
	}
	others := slices.DeleteFunc(slices.Clone(contents.Links), func(name string) bool { return name == walFolder })
	if len(others) > 0 {
		return Plan{}, false, problem(ReasonLinks, strings.Join(others, ", "))
	}
	p.Size, p.LinkedWAL = contents.Size, len(contents.Links) > 0
	return p, consumed, ctx.Err()
}

// resolve finds what a request means now. A request runs one time, so later it
// asks for the newest data of the own place.
func (e *Engine) resolve(r Request, receipt *Receipt) (_ Request, kind Kind, consumed bool, err error) {
	own := e.Own.Place()
	if kind, err = r.sort(own, e.now()); err != nil {
		return r, "", false, err
	}
	if kind.asked() && receipt.consumed(r.digest(own)) {
		r.Source, r.Target, r.Intent = nil, time.Time{}, ""
		kind, err = r.sort(own, e.now())
		return r, kind, true, err
	}
	if kind.asked() && !e.AutoRestore && (r.Source == nil || r.Target.IsZero()) {
		return r, "", false, problem(ReasonAutoOff, "a request must name the source and the moment")
	}
	return r, kind, false, nil
}

// find makes the plan for the data of a request. It asks nobody for an approval.
func (e *Engine) find(ctx context.Context, r Request, kind Kind, receipt *Receipt) (Plan, Repository, error) {
	from := e.Own
	if kind == Copy {
		if e.Source == nil {
			return Plan{}, nil, problem(ReasonSetup, "there is no access to the source")
		}
		if same, _ := e.Source.Place().same(*r.Source); !same {
			return Plan{}, nil, problem(ReasonSetup, "the access is for a different source")
		}
		archive, err := look(ctx, e.Own)
		if err != nil {
			return Plan{}, nil, err
		}
		switch archive.State {
		case Empty:
		case Usable, Unclear:
			return Plan{}, nil, problem(ReasonUsedPlace, "")
		default:
			return Plan{}, nil, problem(ReasonUnreadable, "")
		}
		from = e.Source
	}
	p, err := e.settled(ctx, from, r.Target)
	if err != nil {
		return Plan{}, nil, err
	}
	if r.SystemID != 0 && r.SystemID != p.SystemID {
		return Plan{}, nil, problem(ReasonIdentity, "the request expects a different one")
	}
	if kind != Copy {
		if err := receipt.fits(p); err != nil {
			return Plan{}, nil, err
		}
	}
	return p, from, nil
}

func look(ctx context.Context, r Repository) (Archive, error) {
	a, err := r.Look(ctx)
	if err = errors.Join(err, ctx.Err()); err != nil {
		return Archive{}, because(ReasonUnreadable, "", err)
	}
	return a, nil
}

// space refuses a volume that is too small. Postgres needs some more space for
// the changes.
func (e *Engine) space(size int64) error {
	measure := e.Free
	if measure == nil {
		measure = free
	}
	got, err := measure(filepath.Dir(e.Volume.Data))
	if err != nil {
		return because(ReasonVolume, "the image cannot read the free space", err)
	}
	if needed := size + size/10 + 64<<20; got < needed {
		return problem(ReasonSpace, fmt.Sprintf("the restore needs %d MB, and %d MB are free", needed>>20, got>>20))
	}
	return nil
}

// stage makes the database in the second folder, proves it, and gives it its
// name.
func (e *Engine) stage(ctx context.Context, p Plan, record *Record, receipt *Receipt) (Evidence, error) {
	none := Evidence{}
	folder, err := e.Volume.create(p.Attempt)
	if err != nil {
		return none, err
	}
	m := newMeter(e.Report, e.now, cmp.Or(e.Every, 10*time.Second))
	if err := errors.Join(e.Tool.Restore(ctx, p, folder, m.phase(Download)), ctx.Err()); err != nil {
		return none, because(ReasonTool, "", err)
	}
	if err := checkRestored(folder, e.Major); err != nil {
		return none, err
	}
	record.inherit(folder, receipt)

	evidence, err := e.Postgres.Replay(ctx, p, folder, m.phase(Replay))
	if err := errors.Join(err, ctx.Err()); err != nil {
		if p.Gap != nil && ctx.Err() == nil && ended(err) {
			return none, problem(ReasonGap, "the moment is not before the missing change file "+p.Gap.Missing)
		}
		return none, because(ReasonReplay, "", err)
	}
	if err := p.judge(evidence); err != nil {
		return none, err
	}
	if err := checkReplayed(folder, e.Major, evidence.Timeline); err != nil {
		return none, err
	}
	if err := e.current(ctx, p, evidence.LastFile); err != nil {
		return none, err
	}
	record.Timeline = evidence.Timeline
	if err := writeRecord(folder, *record, e.Volume.Own); err != nil {
		return none, err
	}
	if err := e.owns(ctx, p.approval, receipt); err != nil {
		return none, err
	}
	return evidence, e.Volume.publish()
}

// inherit finds out if the database is a copy. The backup of a copy says so. If
// this is not clear, the database counts as a new copy, so its jobs stay off.
func (r *Record) inherit(folder string, receipt *Receipt) {
	if r.Kind == Copy {
		r.Copy = r.ID
		return
	}
	old, err := readRecord(folder)
	switch {
	case err != nil:
		r.Copy = r.ID
	case old != nil && old.Copy != "":
		r.Copy, r.Adopted = old.Copy, old.Adopted || receipt.Adopted == old.Copy
	}
}

// ended tells if Postgres repeated all changes, and did not find the moment.
func ended(err error) bool {
	var p *Problem
	return errors.As(err, &p) && p.Reason == ReasonTooNew
}

func published(err error) bool {
	var p *Problem
	return errors.As(err, &p) && p.Published
}

// fail records that an attempt ended without a database. If this is not
// possible, only the same request can follow. This is also so after a stop of
// the container, because save does nothing then.
func (e *Engine) fail(ctx context.Context, receipt *Receipt, cause error) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	receipt.Open.Failed = true
	err := e.save(ctx, receipt.Open.Approval, receipt)
	if err == nil {
		// The operator can now use the old volume again, so the approval ends.
		err = e.Volume.retire()
	}
	var p *Problem
	if err != nil && errors.As(cause, &p) {
		p.Err = errors.Join(p.Err, err)
	}
	return cause
}

// Settle completes a restore, and tells how Postgres must start. Call it at each
// start of a database that is on the volume, before Postgres runs. After an
// error, the database must stay closed.
//
// A crash can come between the last step on the volume and the receipt. The
// record in the database folder then proves which attempt is complete.
func (e *Engine) Settle(ctx context.Context) (Status, error) {
	if err := e.Volume.path(); err != nil {
		return Status{}, err
	}
	if entries, err := os.ReadDir(e.Volume.Data); err != nil || len(entries) == 0 {
		return Status{}, because(ReasonVolume, "there is no database", err)
	}
	s, err := e.settle(ctx)
	var p *Problem
	if errors.As(err, &p) {
		p.Published = true
	}
	return s, err
}

func (e *Engine) settle(ctx context.Context) (Status, error) {
	record, err := readRecord(e.Volume.Data)
	if err != nil {
		return Status{}, err
	}
	// Without backups, there is no place, and so no receipt.
	receipt := &Receipt{}
	if e.Receipts != nil {
		if receipt, err = e.receipt(ctx); err != nil {
			return Status{}, err
		}
	}
	// The operator said that no other instance runs. An older volume that opens
	// now would be a second database in this place. A copy is open in its own
	// place, so it never stops the original.
	if o := receipt.Open; o != nil && !o.Failed && (record == nil || record.ID != o.ID) {
		return Status{}, problem(ReasonConflict, "a restore to a different volume has the ID "+o.ID)
	}
	// This only frees space. A folder that is not ours stays, and has no effect
	// on the database.
	_ = e.Volume.clear()
	if record == nil {
		if receipt.Done != nil {
			return Status{}, problem(ReasonOlder, "that restore has the ID "+receipt.Done.ID)
		}
		return Status{}, nil
	}
	here := e.Receipts != nil && record.Place == e.Receipts.Place().String()
	if record.Kind != Newest {
		if err := e.complete(ctx, record, receipt, here); err != nil {
			return Status{}, err
		}
	}
	adopted := record.Adopted || here && receipt.Adopted == record.Copy
	return Status{Restored: true, Copy: record.Copy, Held: record.Copy != "" && !adopted}, nil
}

// complete writes the result of a request to the receipt. "here" means that the
// receipt is for the place that the database came from.
func (e *Engine) complete(ctx context.Context, record *Record, receipt *Receipt, here bool) error {
	conflict := problem(ReasonConflict, "the record in S3 is about a different one")
	if !here {
		switch {
		case record.Settled:
			// The customer can turn backups off, or change the name, after a restore.
			return nil
		case e.Receipts == nil:
			return problem(ReasonUnsettled, "turn backups on again")
		}
		return conflict
	}
	if d := receipt.Done; d == nil || d.ID != record.ID {
		open := receipt.Open != nil && receipt.Open.Request == record.Request
		switch {
		case open && receipt.Open.ID == record.ID:
		case record.Settled && !open && d == nil:
			// Somebody deleted the receipt. The record on the volume replaces it.
		case d != nil:
			return problem(ReasonOlder, "that restore has the ID "+d.ID)
		default:
			return conflict
		}
		receipt.complete(Done{ID: record.ID, Request: record.Request, SystemID: record.SystemID, Timeline: record.Timeline, Approval: record.Approval, At: e.now()})
		if err := e.save(ctx, record.Approval, receipt); err != nil {
			return err
		}
	} else if record.Settled {
		return nil
	}
	if err := e.Volume.retire(); err != nil {
		return err
	}
	record.Settled = true
	return writeRecord(e.Volume.Data, *record, e.Volume.Own)
}

// Adopt ends the hold of a copy. The customer must name its ID, so that an old
// setting never adopts a new copy. Call it before Postgres runs.
func (e *Engine) Adopt(ctx context.Context, id string) error {
	s, err := e.Settle(ctx)
	if err != nil {
		return err
	}
	if s.Copy == "" || s.Copy != id {
		return problem(ReasonRequest, "this is not the ID of the copy")
	}
	record, err := readRecord(e.Volume.Data)
	if err != nil {
		return err
	}
	if e.Receipts != nil && record.Place == e.Receipts.Place().String() {
		receipt, err := e.receipt(ctx)
		if err != nil {
			return err
		}
		if receipt.Adopted != id {
			receipt.Adopted = id
			if err := e.save(ctx, record.Approval, receipt); err != nil {
				return err
			}
		}
	}
	record.Adopted = true
	return writeRecord(e.Volume.Data, *record, e.Volume.Own)
}

func (e *Engine) receipt(ctx context.Context) (*Receipt, error) {
	content, err := e.Receipts.Read(ctx)
	if ctx.Err() == nil && errors.Is(err, fs.ErrNotExist) {
		return newReceipt(e.Receipts.Place()), nil
	}
	if err = errors.Join(err, ctx.Err()); err != nil {
		return nil, because(ReasonReceipt, "the image cannot read it", err)
	}
	r, err := parseReceipt(content, e.Receipts.Place())
	if err != nil {
		return nil, err
	}
	r.stored = content
	return r, nil
}

// save writes the receipt, and reads it again. S3 has no lock, so a different
// instance can write at the same time.
func (e *Engine) save(ctx context.Context, approval string, r *Receipt) error {
	if err := e.owns(ctx, approval, r); err != nil {
		return err
	}
	content := r.encode()
	err := e.Receipts.Write(ctx, content)
	if err == nil {
		var got []byte
		if got, err = e.Receipts.Read(ctx); err == nil && !bytes.Equal(got, content) {
			err = errOtherWriter
		}
	}
	if err = errors.Join(err, ctx.Err()); err != nil {
		return because(ReasonReceipt, "the image cannot write it", err)
	}
	r.stored = content
	return nil
}

func (e *Engine) owns(ctx context.Context, approval string, r *Receipt) error {
	if e.Owner == nil {
		return problem(ReasonSetup, "")
	}
	if err := errors.Join(e.Owner.Check(ctx, Claim{Approval: approval, Record: r.stored}), ctx.Err()); err != nil {
		return because(ReasonOwner, "", err)
	}
	return nil
}

func (e *Engine) now() time.Time {
	if e.Now == nil {
		return time.Now()
	}
	return e.Now()
}
