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
	o, err := w.approver().Offer(w.t.Context(), Request{})
	if err != nil {
		w.t.Fatal(err)
	}
	return o.Approval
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
// run. The owner keeps one of them closed, but only because this S3 is fresh.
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
	if !errors.As(err, &p) || p.Reason != ReasonOwner || first.exists() {
		t.Errorf("%v", err)
	}
	if _, err := first.approve(a); reasonOf(err) != ReasonApprovalEnd || first.exists() {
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

// TestApprovalLosesVolume has a crash, and then a new empty volume. Only a new
// approval gives the open attempt up, and the first volume can never continue.
func TestApprovalLosesVolume(t *testing.T) {
	for title, request := range map[string]Request{"newest": {}, "moment": {Source: &shop, Target: at(45)}} {
		w := newWorld(t)
		first := w.grant(request)
		ctx, cancel := context.WithCancel(t.Context())
		w.on["replay"] = func(context.Context) error { cancel(); return nil }
		if _, err := w.engine().Run(ctx, first); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		w.on = map[string]func(context.Context) error{}
		lost, open := w.volume, w.receipt().Open
		w.volume = disk(t)
		if _, err := w.run(first); reasonOf(err) != ReasonApproval || w.exists() {
			t.Errorf("%s, same approval: %v", title, err)
		}
		if _, err := w.run(w.grant(request)); err != nil {
			t.Errorf("%s, new approval: %v", title, err)
		}
		if !w.exists() || w.plan.GivesUp != open.ID || !w.receipt().givenUp(first.Approval.digest(shop)) {
			t.Errorf("%s: gives up %q, want %s, %+v", title, w.plan.GivesUp, open.ID, w.receipt())
		}
		// The first volume returns, with its approval still in the settings.
		w.volume = lost
		if _, err := w.run(first); reasonOf(err) != ReasonApprovalEnd || w.exists() {
			t.Errorf("%s, the first volume: %v", title, err)
		}
	}
}

// TestOfferGivesUp has an open attempt on a different volume. The operator sees
// it, and the approval is only for this attempt.
func TestOfferGivesUp(t *testing.T) {
	first, second := newWorld(t), newWorld(t)
	second.objects = first.objects
	a := first.offer()
	first.on["replay"] = func(context.Context) error {
		o, err := second.approver().Offer(t.Context(), Request{})
		if err != nil || o.GivesUp == nil || o.GivesUp.ID != first.receipt().Open.ID {
			t.Fatalf("%+v %v", o, err)
		}
		if again, err := second.approver().Offer(t.Context(), Request{}); err != nil || again.Approval != o.Approval || again.GivesUp == nil {
			t.Errorf("again: %+v %v", again, err)
		}
		// A crash of the second one: its approval continues, and is still for
		// the same attempt.
		ctx, cancel := context.WithCancel(t.Context())
		second.on["replay"] = func(context.Context) error { cancel(); return nil }
		if _, err := second.approver().Run(ctx, Request{Approval: &o.Approval}); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
		if again, err := second.approver().Offer(t.Context(), Request{}); err != nil || again.Approval != o.Approval || again.GivesUp != nil {
			t.Errorf("after the crash: %+v %v", again, err)
		}
		// A clear failure ends the second one, and the first one stays given up.
		second.on["replay"] = fails
		if _, err := second.approve(o.Approval); reasonOf(err) != ReasonReplay || !second.receipt().Open.Failed {
			t.Errorf("the failure: %v", err)
		}
		return nil
	}
	// The first one still runs. It finds the change before it opens a database.
	if _, err := first.approve(a); reasonOf(err) != ReasonOwner || first.exists() {
		t.Errorf("the first one: %v", err)
	}
	first.on = map[string]func(context.Context) error{}
	if _, err := first.approve(a); reasonOf(err) != ReasonApprovalEnd || first.exists() {
		t.Errorf("the first one again: %v", err)
	}
}

// TestApprovedOwner has each case where the owner of the image must not agree.
func TestApprovedOwner(t *testing.T) {
	digest := Approval{App: app, Name: "shop", ID: idA}.digest(shop)
	content := newReceipt(shop).encode()
	for title, c := range map[string]struct {
		claim  Claim
		stored []byte
		change func(*world)
		reason Reason
	}{
		"the same":      {Claim{digest, content}, content, nil, ""},
		"no record":     {Claim{digest, nil}, nil, nil, ""},
		"no approval":   {Claim{"", content}, content, nil, ReasonNoApproval},
		"other content": {Claim{digest, content}, []byte("{}"), nil, ReasonOwner},
		"new record":    {Claim{digest, nil}, content, nil, ReasonOwner},
		"record gone":   {Claim{digest, content}, nil, nil, ReasonOwner},
		"S3 fails":      {Claim{digest, content}, content, func(w *world) { w.on["receipt read"] = fails }, ReasonReceipt},
	} {
		w := newWorld(t)
		if c.stored != nil {
			w.objects[shop.Receipt()] = c.stored
		}
		if c.change != nil {
			c.change(w)
		}
		if err := (Approved{receipts{w, shop}}).Check(t.Context(), c.claim); reasonOf(err) != c.reason {
			t.Errorf("%s: %v", title, err)
		}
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

// TestOldVolumeReturns starts the original volume. It refuses while a restore of
// its app is open, and after the end of it. Without a restore, it needs no
// approval.
func TestOldVolumeReturns(t *testing.T) {
	for title, request := range map[string]Request{"newest": {}, "moment": {Target: at(45)}} {
		w := newWorld(t)
		old := disk(t)
		database(t, old.Data, replayed)
		start := func(when string, want Reason) {
			t.Helper()
			e := w.approver()
			// An ordinary start needs no owner.
			e.Volume, e.Owner = old, nil
			if _, err := e.Settle(t.Context()); reasonOf(err) != want {
				t.Errorf("%s, %s: %v", title, when, err)
			}
		}
		interrupt := func(r Request) {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			w.on["replay"] = func(context.Context) error {
				start("during", ReasonConflict)
				cancel()
				return nil
			}
			if _, err := w.engine().Run(ctx, r); !errors.Is(err, context.Canceled) {
				t.Fatalf("%s: %v", title, err)
			}
			start("interrupted", ReasonConflict)
		}
		fail := func(r Request) {
			t.Helper()
			w.on["replay"] = func(context.Context) error {
				start("during", ReasonConflict)
				return errors.New("no")
			}
			if _, err := w.run(r); reasonOf(err) != ReasonReplay {
				t.Fatalf("%s: %v", title, err)
			}
			start("after a failure", "")
		}
		start("before", "")
		r := w.grant(request)
		start("only an offer", "")
		interrupt(r)
		// The same volume continues, and fails.
		fail(r)
		// The volume of the next one is lost, and a new approval gives it up.
		interrupt(w.grant(request))
		w.volume = disk(t)
		r = w.grant(request)
		start("only an offer to give it up", ReasonConflict)
		fail(r)

		w.on = map[string]func(context.Context) error{}
		if _, err := w.run(w.grant(request)); err != nil {
			t.Fatalf("%s: %v", title, err)
		}
		start("after the restore", ReasonConflict)
		if s, err := w.engine().Settle(t.Context()); err != nil || !s.Restored {
			t.Errorf("%s, the restored volume: %+v %v", title, s, err)
		}
	}
}

// TestOriginalOfCopy starts the original during a copy, and after a stop of it.
func TestOriginalOfCopy(t *testing.T) {
	w := newWorld(t)
	emptyOwn(w)
	original := disk(t)
	database(t, original.Data, replayed)
	start := func(when string) {
		t.Helper()
		e := w.approver()
		e.Volume, e.Owner, e.Own, e.Receipts = original, nil, w.source, receipts{w, stage}
		if _, err := e.Settle(t.Context()); err != nil {
			t.Errorf("%s: %v", when, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	w.on["replay"] = func(context.Context) error { start("during"); cancel(); return nil }
	request := w.grant(Request{Source: &stage})
	if _, err := w.engine().Run(ctx, request); !errors.Is(err, context.Canceled) || w.receipt().Open == nil {
		t.Fatal(err)
	}
	start("interrupted")
	w.on = map[string]func(context.Context) error{}
	if _, err := w.run(request); err != nil {
		t.Fatal(err)
	}
	start("after the copy")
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
		if o, err := e.Offer(t.Context(), Request{}); reasonOf(err) != c.reason || o != (Offer{}) {
			t.Errorf("%s: %+v %v", title, o, err)
		}
		w.unchanged(title)
	}
	w := newWorld(t)
	database(t, w.volume.Data, replayed)
	if _, err := w.approver().Offer(t.Context(), Request{}); reasonOf(err) != ReasonVolume || w.hasTicket() {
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
