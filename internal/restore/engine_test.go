package restore

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// world has everything outside the engine. It counts each call, and can end
// the program at any of them.
type world struct {
	t      *testing.T
	volume Volume
	own    *repository
	source *repository
	// objects is what S3 has besides the backups.
	objects map[string][]byte
	calls   []string
	// crashAt is the number of the call that ends the program.
	crashAt int
	// on runs before a call. An error is the result of the call.
	on map[string]func(ctx context.Context) error
	// change edits the evidence.
	change func(*Evidence)
	plan   Plan
	free   int64
}

type crash struct{}

func (w *world) call(ctx context.Context, name string) error {
	w.calls = append(w.calls, name)
	if len(w.calls) == w.crashAt {
		panic(crash{})
	}
	if do := w.on[name]; do != nil {
		return do(ctx)
	}
	return nil
}

type repository struct {
	w        *world
	name     string
	place    Place
	archive  Archive
	contents Contents
	// inherited is the record inside the backup.
	inherited string
}

func (r *repository) Place() Place { return r.place }
func (r *repository) Look(ctx context.Context) (Archive, error) {
	return r.archive, r.w.call(ctx, r.name+" look")
}
func (r *repository) Describe(ctx context.Context, label string) (Contents, error) {
	c := r.contents
	if c.Label == "" {
		c.Label = label
	}
	return c, r.w.call(ctx, r.name+" describe")
}

type receipts struct {
	w     *world
	place Place
}

func (r receipts) Place() Place { return r.place }
func (r receipts) Read(ctx context.Context) ([]byte, error) {
	if err := r.w.call(ctx, "receipt read"); err != nil {
		return nil, err
	}
	content, ok := r.w.objects[r.place.Receipt()]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return content, nil
}
func (r receipts) Write(ctx context.Context, content []byte) error {
	if err := r.w.call(ctx, "receipt write"); err != nil {
		return err
	}
	r.w.objects[r.place.Receipt()] = content
	// The write arrives, but the program does not learn it.
	return r.w.call(ctx, "receipt written")
}

// owner is the owner of the image, and each test can make it fail.
type owner struct{ w *world }

func (o owner) Check(ctx context.Context, c Claim) error {
	if err := o.w.call(ctx, "owner"); err != nil {
		return err
	}
	return Approved{receipts{o.w, shop}}.Check(ctx, c)
}

type tool struct{ w *world }

func (f tool) Restore(ctx context.Context, p Plan, folder string, report func(done, total int64)) error {
	f.w.plan = p
	if entries, err := os.ReadDir(folder); err != nil || len(entries) > 0 {
		f.w.t.Errorf("the tool gets a folder that is not empty: %v %v", entries, err)
	}
	put(f.w.t, folder, "base/1/1")
	report(1, 2)
	if err := f.w.call(ctx, "tool"); err != nil {
		return err
	}
	database(f.w.t, folder, restored)
	from := f.w.own
	if p.Kind == Copy {
		from = f.w.source
	}
	if from.inherited != "" {
		if err := os.WriteFile(filepath.Join(folder, recordFile), []byte(from.inherited), 0o600); err != nil {
			f.w.t.Fatal(err)
		}
	}
	report(2, 2)
	return f.w.call(ctx, "tool ended")
}

type postgres struct{ w *world }

func (f postgres) Replay(ctx context.Context, p Plan, folder string, report func(done, total int64)) (Evidence, error) {
	if err := f.w.call(ctx, "replay"); err != nil {
		return Evidence{}, err
	}
	for _, name := range []string{"backup_label", "recovery.signal"} {
		if err := os.Remove(filepath.Join(folder, name)); err != nil {
			f.w.t.Fatal(err)
		}
	}
	e := proof(p)
	history := strings.Replace(segment{timeline: e.Timeline}.String(), "0000000000000000", ".history", 1)
	database(f.w.t, folder, append([]string{"pg_wal/" + history, "pg_wal/archive_status/" + history + ".ready"}, replayed[:4]...))
	if f.w.change != nil {
		f.w.change(&e)
	}
	return e, f.w.call(ctx, "replay ended")
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, volume: disk(t), objects: map[string][]byte{}, on: map[string]func(context.Context) error{}, free: 1 << 40}
	contents := Contents{Size: 100 << 20}
	w.own = &repository{w: w, name: "own", place: shop, archive: returned(), contents: contents}
	w.source = &repository{w: w, name: "source", place: stage, archive: simple(), contents: contents}
	return w
}

func (w *world) engine() *Engine {
	return &Engine{Volume: w.volume, Major: "19", App: app, AutoRestore: true, Own: w.own, Source: w.source,
		Receipts: receipts{w, shop}, Owner: owner{w}, Tool: tool{w}, Postgres: postgres{w},
		Now: func() time.Time { return at(200) }, Free: func(string) (int64, error) { return w.free, nil }}
}

// lose is the loss of the volume. The backups then have the timeline of the
// last restore.
func (w *world) lose() {
	w.t.Helper()
	record, err := readRecord(w.volume.Data)
	if err != nil || record == nil {
		w.t.Fatal(record, err)
	}
	content, _ := os.ReadFile(filepath.Join(w.volume.Data, recordFile))
	w.own.inherited = string(content)
	w.volume = disk(w.t)
	n := uint64(100)
	a := simple()
	a.Files, a.Backups = files(record.Timeline, n, n+20), []Backup{saved("20261224-134000F", record.Timeline, n)}
	a.Histories = []History{history(record.Timeline, 95, "1\t0/06400000\tx\n")}
	w.own.archive = a
}

