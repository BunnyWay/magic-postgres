package backup

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const incr3 = full2 + "_20261213-120000I"

// withIncr3 adds one more small backup.
func withIncr3() *repo {
	r := goodRepo()
	r.backups = append(r.backups, backupJSON(incr3, "incr", full2, 38, 39))
	r.files["backup/main/"+incr3+"/backup.manifest"] = 9
	r.files["backup/main/"+incr3+"/bundle/1"] = 9
	return r
}

// atDesk opens the desk of a runner without its loop.
func atDesk(t *testing.T, r *Runner) *Desk {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(r.WAL, "archive_status"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.Desk = new(Desk)
	r.Desk.open(r)
	return r.Desk
}

func ask(t *testing.T, d *Desk) Request {
	t.Helper()
	a, q := d.Ask()
	if a != Accepted {
		t.Fatalf("the answer is %v", a)
	}
	return q
}

func openDesk(clock *time.Time) *Desk {
	d := new(Desk)
	d.open(&Runner{Now: func() time.Time { return *clock }})
	return d
}

func TestDeskAnswers(t *testing.T) {
	clock := afterLast
	d := new(Desk)
	check := func(step string, want Asked) {
		t.Helper()
		if got, _ := d.Ask(); got != want {
			t.Errorf("%s: %v, want %v", step, got, want)
		}
	}
	check("nobody makes backups yet", NotReady)
	d = openDesk(&clock)
	check("first", Accepted)
	check("second", AlreadyWaiting)
	if !d.begin(false) {
		t.Fatal("the schedule does not see the request")
	}
	check("during the backup", AlreadyRunning)
	clock = clock.Add(time.Hour)
	d.end(RequestDone, "x", "")
	check("after the backup", TooSoon)
	clock = clock.Add(afterBackup - time.Second)
	check("just before the end of the pause", TooSoon)
	clock = clock.Add(time.Second)
	check("after the pause", Accepted)
	d.end(RequestFailed, "", "x")
	check("after a failure", TooSoon)
	clock = clock.Add(afterFailure)
	check("after the pause of a failure", Accepted)
	d.close()
	if got := d.Snapshot().Request.State; got != RequestStopped {
		t.Errorf("after the stop, the request is %v", got)
	}
	check("after the stop", NotReady)

	d = openDesk(&clock)
	if !d.begin(true) {
		t.Error("a backup of the schedule needs no request")
	}
	check("during a backup of the schedule", AlreadyRunning)
}

// TestDeskTakesOneRequest has many operators at the same moment.
func TestDeskTakesOneRequest(t *testing.T) {
	clock := afterLast
	d := openDesk(&clock)
	var accepted, waiting atomic.Int32
	var all sync.WaitGroup
	for range 64 {
		all.Go(func() {
			switch a, q := d.Ask(); {
			case q.ID != 1:
				t.Errorf("the request is %+v", q)
			case a == Accepted:
				accepted.Add(1)
			case a == AlreadyWaiting:
				waiting.Add(1)
			}
		})
	}
	all.Wait()
	if accepted.Load() != 1 || waiting.Load() != 63 {
		t.Errorf("%d accepted, %d waiting", accepted.Load(), waiting.Load())
	}
	if !d.begin(false) || d.begin(false) {
		t.Error("one request must give one backup")
	}
}

func TestDeskCancel(t *testing.T) {
	clock := afterLast
	d := openDesk(&clock)
	first := ask(t, d)
	if !d.Cancel(first.ID) || d.Cancel(first.ID) || d.begin(false) {
		t.Fatal("a cancelled request must not start, and must end only once")
	}
	if q := d.Snapshot().Request; q.State != RequestCancelled || !q.Started.IsZero() || q.Ended.IsZero() {
		t.Errorf("%+v", q)
	}
	second := ask(t, d)
	if d.Cancel(first.ID) || !d.begin(false) || d.Cancel(second.ID) {
		t.Error("only a request that waits can end this way")
	}
}

// TestCancelOrStart lets the operator and the schedule race. Exactly one wins.
func TestCancelOrStart(t *testing.T) {
	for range 500 {
		clock := afterLast
		d := openDesk(&clock)
		q := ask(t, d)
		var cancelled, started bool
		var all sync.WaitGroup
		all.Go(func() { cancelled = d.Cancel(q.ID) })
		all.Go(func() { started = d.begin(false) })
		all.Wait()
		if cancelled == started {
			t.Fatalf("cancelled %v, started %v", cancelled, started)
		}
	}
}

// TestRequest gives a request to the schedule in each state of the backups.
func TestRequest(t *testing.T) {
	good := func(f fake, _ *Runner) { f.has("", goodRepo()); f.has("next-", withIncr3()) }
	damagedFull := func() *repo {
		r := goodRepo()
		r.backups = append(r.backups, strings.Replace(backupJSON(full3, "full", "", 38, 39), `"error":false`, `"error":true`, 1))
		return r
	}
	for name, c := range map[string]struct {
		prepare func(fake, *Runner)
		calls   string
		state   RequestState
		started bool
		label   string
		reason  string
		codes   string
	}{
		"nothing was due": {good, "backup --type=incr", RequestDone, true, incr3, "", "MP308 MP320"},
		// The operator corrected the problem, and does not want to wait an hour.
		"a pause after failures": {func(f fake, r *Runner) { good(f, r); r.failures, r.lastFailure = 7, afterLast },
			"backup --type=incr", RequestDone, true, incr3, "", "MP308 MP320"},
		"a full one is necessary": {func(f fake, r *Runner) {
			empty := goodRepo()
			empty.backups = nil
			f.has("", empty)
			f.has("next-", withFull3())
		}, "backup --type=full", RequestDone, true, full3, "", "MP308 MP320"},

		"the tool fails": {func(f fake, r *Runner) { good(f, r); f.put("backup-error", "ERROR: [099]: hidden") },
			"", RequestFailed, true, "", "error 41", "MP309"},
		"no new backup in S3": {func(f fake, _ *Runner) { f.has("", goodRepo()) },
			"backup --type=incr", RequestFailed, true, "", "not in S3", "MP309"},
		"S3 refuses": {func(f fake, _ *Runner) {
			f.put("info-error", "ERROR: hidden HTTP request failed with 403 (Forbidden)")
			f.put("repo-ls", "{}")
		}, "", RequestFailed, false, "", "refuses the key", "MP309"},
		"S3 is away": {func(f fake, r *Runner) {
			f.has("", goodRepo())
			f.put("info-error", "ERROR: [042]: unexpected eof while reading line")
			// The log had the message before.
			r.away, r.awaySaid = true, afterLast
		}, "", RequestFailed, false, "", "does not answer", ""},

		"a different database": {func(f fake, _ *Runner) {
			r := goodRepo()
			r.db += `,{"id":2,"repo-key":1,"system-id":77,"version":"19"}`
			f.has("", r)
		}, "", RequestRefused, false, "", "not safe to write to", "MP309"},
		"the clock is wrong": {func(f fake, r *Runner) {
			good(f, r)
			r.Now = func() time.Time { return afterLast.AddDate(0, 0, -1) }
		}, "", RequestRefused, false, "", "the clock is wrong", "MP309 MP320"},
		"the database is damaged": {func(f fake, _ *Runner) { f.has("", damagedFull()) },
			"", RequestRefused, false, "", "damaged data", "MP309 MP320"},
		"two damaged full backups": {func(f fake, r *Runner) {
			f.has("", goodRepo())
			r.damaged, r.damagedTimes, r.damagedAt = full2, 2, afterLast
		}, "", RequestRefused, false, "", "damaged files", "MP313 MP309"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			r, log := newRunner(t, f, 2, 40, afterLast)
			c.prepare(f, r)
			d := atDesk(t, r)
			ask(t, d)
			r.Step(t.Context())
			q := d.Snapshot().Request
			if f.calls() != c.calls || q.State != c.state || q.Started.IsZero() == c.started || q.Label != c.label || q.Ended.IsZero() ||
				!strings.Contains(q.Reason, c.reason) || (c.reason == "") != (q.Reason == "") || strings.Contains(q.Reason, "hidden") {
				t.Errorf("calls %q, request %+v", f.calls(), q)
			}
			if got := codes(log.String()); got != c.codes {
				t.Errorf("messages %q, want %q:\n%s", got, c.codes, log)
			}
			// A request never stays, or the schedule would work without a pause.
			if d.waiting() {
				t.Error("the request still waits")
			}
		})
	}
}

