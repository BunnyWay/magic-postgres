package restore

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const app = "app-1"

func (w *world) approver() *Engine {
	e := w.engine()
	// The decision of an operator does not depend on the automatic restore.
	e.AutoRestore = false
	return e
}

func (w *world) offer() Approval {
	w.t.Helper()
	a, _, err := w.approver().Offer(w.t.Context(), Request{})
	if err != nil {
		w.t.Fatal(err)
	}
	return a
}

func (w *world) approve(a Approval) (Result, error) {
	return w.approver().Run(w.t.Context(), Request{Approval: &a})
}

func (w *world) hasTicket() bool {
	_, err := os.Lstat(w.volume.ticketPath("json"))
	return !errors.Is(err, fs.ErrNotExist)
}

func TestApprovalText(t *testing.T) {
	a := Approval{App: app, Name: "shop", ID: idA}
	if got, err := ParseApproval(a.String()); err != nil || got != a {
		t.Errorf("%+v %v", got, err)
	}
	for _, text := range []string{"", "true", "on", idA, "shop/" + idA, a.String() + "/x", a.String() + " ", "/shop/" + idA, app + "//" + idA, app + "/shop/", app + "/../" + idA, "secret/shop/x"} {
		if _, err := ParseApproval(text); reasonOf(err) != ReasonApproval || strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// TestApprovalWorksOnce follows one approval from the refusal to the next loss.
func TestApprovalWorksOnce(t *testing.T) {
	w := newWorld(t)
	if _, err := w.approver().Run(t.Context(), Request{}); reasonOf(err) != ReasonNoApproval {
		t.Fatalf("no approval: %v", err)
	}
	w.unchanged("no approval")
	a := w.offer()
	if a.App != app || a.Name != "shop" || w.offer() != a || len(w.objects) > 0 {
		t.Fatalf("%+v, S3 has %v", a, w.objects)
	}
	r, err := w.approve(a)
	if err != nil || r.Plan.Kind != Recovery || !r.Plan.Target.IsZero() || r.Status.Held || w.hasTicket() {
		t.Fatalf("%+v %v, ticket %v", r, err, w.hasTicket())
	}
	if got := w.receipt(); got.Open != nil || got.Done == nil || !got.consumed(Request{Approval: &a}.digest(shop)) {
		t.Fatalf("%+v", got)
	}
	// A restart needs no approval, and changes nothing.
	before := string(w.objects[shop.Receipt()])
	if s, err := w.approver().Settle(t.Context()); err != nil || !s.Restored || string(w.objects[shop.Receipt()]) != before {
		t.Errorf("restart: %+v %v", s, err)
	}

	// The setting is still there after the next loss.
	w.lose()
	automatic := w.approver()
	automatic.AutoRestore = true
	for title, e := range map[string]*Engine{"off": w.approver(), "automatic": automatic} {
		if _, err := e.Run(t.Context(), Request{Approval: &a}); reasonOf(err) != ReasonApprovalEnd || w.exists() {
			t.Errorf("%s: %v", title, err)
		}
	}
	// Also without the record, the new volume does not know the approval.
	kept := maps.Clone(w.objects)
	clear(w.objects)
	if _, err := w.approve(a); reasonOf(err) != ReasonApproval || w.exists() {
		t.Errorf("no record: %v", err)
	}
	w.objects = kept
	b := w.offer()
	if b == a {
		t.Fatal("the same approval")
	}
	if r, err := w.approve(b); err != nil || r.Timeline != 4 || len(w.receipt().Consumed) != 2 {
		t.Errorf("second loss: %+v %v", r, err)
	}
}

// TestApprovalScope has approvals that do not fit. Nothing changes.
func TestApprovalScope(t *testing.T) {
	for title, c := range map[string]struct {
		change func(*world, *Engine, *Request)
		reason Reason
	}{
		"other app":         {func(w *world, e *Engine, r *Request) { e.App = "app-2" }, ReasonApproval},
		"app in the text":   {func(w *world, e *Engine, r *Request) { r.Approval.App = "app-2" }, ReasonApproval},
		"unknown app":       {func(w *world, e *Engine, r *Request) { e.App = "" }, ReasonApproval},
		"other name":        {func(w *world, e *Engine, r *Request) { r.Approval.Name = "stage" }, ReasonApproval},
		"other ID":          {func(w *world, e *Engine, r *Request) { r.Approval.ID = idA }, ReasonApproval},
		"no ID":             {func(w *world, e *Engine, r *Request) { r.Approval.ID = "" }, ReasonApproval},
		"damaged ticket":    {func(w *world, e *Engine, r *Request) { put(t, w.volume.Root, "19/docker.recovery.json") }, ReasonApproval},
		"other database":    {func(w *world, e *Engine, r *Request) { w.own.archive.SystemID = 8 }, ReasonApproval},
		"with a moment":     {func(w *world, e *Engine, r *Request) { r.Source, r.Target = &shop, at(45) }, ReasonApproval},
		"with a source":     {func(w *world, e *Engine, r *Request) { emptyOwn(w); r.Source, r.Target = &stage, at(45) }, ReasonApproval},
		"no owner":          {func(w *world, e *Engine, r *Request) { e.Owner = nil }, ReasonSetup},
		"not the owner":     {func(w *world, e *Engine, r *Request) { w.on["owner"] = fails }, ReasonOwner},
		"S3 fails":          {func(w *world, e *Engine, r *Request) { w.on["own look"] = fails }, ReasonUnreadable},
		"unclear backups":   {func(w *world, e *Engine, r *Request) { w.own.archive = Archive{State: Unclear} }, ReasonDamaged},
		"no backup":         {func(w *world, e *Engine, r *Request) { emptyOwn(w) }, ReasonNoBackup},
		"record not known":  {func(w *world, e *Engine, r *Request) { w.on["receipt read"] = fails }, ReasonReceipt},
		"database appeared": {func(w *world, e *Engine, r *Request) { put(t, w.volume.Data, "PG_VERSION") }, ReasonVolume},
	} {
		w := newWorld(t)
		a := w.offer()
		e, r := w.approver(), Request{Approval: &a}
		c.change(w, e, &r)
		before := tree(t, w.volume.Root)
		if _, err := e.Run(t.Context(), r); reasonOf(err) != c.reason {
			t.Errorf("%s: %v", title, err)
		}
		if got := tree(t, w.volume.Root); !slices.Equal(got, before) || len(w.objects) > 0 {
			t.Errorf("%s: the volume has %v, and S3 has %v", title, got, w.objects)
		}
	}
}

// TestApprovalOfRequest binds an approval to one moment or one source. A change
// of the settings after the approval needs a new one.
func TestApprovalOfRequest(t *testing.T) {
	for title, c := range map[string]struct {
		approved, changed Request
		empty             bool
	}{
		"other moment":       {Request{Target: at(45)}, Request{Target: at(50)}, false},
		"moment removed":     {Request{Target: at(45)}, Request{}, false},
		"moment added":       {Request{}, Request{Target: at(45)}, false},
		"copy, moment added": {Request{Source: &stage}, Request{Source: &stage, Target: at(45)}, true},
	} {
		w := newWorld(t)
		if c.empty {
			emptyOwn(w)
		}
		approved := w.grant(c.approved)
		c.changed.Approval = approved.Approval
		if _, err := w.run(c.changed); reasonOf(err) != ReasonApproval || w.exists() {
			t.Errorf("%s: %v", title, err)
		}
		w.unchanged(title)
		if again := w.grant(c.approved); *again.Approval != *approved.Approval {
			t.Errorf("%s: the same request has a different approval", title)
		}
		if _, err := w.run(approved); err != nil || !w.exists() {
			t.Errorf("%s: the approved request: %v", title, err)
		}
	}
}

// TestApprovalIsStale has a different instance that opened the database after
// the volume issued the ID.
func TestApprovalIsStale(t *testing.T) {
	w := newWorld(t)
	a := w.offer()
	w.own.archive.Files = append(w.own.archive.Files, files(3, 90, 91)...)
	w.own.archive.Histories = append(w.own.archive.Histories, history(3, 95, "1\t0/01E80000\tx\n2\t0/05A80000\tx\n"))
	if _, err := w.approve(a); reasonOf(err) != ReasonApproval {
		t.Errorf("new timeline: %v", err)
	}
	if b := w.offer(); b == a {
		t.Error("the volume offers the old approval again")
	}
}

// TestCopiedApproval has the same settings on a second empty volume.
func TestCopiedApproval(t *testing.T) {
	first, second := newWorld(t), newWorld(t)
	second.objects = first.objects
	a := first.offer()
	if _, err := second.approve(a); reasonOf(err) != ReasonApproval || len(first.objects) > 0 {
		t.Errorf("no ticket: %v, S3 has %v", err, first.objects)
	}
	b := second.offer()
	if _, err := second.approve(a); b == a || reasonOf(err) != ReasonApproval || len(first.objects) > 0 {
		t.Errorf("own ticket: %v, S3 has %v", err, first.objects)
	}
	// Two decisions: the second one finds the open record of the first one.
	first.on["replay"] = func(context.Context) error {
		if _, err := second.approve(b); reasonOf(err) != ReasonConflict || second.exists() {
			t.Errorf("two approvals: %v", err)
		}
		if _, _, err := second.approver().Offer(t.Context(), Request{}); reasonOf(err) != ReasonConflict {
			t.Errorf("offer: %v", err)
		}
		return nil
	}
	if _, err := first.approve(a); err != nil {
		t.Fatal(err)
	}
	// The result of the first one makes the second decision too old.
	if _, err := second.approve(b); err == nil || second.exists() {
		t.Errorf("after the first: %v", err)
	}
}

// TestClonedVolume shows a limit. A clone has the ticket too, so both restores
// run. The record keeps one of them closed, but only because this S3 is fresh.
func TestClonedVolume(t *testing.T) {
	first, second := newWorld(t), newWorld(t)
	second.objects = first.objects
	a := first.offer()
	content, err := first.volume.ticket()
	if err != nil {
		t.Fatal(err)
	}
	if err := second.volume.issue(content); err != nil {
		t.Fatal(err)
	}
	first.on["replay"] = func(context.Context) error {
		if _, err := second.approve(a); err != nil {
			t.Errorf("the clone: %v", err)
		}
		return nil
	}
	_, err = first.approve(a)
	var p *Problem
	if !errors.As(err, &p) || p.Reason != ReasonConflict || !p.Published {
		t.Errorf("%v", err)
	}
	if _, err := first.approver().Settle(t.Context()); reasonOf(err) != ReasonConflict {
		t.Errorf("the next start: %v", err)
	}
}

// TestApprovalCrash ends the program at each call. The same approval continues.
func TestApprovalCrash(t *testing.T) {
	for n := 1; ; n++ {
		w := newWorld(t)
		a := w.offer()
		w.calls, w.crashAt = nil, n
		crashed := func() (crashed bool) {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(crash); !ok {
						panic(r)
					}
					crashed = true
				}
			}()
			if _, err := w.approve(a); err != nil {
				t.Errorf("call %d: %v", n, err)
			}
			return false
		}()
		if !crashed {
			if n < 15 {
				t.Errorf("only %d calls: %v", n, w.calls)
			}
			return
		}
		where := w.calls[n-1]
		w.crashAt = 0
		if w.exists() {
			if _, err := w.approver().Settle(t.Context()); err != nil {
				t.Errorf("%d, %s: %v", n, where, err)
			}
		} else {
			if b := w.offer(); b != a {
				t.Errorf("%d, %s: the volume offers a different approval", n, where)
			}
			if _, err := w.approve(a); err != nil {
				t.Errorf("%d, %s: %v", n, where, err)
			}
		}
		if got := w.receipt(); !w.exists() || got.Open != nil || got.Done == nil || len(got.Consumed) != 1 || w.hasTicket() {
			t.Errorf("%d, %s: %+v, ticket %v", n, where, got, w.hasTicket())
		}
	}
}