func (w *world) receipt() *Receipt {
	w.t.Helper()
	content, ok := w.objects[shop.Receipt()]
	if !ok {
		return newReceipt(shop)
	}
	return receiptOf(w.t, content)
}

func (w *world) exists() bool {
	_, err := os.Stat(filepath.Join(w.volume.Data, "PG_VERSION"))
	return err == nil
}

func (w *world) run(r Request) (Result, error) { return w.engine().Run(w.t.Context(), r) }

// offered asks the volume for an approval of a request, as an operator does. It
// does not count the calls, and has no failure.
func (w *world) offered(r Request) (Request, error) {
	on, calls, crashAt := w.on, w.calls, w.crashAt
	w.on, w.calls, w.crashAt = nil, nil, 0
	o, err := w.engine().Offer(w.t.Context(), r)
	w.on, w.calls, w.crashAt = on, calls, crashAt
	r.Approval = &o.Approval
	return r, err
}

// grant adds the approval of an operator to a request.
func (w *world) grant(r Request) Request {
	w.t.Helper()
	r, err := w.offered(r)
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

// force also has an approval if the volume offers none. Its ID is correct, and
// its facts are not.
func (w *world) force(r Request) Request {
	w.t.Helper()
	granted, err := w.offered(r)
	if err == nil {
		return granted
	}
	if err := w.volume.issue(ticket{Version: formatVersion, ID: idA, App: app, Place: shop.String()}); err != nil {
		w.t.Fatal(err)
	}
	r.Approval = &Approval{App: app, Name: shop.Name, ID: idA}
	return r
}

// files lists the volume without the ticket.
func (w *world) files() []string {
	w.t.Helper()
	got := tree(w.t, w.volume.Root)
	if w.hasTicket() && len(got) == 2 {
		return nil
	}
	return got
}

// unchanged fails if the restore wrote anything. An offer writes the ticket.
func (w *world) unchanged(title string) {
	w.t.Helper()
	if got := w.files(); len(got) > 0 || len(w.objects) > 0 {
		w.t.Errorf("%s: the volume has %v, and S3 has %v", title, got, w.objects)
	}
}

// TestRunNeedsApproval has a good owner and good backups. Neither they nor
// AUTO_RESTORE replace the decision of an operator.
func TestRunNeedsApproval(t *testing.T) {
	for title, c := range map[string]struct {
		request Request
		empty   bool
	}{
		"newest":           {Request{}, false},
		"newest, own name": {Request{Source: &shop}, false},
		"moment":           {Request{Source: &shop, Target: at(45)}, false},
		"copy":             {Request{Source: &stage}, true},
		"copy, moment":     {Request{Source: &stage, Target: at(45)}, true},
	} {
		w := newWorld(t)
		if c.empty {
			emptyOwn(w)
		}
		if _, err := w.run(c.request); reasonOf(err) != ReasonNoApproval || w.exists() {
			t.Errorf("%s: %v", title, err)
		}
		if slices.Contains(w.calls, "tool") || slices.Contains(w.calls, "receipt write") || w.hasTicket() {
			t.Errorf("%s: the restore began: %v", title, w.calls)
		}
		w.unchanged(title)
		// The same request with an approval works, so nothing else stopped it.
		if _, err := w.run(w.grant(c.request)); err != nil || !w.exists() {
			t.Errorf("%s, approved: %v", title, err)
		}
	}
}

func TestRunNewest(t *testing.T) {
	w := newWorld(t)
	request := w.grant(Request{})
	var progress []Progress
	e := w.engine()
	e.Report = func(p Progress) { progress = append(progress, p) }
	r, err := e.Run(t.Context(), request)
	if err != nil || !w.exists() {
		t.Fatal(r, err)
	}
	if p := r.Plan; p != w.plan || p.Kind != Recovery || p.Own != shop || p.Source != shop || p.Backup != "20261224-131000F" || p.Size != 100<<20 || r.Timeline != 3 || r.Consumed {
		t.Errorf("%+v", r)
	}
	if s := r.Status; !s.Restored || s.Held || s.Copy != "" {
		t.Errorf("%+v", s)
	}
	if got := w.receipt(); got.Open != nil || got.Done == nil || len(got.Consumed) != 1 {
		t.Errorf("%+v", got)
	}
	if got := tree(t, filepath.Dir(w.volume.Data)); got[0] != "docker" || slices.Contains(got, "docker.restoring") {
		t.Errorf("%v", got)
	}
	if len(progress) < 2 || progress[0].Phase != Download || progress[len(progress)-1].Phase != Replay {
		t.Errorf("%+v", progress)
	}
	// The database is there now, so nothing can replace it.
	if _, err := w.run(request); reasonOf(err) != ReasonVolume || !w.exists() {
		t.Errorf("%v", err)
	}
	if s, err := w.engine().Settle(t.Context()); err != nil || !s.Restored || s.Held {
		t.Errorf("%+v %v", s, err)
	}
}

// TestMomentWorksOnce follows the promise of the plan: a later volume loss
// restores the newest data, and not the old moment.
func TestMomentWorksOnce(t *testing.T) {
	w := newWorld(t)
	request := Request{Target: at(45)}
	first := w.grant(request)
	r, err := w.run(first)
	if err != nil || r.Plan.Kind != Moment || r.Plan.Timeline != 1 || r.Timeline != 3 {
		t.Fatalf("%+v %v", r, err)
	}
	if got := w.receipt(); got.Open != nil || got.Done.Timeline != 3 || !got.consumed(request.digest(shop)) || !got.consumed(first.Approval.digest(shop)) {
		t.Fatalf("%+v", got)
	}
	w.lose()
	// Both settings are still there. The approval is not for this loss.
	if _, err := w.run(first); reasonOf(err) != ReasonApprovalEnd || w.exists() {
		t.Errorf("the used approval: %v", err)
	}
	if _, err := w.run(request); reasonOf(err) != ReasonNoApproval || w.exists() {
		t.Errorf("no approval: %v", err)
	}
	// The operator must know that the moment does not run again.
	if o, err := w.engine().Offer(t.Context(), request); err != nil || !o.Consumed {
		t.Errorf("the offer: %+v, %v", o, err)
	}
	r, err = w.run(w.grant(request))
	if err != nil || r.Plan.Kind != Recovery || !r.Consumed || !r.Plan.Target.IsZero() || r.Timeline != 4 {
		t.Fatalf("%+v %v", r, err)
	}
	// Only a different intent runs it again.
	w.lose()
	w.own.archive = returned()
	w.own.archive.Files = append(w.own.archive.Files, files(4, 90, 91)...)
	w.own.archive.Histories = append(w.own.archive.Histories, history(4, 95, "1\t0/01E80000\tx\n2\t0/05A80000\tx\n"))
	request.Intent = "again"
	if r, err = w.run(w.grant(request)); err != nil || r.Plan.Kind != Moment || r.Consumed {
		t.Errorf("%+v %v", r, err)
	}
	// Two moments, and three approvals.
	if got := w.receipt(); len(got.Consumed) != 5 {
		t.Errorf("%+v", got)
	}
}

func TestCopyStaysHeld(t *testing.T) {
	w := newWorld(t)
	w.own.archive = Archive{State: Empty}
	request := Request{Source: &stage, Target: at(45)}
	r, err := w.run(w.grant(request))
	if err != nil || r.Plan.Kind != Copy || r.Plan.Source != stage || r.Plan.Own != shop || !r.Status.Held || r.Status.Copy != r.Plan.Attempt {
		t.Fatalf("%+v %v", r, err)
	}
	id := r.Status.Copy
	// Nothing goes to the source.
	if _, ok := w.objects[stage.Receipt()]; ok || len(w.objects) != 1 {
		t.Errorf("S3 has %v", w.objects)
	}
	// A volume loss does not adopt it.
	w.lose()
	r, err = w.run(w.grant(request))
	if err != nil || r.Plan.Kind != Recovery || !r.Status.Held || r.Status.Copy != id {
		t.Fatalf("%+v %v", r, err)
	}
	// Backups off: the volume alone keeps the state.
	alone := w.engine()
	alone.Receipts = nil
	if s, err := alone.Settle(t.Context()); err != nil || !s.Held {
		t.Errorf("%+v %v", s, err)
	}
	for _, wrong := range []string{"", idB} {
		if err := w.engine().Adopt(t.Context(), wrong); reasonOf(err) != ReasonRequest {
			t.Errorf("adopt %q: %v", wrong, err)
		}
	}
	w.on["owner"] = func(context.Context) error { return errors.New("no") }
	if err := w.engine().Adopt(t.Context(), id); reasonOf(err) != ReasonOwner {
		t.Errorf("%v", err)
	}
	if s, err := w.engine().Settle(t.Context()); err != nil || !s.Held {
		t.Errorf("%+v %v", s, err)
	}
	w.on = nil
	if err := w.engine().Adopt(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if s, err := alone.Settle(t.Context()); err != nil || s.Held {
		t.Errorf("%+v %v", s, err)
	}
	// Older backups do not know the decision, but the receipt does.
	inherited := w.own.inherited
	w.lose()
	w.own.inherited = inherited
	if r, err = w.run(w.grant(request)); err != nil || r.Status.Held || r.Status.Copy != id {
		t.Errorf("%+v %v", r, err)
	}
	// The new volume knows it too.
	alone = w.engine()
	alone.Receipts = nil
	if s, err := alone.Settle(t.Context()); err != nil || s.Held {
		t.Errorf("%+v %v", s, err)
	}
	// The receipt is enough, if a crash stopped Adopt before the last step.
	record, err := readRecord(w.volume.Data)
	if err != nil {
		t.Fatal(err)
	}
	record.Adopted = false
	if err := writeRecord(w.volume.Data, *record, w.volume.Own); err != nil {
		t.Fatal(err)
	}
	if s, err := w.engine().Settle(t.Context()); err != nil || s.Held {
		t.Errorf("%+v %v", s, err)
	}
}

// TestDamagedRecordHolds shows that a database with an unclear past keeps its
// jobs off.
func TestDamagedRecordHolds(t *testing.T) {
	w := newWorld(t)
	w.own.inherited = "{"
	if r, err := w.run(w.grant(Request{})); err != nil || !r.Status.Held || r.Status.Copy != r.Plan.Attempt {
		t.Errorf("%+v %v", r, err)
	}
	// A copy of a copy is a new copy.
	w = newWorld(t)
	w.own.archive = Archive{State: Empty}
	w.source.inherited = string(encode(Record{Version: 1, ID: idA, Kind: Newest, Place: stage.String(), SystemID: 7, Timeline: 2, Settled: true, Copy: idA, Adopted: true}))
	if r, err := w.run(w.grant(Request{Source: &stage})); err != nil || !r.Status.Held || r.Status.Copy != r.Plan.Attempt {
		t.Errorf("%+v %v", r, err)
	}
}

// TestRunRefuses has each refusal that comes before the first change.
func TestRunRefuses(t *testing.T) {
	copied := Request{Source: &stage}
	moment := Request{Target: at(45)}
	for title, c := range map[string]struct {
		request Request
		change  func(*world, *Engine)
		reason  Reason
	}{
		"no owner":             {Request{}, func(w *world, e *Engine) { e.Owner = nil }, ReasonSetup},
		"no receipts":          {Request{}, func(w *world, e *Engine) { e.Receipts = nil }, ReasonSetup},
		"no tool":              {Request{}, func(w *world, e *Engine) { e.Tool = nil }, ReasonSetup},
		"no Postgres":          {Request{}, func(w *world, e *Engine) { e.Postgres = nil }, ReasonSetup},
		"no own place":         {Request{}, func(w *world, e *Engine) { e.Own = nil }, ReasonSetup},
		"receipt elsewhere":    {Request{}, func(w *world, e *Engine) { e.Receipts = receipts{w, stage} }, ReasonSetup},
		"no source":            {copied, func(w *world, e *Engine) { e.Source = nil }, ReasonSetup},
		"other source":         {copied, func(w *world, e *Engine) { w.source.place.Name = "x" }, ReasonSetup},
		"not the owner":        {Request{}, func(w *world, e *Engine) { w.on["owner"] = fails }, ReasonOwner},
		"S3 fails":             {Request{}, func(w *world, e *Engine) { w.on["own look"] = fails }, ReasonUnreadable},
		"source fails":         {copied, func(w *world, e *Engine) { emptyOwn(w); w.on["source look"] = fails }, ReasonUnreadable},
		"receipt fails":        {Request{}, func(w *world, e *Engine) { w.on["receipt read"] = fails }, ReasonReceipt},
		"no backup":            {Request{}, func(w *world, e *Engine) { emptyOwn(w) }, ReasonNoBackup},
		"copy to a used place": {copied, func(w *world, e *Engine) {}, ReasonUsedPlace},
		"copy, own not clear":  {copied, func(w *world, e *Engine) { w.own.archive = Archive{State: Unclear} }, ReasonUsedPlace},
		"copy, own not known":  {copied, func(w *world, e *Engine) { w.own.archive = Archive{} }, ReasonUnreadable},
		"tablespaces":          {Request{}, func(w *world, e *Engine) { w.own.contents.Tablespaces = 1 }, ReasonTablespace},
		"other link":           {Request{}, func(w *world, e *Engine) { w.own.contents.Links = []string{"log", "pg_wal"} }, ReasonLinks},
		"details fail":         {Request{}, func(w *world, e *Engine) { w.on["own describe"] = fails }, ReasonUnreadable},
		"other details":        {Request{}, func(w *world, e *Engine) { w.own.contents.Label = "x" }, ReasonDamaged},
		"no size":              {Request{}, func(w *world, e *Engine) { w.own.contents.Size = 0 }, ReasonDamaged},
		"small volume":         {Request{}, func(w *world, e *Engine) { w.free = 110 << 20 }, ReasonSpace},
		"unknown volume":       {Request{}, func(w *world, e *Engine) { e.Free = func(string) (int64, error) { return 1 << 40, errors.New("x") } }, ReasonVolume},
		"expected other":       {Request{SystemID: 8}, func(w *world, e *Engine) {}, ReasonIdentity},
		"copy, expected other": {Request{Source: &stage, SystemID: 8}, func(w *world, e *Engine) { emptyOwn(w) }, ReasonIdentity},
		"too old":              {Request{Target: at(1)}, func(w *world, e *Engine) {}, ReasonTooOld},

		// Without the automatic restore, a request must name both.
		"off, moment only":   {moment, func(w *world, e *Engine) { e.AutoRestore = false }, ReasonAutoOff},
		"off, copy, newest":  {copied, func(w *world, e *Engine) { e.AutoRestore = false; emptyOwn(w) }, ReasonAutoOff},
		"off, request wrong": {Request{Source: &stage, Target: at(300)}, func(w *world, e *Engine) { e.AutoRestore = false }, ReasonFuture},
	} {
		w := newWorld(t)
		request := w.force(c.request)
		e := w.engine()
		c.change(w, e)
		if r, err := e.Run(t.Context(), request); reasonOf(err) != c.reason {
			t.Errorf("%s: %+v %v", title, r, err)
		}
		w.unchanged(title)
	}
}

func fails(context.Context) error { return errors.New("s3: key=secret") }

func emptyOwn(w *world) { w.own.archive = Archive{State: Empty} }

func TestExplicitRequestWithoutAutoRestore(t *testing.T) {
	for title, request := range map[string]Request{
		"own": {Source: &shop, Target: at(45)}, "copy": {Source: &stage, Target: at(45)},
	} {
		w := newWorld(t)
		if request.Source == &stage {
			emptyOwn(w)
		}
		approved := w.grant(request)
		e := w.engine()
		e.AutoRestore = false
		if _, err := e.Run(t.Context(), approved); err != nil || !w.exists() {
			t.Errorf("%s: %v", title, err)
			continue
		}
		// It works one time, and the newest data needs a new approval.
		w.lose()
		e = w.engine()
		e.AutoRestore = false
		if _, err := e.Run(t.Context(), approved); reasonOf(err) != ReasonApprovalEnd || w.exists() {
			t.Errorf("%s, used: %v", title, err)
		}
		if _, err := e.Run(t.Context(), w.grant(request)); err != nil || !w.exists() {
			t.Errorf("%s, new approval: %v", title, err)
		}
	}
}

// TestRunFails has the failures after the first change. No database appears,
// and a different request can follow.
func TestRunFails(t *testing.T) {
	for title, c := range map[string]struct {
		change func(*world)
		reason Reason
	}{
		"tool":           {func(w *world) { w.on["tool"] = fails }, ReasonTool},
		"tool, at end":   {func(w *world) { w.on["tool ended"] = fails }, ReasonTool},
		"replay":         {func(w *world) { w.on["replay"] = fails }, ReasonReplay},
		"replay, at end": {func(w *world) { w.on["replay ended"] = fails }, ReasonReplay},
		"no evidence":    {func(w *world) { w.change = func(e *Evidence) { *e = Evidence{} } }, ReasonEvidence},
		"not reached":    {func(w *world) { w.change = func(e *Evidence) { e.StoppedBefore = time.Time{} } }, ReasonEvidence},
		"files are wrong": {func(w *world) {
			w.on["replay ended"] = func(context.Context) error { put(t, w.volume.staging("data"), "postmaster.pid"); return nil }
		}, ReasonEvidence},
		"tool did nothing": {func(w *world) {
			w.on["tool ended"] = func(context.Context) error { return os.Remove(w.volume.staging("data/recovery.signal")) }
		}, ReasonTool},
		"owner is gone": {func(w *world) {
			w.on["replay ended"] = func(context.Context) error { w.on["owner"] = fails; return nil }
		}, ReasonOwner},
		"other database appears": {func(w *world) {
			w.on["replay ended"] = func(context.Context) error { put(t, w.volume.Data, "note"); return nil }
		}, ReasonVolume},
	} {
		w := newWorld(t)
		request := w.grant(Request{Target: at(45)})
		c.change(w)
		_, err := w.run(request)
		if reasonOf(err) != c.reason || w.exists() {
			t.Errorf("%s: %v, exists %v", title, err, w.exists())
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the error has the text of a tool: %v", title, err)
		}
		got := w.receipt()
		// Without the ownership, nobody may write.
		if got.Open == nil || got.Open.Failed != (title != "owner is gone") || got.Done != nil {
			t.Errorf("%s: %+v", title, got)
		}
		if title == "other database appears" || title == "owner is gone" {
			continue
		}
		w.on, w.change = map[string]func(context.Context) error{}, nil
		if _, err := w.run(request); reasonOf(err) != ReasonApprovalEnd || w.exists() {
			t.Errorf("%s: the approval after a failure: %v", title, err)
		}
		if r, err := w.run(w.grant(Request{})); err != nil || r.Plan.Kind != Recovery || !w.exists() {
			t.Errorf("%s: the newest data after it: %+v %v", title, r, err)
		}
	}
}

// TestCancel ends the context at each call.
func TestCancel(t *testing.T) {
	for _, step := range []string{"owner", "own look", "own describe", "receipt read", "receipt write", "tool", "tool ended", "replay", "replay ended"} {
		for name, answer := range map[string]error{"reports it": context.Canceled, "says nothing": nil} {
			w := newWorld(t)
			request := w.grant(Request{Target: at(45)})
			ctx, cancel := context.WithCancel(t.Context())
			w.on[step] = func(context.Context) error { cancel(); return answer }
			_, err := w.engine().Run(ctx, request)
			if !errors.Is(err, context.Canceled) || w.exists() {
				t.Errorf("%s, %s: %v", step, name, err)
			}
			if step == "tool ended" && slices.Contains(w.calls, "replay") {
				t.Errorf("%s: Postgres starts after the stop", name)
			}
			// A stop is not a failure, so the same request continues.
			if got := w.receipt(); got.Open != nil && got.Open.Failed {
				t.Errorf("%s, %s: %+v", step, name, got.Open)
			}
			w.on = nil
			if _, err := w.run(request); err != nil || !w.exists() {
				t.Errorf("%s, %s: the next start: %v", step, name, err)
			}
		}
	}
}

// TestCrash ends the program at each call. The next start must complete the
// same request exactly one time, and never show a half database.
func TestCrash(t *testing.T) {
	for n := 1; ; n++ {
		w := newWorld(t)
		request := w.grant(Request{Target: at(45)})
		w.crashAt = n
		crashed := func() (crashed bool) {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(crash); !ok {
						panic(r)
					}
					crashed = true
				}
			}()
			_, err := w.run(request)
			if err != nil {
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
			if s, err := w.engine().Settle(t.Context()); err != nil || !s.Restored || s.Held {
				t.Errorf("%d, %s: %+v %v", n, where, s, err)
			}
		} else if r, err := w.run(request); err != nil || r.Plan.Kind != Moment {
			t.Errorf("%d, %s: %+v %v", n, where, r, err)
		}
		if got := w.receipt(); !w.exists() || got.Open != nil || got.Done == nil || len(got.Consumed) != 2 || w.hasTicket() {
			t.Errorf("%d, %s: %+v", n, where, got)
		}
		if _, err := os.Stat(w.volume.staging("")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%d, %s: the rest of the restore stays", n, where)
		}
	}
}

// TestOpenAttempt has a request that a crash left open.
func TestOpenAttempt(t *testing.T) {
	open := func(t *testing.T) (*world, Request) {
		w := newWorld(t)
		first := w.grant(Request{Target: at(45)})
		r := newReceipt(shop)
		r.claim(Attempt{ID: idA, Request: first.digest(shop), Approval: first.Approval.digest(shop), Kind: Moment, Source: shop.String(), Target: at(45), At: at(150)})
		w.objects[shop.Receipt()] = r.encode()
		return w, first
	}
	for title, request := range map[string]Request{
		"nothing asked": {}, "other moment": {Target: at(80)},
	} {
		w, first := open(t)
		before := string(w.objects[shop.Receipt()])
		request.Approval = first.Approval
		_, err := w.run(request)
		if reasonOf(err) != ReasonConflict || !strings.Contains(err.Error(), idA) || string(w.objects[shop.Receipt()]) != before || w.exists() {
			t.Errorf("%s: %v", title, err)
		}
	}
	// A different volume with the same request, also with an approval of its own.
	w, first := open(t)
	w.volume = disk(t)
	if _, err := w.run(first); reasonOf(err) != ReasonApproval || w.exists() {
		t.Errorf("other volume: %v", err)
	}
	// Without the ID of the open attempt, its own approval is not enough.
	if err := w.volume.issue(ticket{Version: formatVersion, ID: idB, App: app, Place: shop.String()}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.run(Request{Target: at(45), Approval: &Approval{App: app, Name: shop.Name, ID: idB}}); reasonOf(err) != ReasonConflict || w.exists() {
		t.Errorf("other volume, own approval: %v", err)
	}
	for title, request := range map[string]Request{
		"same": {Target: at(45)}, "given up, newest": {}, "given up, other": {Target: at(80)},
	} {
		w, first := open(t)
		if request = w.grant(request); (title == "same") != (*request.Approval == *first.Approval) {
			t.Errorf("%s: the approval is %s, and was %s", title, request.Approval, first.Approval)
		}
		if _, err := w.run(request); err != nil {
			t.Errorf("%s: %v", title, err)
		}
		if got := w.receipt(); got.Open != nil && !got.Open.Failed || got.givenUp(first.Approval.digest(shop)) != (title != "same") {
			t.Errorf("%s: %+v", title, got)
		}
	}
}

// TestReceiptIsNotSafe has a storage that does not keep the receipt. Then the
// restore does not begin.
func TestReceiptIsNotSafe(t *testing.T) {
	for title, change := range map[string]func(*world){
		"write fails":  func(w *world) { w.on["receipt write"] = fails },
		"answer lost":  func(w *world) { w.on["receipt written"] = fails },
		"write is not": func(w *world) { w.on["receipt written"] = func(context.Context) error { clear(w.objects); return nil } },
		"other writer": func(w *world) {
			w.on["receipt written"] = func(context.Context) error { w.objects[shop.Receipt()] = newReceipt(shop).encode(); return nil }
		},
	} {
		w := newWorld(t)
		request := w.grant(Request{Target: at(45)})
		change(w)
		if _, err := w.run(request); reasonOf(err) != ReasonReceipt || slices.Contains(w.calls, "tool") {
			t.Errorf("%s: %v", title, err)
		}
		if got := w.files(); len(got) > 0 {
			t.Errorf("%s: %v", title, got)
		}
	}
	w := newWorld(t)
	request := w.grant(Request{})
	w.objects[shop.Receipt()] = []byte("{}")
	if _, err := w.run(request); reasonOf(err) != ReasonReceipt || w.exists() {
		t.Errorf("damaged: %v", err)
	}
}

// TestLastResult has a place that does not have the result of the last request.
func TestLastResult(t *testing.T) {
	done := func(system uint64, timeline uint32) *world {
		w := newWorld(t)
		r := newReceipt(shop)
		r.claim(Attempt{ID: idA, Request: Request{Target: at(45)}.digest(shop), Kind: Moment, Source: shop.String(), At: at(150)})
		r.complete(Done{ID: r.Open.ID, Request: r.Open.Request, SystemID: system, Timeline: timeline, At: at(151)})
		w.objects[shop.Receipt()] = r.encode()
		return w
	}
	for title, c := range map[string]struct {
		w      *world
		reason Reason
	}{
		"there":          {done(7, 2), ""},
		"not there":      {done(7, 3), ReasonLostResult},
		"other database": {done(8, 2), ReasonIdentity},
	} {
		if _, err := c.w.run(c.w.force(Request{})); reasonOf(err) != c.reason {
			t.Errorf("%s: %v", title, err)
		}
	}
}

// TestSettle has a database on the volume, and different receipts.
func TestSettle(t *testing.T) {
	digest := Request{Target: at(45)}.digest(shop)
	approval := Approval{App: app, Name: "shop", ID: idA}.digest(shop)
	record := Record{ID: idA, Kind: Moment, Request: digest, Approval: approval, Place: shop.String(), SystemID: 7, Timeline: 3, Backup: "x"}
	change := func(do func(*Record)) *Record { r := record; do(&r); return &r }
	settled := change(func(r *Record) { r.Settled = true })
	open := newReceipt(shop)
	open.claim(Attempt{ID: idA, Request: digest, Approval: approval, Kind: Moment, Source: shop.String(), At: at(150)})
	done := receiptOf(t, open.encode())
	done.complete(Done{ID: done.Open.ID, Request: done.Open.Request, Approval: approval, SystemID: 7, Timeline: 3, At: at(151)})
	failed := receiptOf(t, open.encode())
	failed.Open.Failed = true
	later := receiptOf(t, done.encode())
	later.claim(Attempt{ID: idB, Request: Request{Target: at(80)}.digest(shop), Kind: Moment, Source: shop.String(), At: noon})
	laterFailed := receiptOf(t, later.encode())
	laterFailed.Open.Failed = true
	other := newReceipt(shop)
	other.claim(Attempt{ID: idB, Request: digest, Kind: Moment, Source: shop.String(), At: at(150)})
	otherDone := receiptOf(t, other.encode())
	otherDone.complete(Done{ID: otherDone.Open.ID, Request: otherDone.Open.Request, SystemID: 7, Timeline: 4, At: at(151)})

	for title, c := range map[string]struct {
		record  *Record
		receipt *Receipt
		reason  Reason
	}{
		"never restored":                 {nil, nil, ""},
		"never restored, request open":   {nil, open, ReasonConflict},
		"never restored, request failed": {nil, failed, ""},
		"older volume":                   {nil, done, ReasonOlder},
		"published":                      {&record, open, ""},
		"published, receipt done":        {&record, done, ""},
		"published, no receipt":          {&record, nil, ReasonConflict},
		"published, other attempt":       {&record, other, ReasonConflict},
		"settled":                        {settled, done, ""},
		"settled, later request open":    {settled, later, ReasonConflict},
		"settled, later request failed":  {settled, laterFailed, ""},
		"settled, receipt deleted":       {settled, nil, ""},
		"published, other result":        {&record, otherDone, ReasonOlder},
		"settled, other result":          {settled, otherDone, ReasonOlder},
		"new name, settled":              {change(func(r *Record) { r.Place, r.Settled = "zone/old", true }), nil, ""},
		"new name, not settled":          {change(func(r *Record) { r.Place = "zone/old" }), nil, ReasonConflict},
		"newest data, no request":        {change(func(r *Record) { r.Kind, r.Request, r.Settled = Newest, "", true }), nil, ""},
		"newest data after a request":    {change(func(r *Record) { r.Kind, r.Request, r.Settled, r.ID = Newest, "", true, idB }), done, ""},
		"newest data, damaged by a hand": {change(func(r *Record) { r.Kind = Newest }), nil, ReasonReceipt},
	} {
		w := newWorld(t)
		database(t, w.volume.Data, replayed)
		if c.record != nil {
			if err := writeRecord(w.volume.Data, *c.record, w.volume.Own); err != nil {
				t.Fatal(err)
			}
		}
		if c.receipt != nil {
			w.objects[shop.Receipt()] = c.receipt.encode()
		}
		before := string(w.objects[shop.Receipt()])
		s, err := w.engine().Settle(t.Context())
		if reasonOf(err) != c.reason || (err == nil && s.Restored != (c.record != nil)) {
			t.Errorf("%s: %+v %v", title, s, err)
		}
		if err != nil {
			if string(w.objects[shop.Receipt()]) != before {
				t.Errorf("%s: the receipt changed", title)
			}
			var p *Problem
			if errors.As(err, &p); !p.Published {
				t.Errorf("%s: the problem does not say that there is a database", title)
			}
			continue
		}
		if c.record != nil && c.record.Kind == Moment && c.record.Place == shop.String() {
			if got := w.receipt(); got.Done == nil || got.Done.ID != idA {
				t.Errorf("%s: %+v", title, got)
			}
		}
		if c.record != nil {
			if r, err := readRecord(w.volume.Data); err != nil || !r.Settled {
				t.Errorf("%s: %+v %v", title, r, err)
			}
		}
	}

	w := newWorld(t)
	if _, err := w.engine().Settle(t.Context()); reasonOf(err) != ReasonVolume {
		t.Errorf("no database: %v", err)
	}
	// Without backups, nobody can complete the receipt.
	database(t, w.volume.Data, replayed)
	if err := writeRecord(w.volume.Data, record, w.volume.Own); err != nil {
		t.Fatal(err)
	}
	e := w.engine()
	e.Receipts, e.Own = nil, nil
	if _, err := e.Settle(t.Context()); reasonOf(err) != ReasonUnsettled {
		t.Errorf("backups off: %v", err)
	}
	// An S3 failure keeps the database closed, and the next start completes it.
	w.objects[shop.Receipt()] = open.encode()
	w.on["receipt write"] = fails
	if _, err := w.engine().Settle(t.Context()); reasonOf(err) != ReasonReceipt {
		t.Errorf("S3 fails: %v", err)
	}
	w.on = nil
	if _, err := w.engine().Settle(t.Context()); err != nil || w.receipt().Done == nil {
		t.Errorf("S3 works again: %v", err)
	}
}

// TestRunPublishedNotSettled shows that a failure after the last step names
// the state of the volume.
func TestRunPublishedNotSettled(t *testing.T) {
	w := newWorld(t)
	w.on["replay ended"] = func(context.Context) error { w.on["receipt write"] = fails; return nil }
	_, err := w.run(w.grant(Request{Target: at(45)}))
	var p *Problem
	if !errors.As(err, &p) || !p.Published || !w.exists() {
		t.Fatalf("%+v, exists %v", err, w.exists())
	}
	if got := w.receipt(); got.Open == nil || got.Open.Failed {
		t.Errorf("%+v", got)
	}

	// Here, the image cannot delete the rest of the restore.
	w = newWorld(t)
	w.on["replay ended"] = func(context.Context) error { put(t, w.volume.staging(""), "note"); return nil }
	_, err = w.run(w.grant(Request{Target: at(45)}))
	if !errors.As(err, &p) || !p.Published || !w.exists() || w.receipt().Open.Failed {
		t.Fatalf("%+v, exists %v, %+v", err, w.exists(), w.receipt().Open)
	}
	if _, err := w.engine().Settle(t.Context()); err != nil || w.receipt().Done == nil {
		t.Errorf("the next start: %v", err)
	}
	if got := tree(t, w.volume.staging("")); !slices.Contains(got, "note") {
		t.Errorf("an unknown file is gone: %v", got)
	}
}

// TestReasonOfPart keeps the reason of a part that knows it better.
func TestReasonOfPart(t *testing.T) {
	better := func(context.Context) error { return problem(ReasonTablespace, "") }
	for _, step := range []string{"own describe", "tool", "replay"} {
		w := newWorld(t)
		w.on[step] = better
		if _, err := w.run(w.grant(Request{})); reasonOf(err) != ReasonTablespace {
			t.Errorf("%s: %v", step, err)
		}
	}
}

// TestSettleCannotWrite has a database that exists, but that nobody can mark.
func TestSettleCannotWrite(t *testing.T) {
	w := newWorld(t)
	w.on["replay ended"] = func(context.Context) error {
		w.volume.Own = func(string) error { return errors.New("no") }
		return nil
	}
	request := w.grant(Request{Target: at(45)})
	e := w.engine()
	own := e.Volume.Own
	e.Volume.Own = func(path string) error {
		if strings.HasPrefix(path, e.Volume.Data+"/") {
			return errors.New("no")
		}
		return own(path)
	}
	_, err := e.Run(t.Context(), request)
	var p *Problem
	if !errors.As(err, &p) || p.Reason != ReasonVolume || !p.Published || !w.exists() {
		t.Errorf("%+v, exists %v", p, w.exists())
	}
	if _, err := w.engine().Settle(t.Context()); err == nil {
		t.Error("the volume works again only later")
	}
	w.volume.Own = own
	if _, err := w.engine().Settle(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestDeletedReceiptAndOpenRequest has a request that is open and also done on
// the volume. Nobody can tell which one is right.
func TestDeletedReceiptAndOpenRequest(t *testing.T) {
	w := newWorld(t)
	if _, err := w.run(w.grant(Request{Target: at(45)})); err != nil {
		t.Fatal(err)
	}
	r := newReceipt(shop)
	r.claim(Attempt{ID: idB, Request: Request{Target: at(45)}.digest(shop), Kind: Moment, Source: shop.String(), At: at(150)})
	w.objects[shop.Receipt()] = r.encode()
	if _, err := w.engine().Settle(t.Context()); reasonOf(err) != ReasonConflict {
		t.Errorf("%v", err)
	}
	if got := w.receipt(); got.Open == nil || got.Open.ID != idB || got.Done != nil {
		t.Errorf("%+v", got)
	}
	// A different request that failed stays.
	r.Open.Request, r.Open.Failed = Request{Target: at(80)}.digest(shop), true
	w.objects[shop.Receipt()] = r.encode()
	if _, err := w.engine().Settle(t.Context()); err != nil {
		t.Error(err)
	}
	if got := w.receipt(); got.Open == nil || got.Open.ID != idB || got.Done == nil {
		t.Errorf("%+v", got)
	}
}

// TestProgressHasLimit shows that the limit is there without a setting.
func TestProgressHasLimit(t *testing.T) {
	w := newWorld(t)
	n, request := 0, w.grant(Request{})
	e := w.engine()
	e.Report = func(Progress) { n++ }
	e.Tool = busy{e.Tool}
	if _, err := e.Run(t.Context(), request); err != nil || n > 2 {
		t.Errorf("%d reports, %v", n, err)
	}
}

type busy struct{ Tool }

func (b busy) Restore(ctx context.Context, p Plan, folder string, report func(done, total int64)) error {
	for n := range int64(1000) {
		report(n, 1000)
	}
	return b.Tool.Restore(ctx, p, folder, report)
}