// TestCancelledRequest makes no backup, and keeps the times of the schedule.
func TestCancelledRequest(t *testing.T) {
	f := newFake(t)
	f.has("", goodRepo())
	r, _ := newRunner(t, f, 2, 40, afterLast)
	d := atDesk(t, r)
	d.Cancel(ask(t, d).ID)
	if next := r.Step(t.Context()); f.calls() != "" || !next.Equal(nextDue) {
		t.Errorf("calls %q, next %v", f.calls(), next)
	}
}

// running starts the loop of a runner. Its backup waits until release.
func running(t *testing.T, r *Runner, f fake) (release, stop func()) {
	t.Helper()
	pipe := filepath.Join(f.folder, "backup")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.WAL, "archive_status"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return func() {
		if err := os.WriteFile(pipe, nil, 0o600); err != nil {
			t.Error(err)
		}
	}, stop
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("this did not happen: " + what)
		}
	}
}

// TestRequestsInTheLoop has the real loop, many operators, and many readers.
func TestRequestsInTheLoop(t *testing.T) {
	f := newFake(t)
	f.has("", goodRepo())
	f.has("next-", withIncr3())
	r, _ := newRunner(t, f, 2, 40, afterLast)
	d := new(Desk)
	r.Desk = d
	release, _ := running(t, r, f)
	until(t, "the first look", func() bool { return d.Snapshot().Look == LookComplete })

	var accepted atomic.Int32
	readers, stop := context.WithCancel(t.Context())
	defer stop()
	var all sync.WaitGroup
	for range 8 {
		go func() {
			for readers.Err() == nil {
				s := d.Snapshot()
				slices.Reverse(s.Gaps.List)
			}
		}()
		all.Go(func() {
			for range 20 {
				if a, _ := d.Ask(); a == Accepted {
					accepted.Add(1)
				}
			}
		})
	}
	all.Wait()
	until(t, "the start of the backup", func() bool { return d.Snapshot().Request.State == RequestRunning })
	if a, q := d.Ask(); a != AlreadyRunning || d.Cancel(q.ID) {
		t.Errorf("during the backup: %v", a)
	}
	release()
	until(t, "the end of the backup", func() bool { return d.Snapshot().Request.State == RequestDone })
	time.Sleep(20 * r.Every)
	if f.calls() != "backup --type=incr" || accepted.Load() != 1 {
		t.Errorf("calls %q for %d accepted requests", f.calls(), accepted.Load())
	}
}