// TestApprovalLosesVolume has a crash, and then a new empty volume.
func TestApprovalLosesVolume(t *testing.T) {
	w := newWorld(t)
	a := w.offer()
	ctx, cancel := context.WithCancel(t.Context())
	w.on["replay"] = func(context.Context) error { cancel(); return nil }
	if _, err := w.approver().Run(ctx, Request{Approval: &a}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	w.on = map[string]func(context.Context) error{}
	w.volume = disk(t)
	if _, err := w.approve(a); reasonOf(err) != ReasonApproval {
		t.Errorf("same approval: %v", err)
	}
	if _, _, err := w.approver().Offer(t.Context(), Request{}); reasonOf(err) != ReasonConflict {
		t.Errorf("offer: %v", err)
	}
	// Only a decision about the open attempt continues.
	open := w.receipt().Open.ID
	b, _, err := w.approver().Offer(t.Context(), Request{Discard: open})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.approver().Run(t.Context(), Request{Approval: &b, Discard: open}); err != nil || !w.exists() {
		t.Errorf("discarded: %v", err)
	}
}

// TestApprovalEndsWithFailure needs a new decision after a clear failure,
// because the operator can start the old volume again.
func TestApprovalEndsWithFailure(t *testing.T) {
	w := newWorld(t)
	a := w.offer()
	w.on["replay"] = fails
	if _, err := w.approve(a); reasonOf(err) != ReasonReplay || w.hasTicket() || !w.receipt().Open.Failed {
		t.Fatalf("%v, ticket %v", err, w.hasTicket())
	}
	w.on = map[string]func(context.Context) error{}
	if _, err := w.approve(a); reasonOf(err) != ReasonApprovalEnd {
		t.Errorf("%v", err)
	}
	b := w.offer()
	if _, err := w.approve(b); a == b || err != nil {
		t.Errorf("new approval: %v", err)
	}
}

// TestOldVolumeReturns starts the original volume. Without a recovery, it needs
// no approval.
func TestOldVolumeReturns(t *testing.T) {
	w := newWorld(t)
	old := disk(t)
	database(t, old.Data, replayed)
	start := func() error {
		e := w.approver()
		// The image has no owner today, and an ordinary start needs none.
		e.Volume, e.Owner = old, nil
		_, err := e.Settle(t.Context())
		return err
	}
	if err := start(); err != nil {
		t.Errorf("before: %v", err)
	}
	a := w.offer()
	if err := start(); err != nil {
		t.Errorf("only an offer: %v", err)
	}
	w.on["replay"] = func(context.Context) error {
		if err := start(); reasonOf(err) != ReasonConflict {
			t.Errorf("during: %v", err)
		}
		return errors.New("no")
	}
	if _, err := w.approve(a); reasonOf(err) != ReasonReplay {
		t.Fatal(err)
	}
	if err := start(); err != nil {
		t.Errorf("after a failure: %v", err)
	}
	w.on = map[string]func(context.Context) error{}
	if _, err := w.approve(w.offer()); err != nil {
		t.Fatal(err)
	}
	if err := start(); reasonOf(err) != ReasonConflict {
		t.Errorf("after the recovery: %v", err)
	}
}

func TestOfferRefuses(t *testing.T) {
	for title, c := range map[string]struct {
		change func(*world, *Engine)
		reason Reason
	}{
		"no app":            {func(w *world, e *Engine) { e.App = "" }, ReasonApproval},
		"no receipts":       {func(w *world, e *Engine) { e.Receipts = nil }, ReasonSetup},
		"receipt elsewhere": {func(w *world, e *Engine) { e.Receipts = receipts{w, stage} }, ReasonSetup},
		"no backup":         {func(w *world, e *Engine) { emptyOwn(w) }, ReasonNoBackup},
		"unclear backups":   {func(w *world, e *Engine) { w.own.archive = Archive{State: Unclear} }, ReasonDamaged},
		"no database name":  {func(w *world, e *Engine) { w.own.archive.SystemID = 0 }, ReasonIdentity},
		"S3 fails":          {func(w *world, e *Engine) { w.on["own look"] = fails }, ReasonUnreadable},
		"receipt fails":     {func(w *world, e *Engine) { w.on["receipt read"] = fails }, ReasonReceipt},
	} {
		w := newWorld(t)
		e := w.approver()
		c.change(w, e)
		if a, _, err := e.Offer(t.Context(), Request{}); reasonOf(err) != c.reason || a != (Approval{}) {
			t.Errorf("%s: %+v %v", title, a, err)
		}
		w.unchanged(title)
	}
	w := newWorld(t)
	database(t, w.volume.Data, replayed)
	if _, _, err := w.approver().Offer(t.Context(), Request{}); reasonOf(err) != ReasonVolume || w.hasTicket() {
		t.Errorf("a database: %v", err)
	}
}

// TestOldInstanceStillWrites has an operator who approves, although the old
// instance runs. Its new changes in S3 stop the recovery.
func TestOldInstanceStillWrites(t *testing.T) {
	for title, late := range map[string]func(*Archive){
		"next file":   func(a *Archive) { a.Files = append(a.Files, files(2, 91, 91)...) },
		"after a gap": func(a *Archive) { a.Files = append(a.Files, files(2, 92, 92)...) },
		"new timeline": func(a *Archive) {
			a.Histories = append(a.Histories, history(3, 95, "1\t0/01E80000\tx\n2\t0/05A80000\tx\n"))
		},
	} {
		w := newWorld(t)
		a := w.offer()
		w.on["replay"] = func(context.Context) error { late(&w.own.archive); return nil }
		e := w.approver()
		e.Pause = func(context.Context, time.Duration) error { return nil }
		if _, err := e.Run(t.Context(), Request{Approval: &a}); reasonOf(err) != ReasonMoved || w.exists() || w.hasTicket() {
			t.Errorf("%s: %v, database %v, ticket %v", title, err, w.exists(), w.hasTicket())
		}
	}
}

// TestVerify needs no owner, and changes nothing.
func TestVerify(t *testing.T) {
	w := newWorld(t)
	a := w.offer()
	checker := func() *Engine {
		e := w.approver()
		e.Owner, e.Tool, e.Postgres = nil, nil, nil
		return e
	}
	before := tree(t, w.volume.Root)
	other := a
	other.ID = idA
	for title, c := range map[string]struct {
		approval *Approval
		change   func(*Engine)
		reason   Reason
	}{
		"good":        {&a, func(*Engine) {}, ""},
		"other ID":    {&other, func(*Engine) {}, ReasonApproval},
		"other app":   {&a, func(e *Engine) { e.App = "app-2" }, ReasonApproval},
		"unknown app": {&a, func(e *Engine) { e.App = "" }, ReasonApproval},
		"no approval": {nil, func(*Engine) {}, ReasonNoApproval},
		"no receipts": {&a, func(e *Engine) { e.Receipts = nil }, ReasonSetup},
	} {
		e := checker()
		c.change(e)
		if err := e.Verify(t.Context(), Request{Approval: c.approval}); reasonOf(err) != c.reason {
			t.Errorf("%s: %v", title, err)
		}
	}
	// A good answer permits nothing.
	if _, err := checker().Run(t.Context(), Request{Approval: &a}); reasonOf(err) != ReasonSetup {
		t.Errorf("run without an owner: %v", err)
	}
	if got := tree(t, w.volume.Root); !slices.Equal(got, before) || len(w.objects) > 0 {
		t.Errorf("the volume has %v, and S3 has %v", got, w.objects)
	}
	if _, err := w.approve(a); err != nil {
		t.Fatal(err)
	}
	w.lose()
	if err := checker().Verify(t.Context(), Request{Approval: &a}); reasonOf(err) != ReasonApprovalEnd {
		t.Errorf("used: %v", err)
	}
}