// TestBackupOfTheScheduleRuns has a request during a backup that was due.
func TestBackupOfTheScheduleRuns(t *testing.T) {
	f := newFake(t)
	empty := goodRepo()
	empty.backups = nil
	f.has("", empty)
	f.has("next-", withFull3())
	r, _ := newRunner(t, f, 2, 40, afterLast)
	r.Desk = new(Desk)
	release, _ := running(t, r, f)
	until(t, "the backup", func() bool { a, _ := r.Desk.Ask(); return a == AlreadyRunning })
	started := r.Desk.Snapshot().Request.State
	release()
	until(t, "the end of the backup", func() bool { return r.Desk.Snapshot().Last.Label == full3 })
	time.Sleep(20 * r.Every)
	if f.calls() != "backup --type=full" {
		t.Errorf("calls %q, and the request was %v", f.calls(), started)
	}
}

// TestStopEndsRequest does not say that an interrupted backup ended well.
func TestStopEndsRequest(t *testing.T) {
	f := newFake(t)
	f.has("", goodRepo())
	r, log := newRunner(t, f, 2, 40, afterLast)
	d := new(Desk)
	r.Desk = d
	_, stop := running(t, r, f)
	until(t, "the first look", func() bool { return d.Snapshot().Look == LookComplete })
	ask(t, d)
	until(t, "the start of the backup", func() bool { return d.Snapshot().Request.State == RequestRunning })
	stop()
	s := d.Snapshot()
	if s.Request.State != RequestStopped || s.Request.Started.IsZero() || s.Request.Label != "" || strings.Contains(codes(log.String()), "MP309") {
		t.Errorf("%+v\n%s", s.Request, log)
	}
	if s.Work != WorkUnknown {
		t.Errorf("nobody works, but the state is %v", s.Work)
	}
}

func TestSnapshot(t *testing.T) {
	if s := new(Desk).Snapshot(); s.Look != LookNone || s.Work != WorkUnknown || s.Uploads.Known || s.Gaps.Proven || s.Last.Label != "" || s.Taken.IsZero() {
		t.Errorf("before the start: %+v", s)
	}
	f := newFake(t)
	f.has("", goodRepo())
	r, _ := newRunner(t, f, 2, 40, afterLast)
	clock := afterLast
	r.Now = func() time.Time { return clock }
	d := atDesk(t, r)
	if s := d.Snapshot(); s.Look != LookNone || s.Gaps.Proven || !s.Looked.IsZero() || !s.Uploads.Known {
		t.Errorf("before the first look: %+v", s)
	}
	r.Step(t.Context())
	s := d.Snapshot()
	if s.Look != LookComplete || !s.Looked.Equal(afterLast) || s.Last.Label != full2 || s.Oldest.Label != full1 || s.Work != WorkIdle || s.Failed ||
		!s.Next.Equal(nextDue) || !s.Gaps.Proven || s.Gaps.Open || !s.Uploads.Known || s.Uploads.Late {
		t.Errorf("after a good look: %+v", s)
	}

	// The last observation stays, with its old time.
	f.put("info-error", "ERROR: [042]: unexpected eof while reading line")
	clock = clock.Add(time.Hour)
	r.Step(t.Context())
	if s := d.Snapshot(); s.Look != LookFailed || !s.Looked.Equal(afterLast) || !s.Taken.Equal(clock) || s.Last.Label != full2 || !s.Failed {
		t.Errorf("after a failed look: %+v", s)
	}
	os.Remove(filepath.Join(f.folder, "info-error"))
	clock = clock.Add(time.Hour)
	r.Step(t.Context())
	if s := d.Snapshot(); s.Look != LookComplete || !s.Looked.Equal(clock) || s.Failed {
		t.Errorf("after S3 returned: %+v", s)
	}
	// The place belongs to a different database now.
	other := goodRepo()
	other.db += `,{"id":2,"repo-key":1,"system-id":77,"version":"19"}`
	f.has("", other)
	r.Step(t.Context())
	if s := d.Snapshot(); s.Look != LookFailed || !s.Failed {
		t.Errorf("a different database: %+v", s)
	}
}

// TestSnapshotOfUploads reads the volume at the time of the question.
func TestSnapshotOfUploads(t *testing.T) {
	f := newFake(t)
	f.has("", goodRepo())
	r, _ := newRunner(t, f, 2, 40, afterLast)
	d := atDesk(t, r)
	r.Step(t.Context())
	file := filepath.Join(r.WAL, "archive_status", at(1, 41).String()+".ready")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for age, late := range map[time.Duration]bool{time.Second: false, 2 * time.Minute: true} {
		os.Chtimes(file, afterLast.Add(-age), afterLast.Add(-age))
		if u := d.Snapshot().Uploads; !u.Known || u.Late != late || u.Queue.Files != 1 {
			t.Errorf("after %v: %+v", age, u)
		}
	}
	os.RemoveAll(filepath.Join(r.WAL, "archive_status"))
	if u := d.Snapshot().Uploads; u.Known || u.Late {
		t.Errorf("without the folder: %+v", u)
	}
}

// TestSnapshotOfGaps never calls the changes complete without a proof.
func TestSnapshotOfGaps(t *testing.T) {
	f, r, _ := gapCase(t)
	d := atDesk(t, r)
	if g := d.Snapshot().Gaps; !g.Open || g.Proven || len(g.List) != 1 {
		t.Errorf("before the first look: %+v", g)
	}
	f.put("verify-error", "ERROR: [042]: unexpected eof while reading line")
	r.Step(t.Context())
	if s := d.Snapshot(); !s.Gaps.Open || s.Last.Label != full3 {
		t.Errorf("before the check of the new full backup: %+v", s)
	}
	os.Remove(filepath.Join(f.folder, "verify-error"))
	f.put("verify", verifyGood)
	r.unsureUntil = time.Time{}
	r.Step(t.Context())
	if g := d.Snapshot().Gaps; g.Open || !g.Proven || len(g.List) != 1 || g.List[0].Closed != full3 {
		t.Errorf("after the check: %+v", g)
	}

	// The journal starts again, so nobody knows what is missing.
	if err := os.Remove(r.Store.Path); err != nil {
		t.Fatal(err)
	}
	if g := d.Snapshot().Gaps; g.Open || g.Proven {
		t.Errorf("without a journal: %+v", g)
	}
	// The journal cannot be read.
	if err := os.Mkdir(r.Store.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	if g := d.Snapshot().Gaps; g.Open || g.Proven {
		t.Errorf("with a broken journal: %+v", g)
	}
}

// TestSnapshotWithoutDamagedBackup does not offer a backup with wrong content,
// or one that needs it.
func TestSnapshotWithoutDamagedBackup(t *testing.T) {
	f, r, _ := gapCase(t)
	d := atDesk(t, r)
	f.put("verify", verifyBad)
	r.Step(t.Context())
	if s := d.Snapshot(); s.Last.Label != full2 || s.Gaps.Proven || !s.Failed {
		t.Errorf("the newest is %q: %+v", s.Last.Label, s)
	}
	d.damage(full1)
	if s := d.Snapshot(); s.Oldest.Label != full2 {
		t.Errorf("the oldest is %q", s.Oldest.Label)
	}
}

// TestFailureStaysDuringNextTry does not hide a failure while a new try runs.
func TestFailureStaysDuringNextTry(t *testing.T) {
	f := newFake(t)
	f.has("", goodRepo())
	f.put("backup-error", "ERROR: [099]: hidden")
	r, _ := newRunner(t, f, 2, 40, afterLast)
	d := atDesk(t, r)
	ask(t, d)
	r.Step(t.Context())
	d.start()
	if s := d.Snapshot(); s.Work != WorkRunning || !s.Failed {
		t.Errorf("%+v", s)
	}
}
