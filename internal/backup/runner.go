package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// lateAfter is how long a change file may wait for S3 before a warning. The
// upload interval comes before it.
const lateAfter = time.Minute

// Runner makes the backups of a running database, watches the uploads, and
// protects the volume.
type Runner struct {
	Tool  Tool
	Store Store
	Want  Want
	// Days is how far back a restore must be possible.
	Days int
	// DeleteOld turns on the deletion of old backups. The product always sets it.
	DeleteOld bool
	// WAL is the folder pg_wal.
	WAL string
	// Space looks at the volume. Without it, the image does not watch the volume.
	Space func() (Space, error)
	// WatchSlot checks replication before the guard reports a gap.
	WatchSlot func(context.Context, Space)
	// Checkpoint lets Postgres delete the change files that it does not need.
	Checkpoint func(context.Context) error
	// Report receives each message for the customer.
	Report func(message.Message, ...string)
	// Alert receives the same messages as events. It must not block.
	Alert func(message.Event)
	Now   func() time.Time
	// Every is the time between two looks at the volume. A look at S3 is only
	// necessary for a backup.
	Every time.Duration
	// Arrival is how long the change files of a new backup may need.
	Arrival time.Duration
	// Desk takes the requests of an operator, and shows the state. It can be nil.
	Desk *Desk

	// known is the repository after the last look at S3.
	known       Repository
	failures    int
	lastFailure time.Time
	// away tells that S3 did not answer the last look. The message about it was
	// at awaySaid.
	away     bool
	awaySaid time.Time
	// gap tells if the customer knows that a full backup is necessary.
	gap bool
	// blocked tells that a full backup is necessary, but that a rule forbids it.
	blocked bool
	// damaged is a full backup that has files, but the wrong content.
	damaged      string
	damagedTimes int
	damagedAt    time.Time
	// unsureUntil is when to ask the tool again about the full backup after a
	// gap. The question costs a complete download of this backup.
	unsureUntil time.Time
	// tidied tells that the image looked for old backups after the last new one.
	// wrong stops each deletion.
	tidied, wrong bool
	// unproven is a deletion without a look at S3 after it.
	unproven *deletion

	// The other fields belong to guard and watch.
	late, low bool
	// seen is the end of the last gap that guard knows. seenGap and seenFirst are
	// the beginnings of this gap and of the first open one, in the last message.
	seen, seenGap, seenFirst Segment
	// release is the newest file that Postgres must delete.
	release        Segment
	lastCheckpoint time.Time
}

// facts are the fields of an event.
type facts = map[string]string

// say reports a message, and the same as an event. The name of an event never
// changes.
func (r *Runner) say(name string, m message.Message, f facts, details ...string) {
	r.Report(m, details...)
	if r.Alert != nil {
		r.Alert(message.Event{Time: r.Now().UTC(), Name: name, Code: m.Code, Level: m.Level, What: m.What, Facts: f})
	}
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// begin tells when the missing changes begin, as a fact and as a sentence.
func (g Gap) begin() (since, sentence string) {
	if g.Since.IsZero() {
		return "unknown", "The image does not know when the missing changes begin."
	}
	since = stamp(g.Since)
	return since, "The missing changes begin after about " + since + ". This is not the exact time of a change."
}

// Run works until the context ends.
func (r *Runner) Run(ctx context.Context) {
	d := r.desk()
	d.open(r)
	defer d.close()
	var all sync.WaitGroup
	// A backup can take hours, and the volume needs a watch in this time too.
	all.Go(func() { r.each(ctx, func() { r.watch(); r.guard(ctx) }) })
	all.Go(func() {
		var next time.Time
		r.each(ctx, func() {
			if !r.Now().Before(next) || d.waiting() || r.newGap() || r.returned() {
				next = r.Step(ctx)
			}
		})
	})
	all.Wait()
}

// desk is only for the schedule.
func (r *Runner) desk() *Desk {
	if r.Desk == nil {
		r.Desk = new(Desk)
	}
	return r.Desk
}

func (r *Runner) each(ctx context.Context, do func()) {
	for ctx.Err() == nil {
		do()
		wait(ctx, r.Every)
	}
}

// late tells if a file waits too long.
func (q Queue) late(now time.Time) bool { return q.Files > 0 && now.Sub(q.Oldest) > lateAfter }

// watch reports when change files wait too long, and when they arrive again.
func (r *Runner) watch() {
	q, err := ReadQueue(r.WAL, r.Store.SegmentSize)
	if err != nil {
		return
	}
	late := q.late(r.Now())
	switch {
	case late && !r.late:
		r.say("changes_wait", message.ChangesWait, facts{"files": strconv.Itoa(q.Files), "bytes": strconv.FormatInt(q.Bytes, 10), "oldest": stamp(q.Oldest)},
			fmt.Sprintf("%d files wait. The oldest is from %s.", q.Files, stamp(q.Oldest)))
	case !late && r.late:
		r.say("changes_arrive", message.ChangesArrive, nil)
	}
	r.late = late
}

// roomy reports one time when the volume is almost full. It tells if the volume
// has enough space.
func (r *Runner) roomy(ctx context.Context) bool {
	if r.Space == nil {
		return false
	}
	s, err := r.Space()
	if r.WatchSlot != nil {
		r.WatchSlot(ctx, s)
	}
	if err != nil {
		return false
	}
	if s.Low() {
		if !r.low {
			r.low = true
			r.say("volume_almost_full", message.VolumeLow, facts{"free": strconv.FormatInt(s.Free, 10), "total": strconv.FormatInt(s.Total, 10), "waiting": strconv.FormatInt(s.Queue.Bytes, 10)},
				fmt.Sprintf("%d MB of %d MB are free.", s.Free>>20, s.Total>>20))
		}
		return false
	}
	// Only a clear change ends this state.
	r.low = r.low && s.Free < s.floor()*5/4
	return true
}

// WatchSpace checks the free space and the replication slot without backups.
func WatchSpace(ctx context.Context, data string, report func(message.Message, ...string), alert func(message.Event), slot func(context.Context, Space)) {
	r := &Runner{Report: report, Alert: alert, WatchSlot: slot, Now: time.Now, Every: time.Second,
		Space: func() (Space, error) { return readSize(filepath.Join(data, "pg_wal")) }}
	r.each(ctx, func() { r.roomy(ctx) })
}

// guard watches the volume, and the gaps that the archive command recorded. A
// gap from before a restart is a new one here, so the log shows it again.
func (r *Runner) guard(ctx context.Context) {
	// Check the slot after the read, before any MP314 for this record.
	j, err := r.Store.Read()
	if r.roomy(ctx) {
		// Without a reserve, the record of a gap can still work.
		_ = r.Store.reserve()
	}
	if err != nil {
		return
	}
	if g, _ := j.open(); g.Dropped != (Gap{}) {
		// The same gap can grow for days.
		if g.Dropped.From != r.seenGap || g.First.From != r.seenFirst {
			r.seenGap, r.seenFirst = g.Dropped.From, g.First.From
			since, sentence := g.First.begin()
			r.say("changes_dropped", message.ChangesDropped, facts{"from": g.First.From.String(), "to": g.To.String(), "since": since, "found": stamp(g.First.At)},
				fmt.Sprintf("The gap goes from %s to %s. The image found it at %s.", g.First.From, g.To, stamp(g.First.At)), sentence)
		}
		if g.Dropped.To != r.seen {
			r.seen, r.release = g.Dropped.To, g.Dropped.To
			r.lastCheckpoint = time.Time{}
		}
	}
	r.releaseSpace(ctx)
}

// releaseSpace asks for checkpoints until Postgres has no file of the gap.
func (r *Runner) releaseSpace(ctx context.Context) {
	if r.release == (Segment{}) || r.Checkpoint == nil || r.Now().Sub(r.lastCheckpoint) < 15*time.Second {
		return
	}
	q, err := ReadQueue(r.WAL, r.Store.SegmentSize)
	if err != nil {
		return
	}
	waiting := q.First != (Segment{}) && q.First.String() <= r.release.String()
	if r.giveReserve() != nil {
		return
	}
	limited, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	err = r.Checkpoint(limited)
	r.lastCheckpoint = r.Now()
	if err == nil && !waiting {
		r.release = Segment{}
	}
}

// giveReserve deletes the reserve if the volume has almost no space. The record
// of a gap can fit without it, but a checkpoint writes files too, and Postgres
// stops with a PANIC if they do not fit. The volume can fill after the look of
// guard, so this is a new look. guard makes the reserve again later.
func (r *Runner) giveReserve() error {
	if r.Space == nil {
		return nil
	}
	if s, err := r.Space(); err == nil && !s.urgent() {
		return nil
	}
	if err := os.Remove(r.Store.reservePath()); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// newGap tells if the last backup does not protect the newest changes. While
// S3 is away, a new look at it has its own times.
func (r *Runner) newGap() bool {
	if r.gap || r.away || r.known.State != Usable {
		return false
	}
	j, err := r.Store.Read()
	return err == nil && j.NeedsFull(r.known.Backups)
}

// returned tells if S3 took a change file again after the last failure. Only
// this proves that an outage is over.
func (r *Runner) returned() bool {
	if r.failures == 0 && !r.away {
		return false
	}
	j, err := r.Store.Read()
	return err == nil && !j.Outage.running() && j.Outage.Until.After(r.lastFailure)
}

// Step looks at S3, and makes one backup if it is time. It returns when the
// next step is necessary. A request that waits gets its result here, or in a next
// step that comes immediately.
func (r *Runner) Step(ctx context.Context) time.Time {
	d := r.desk()
	d.start()
	r.blocked = false
	next := r.step(ctx)
	d.rest(next, r.failures > 0 || r.away || r.blocked)
	return next
}

func (r *Runner) step(ctx context.Context) time.Time {
	if r.returned() {
		r.failures = 0
	}
	before, err := r.Store.Read()
	if err != nil {
		return r.fail("The image cannot read its record of the change files.")
	}
	repository := r.Tool.inspect(ctx, r.Want)
	if ctx.Err() != nil {
		return time.Time{}
	}
	looked := r.Now()
	if repository.State == Unknown {
		r.Desk.miss()
		return r.unread("The image cannot read S3: ", repository.Failure)
	}
	r.known, r.away = repository, false
	needsFull, err := r.compare(before.Last)
	if err != nil {
		return r.fail("The image cannot write its record of the change files.")
	}
	r.Desk.see(repository, looked)
	if !needsFull {
		if next, ok := r.closeGap(ctx); !ok {
			return next
		}
		needsFull = r.damaged != ""
	}
	if needsFull && repository.State == Usable && !r.gap {
		r.gap = true
		r.say("changes_missing", message.ChangesMissing, nil)
	}

	plan := r.plan(needsFull)
	switch asked := r.planRequest(needsFull); {
	case asked.Job == Wait:
		if r.Desk.end(RequestRefused, "", asked.Reason) && !needsFull && !plan.At.IsZero() {
			// The other cases below have their own message.
			r.Report(message.BackupFailed, "The image does not make the requested backup, because "+asked.Reason+".")
		}
	case r.Desk.begin(plan.Job != Wait):
		plan = asked
	}
	kind := "incr"
	switch {
	case plan.Job == Wait && plan.At.IsZero():
		return r.fail("The image does not make a backup, because " + plan.Reason + ".")
	case plan.Job == Wait && needsFull:
		r.blocked = true
		// Without this message, nobody knows that the protection is not complete.
		r.say("backup_failed", message.BackupFailed, facts{"next": stamp(plan.At)}, "The image waits, because "+plan.Reason+".", "The next try is at "+stamp(plan.At)+".")
		return plan.At
	case plan.Job == Wait:
		r.tidy(ctx)
		return r.orCheck(plan.At)
	case plan.Job == Full:
		kind = "full"
	}
	o := r.Tool.Run(ctx, "backup", "--type="+kind)
	if ctx.Err() != nil {
		return time.Time{}
	}
	if o.failed() {
		return r.fail("The backup did not end: " + o.reason() + ".")
	}
	label, problem := r.confirm(ctx, repository)
	if ctx.Err() != nil {
		return time.Time{}
	}
	if problem != "" {
		return r.fail(problem)
	}
	r.failures, r.gap, r.damaged, r.tidied = 0, false, "", false
	r.Desk.list(r.known)
	r.Desk.end(RequestDone, label, "")
	r.say("backup_done", message.BackupDone, facts{"backup": label, "type": kind}, "The name of the backup is "+label+".")
	if next, ok := r.closeGap(ctx); !ok {
		return next
	}
	r.tidy(ctx)
	if plan := r.plan(false); plan.Job == Wait {
		return r.orCheck(plan.At)
	}
	return r.Now()
}

// tidy deletes old backups, and shows the result at the desk.
func (r *Runner) tidy(ctx context.Context) {
	r.deleteOld(ctx)
	if r.unproven != nil {
		r.Desk.miss()
		return
	}
	r.Desk.list(r.known)
}

// orCheck returns the time of the next check of a gap, if it is earlier.
func (r *Runner) orCheck(at time.Time) time.Time {
	if r.unsureUntil.After(r.Now()) && r.unsureUntil.Before(at) {
		return r.unsureUntil
	}
	return at
}

// closeGap closes the open gaps, if the tool can read all of the full backup
// after them. If it is not ok, the next step is necessary at the given time.
func (r *Runner) closeGap(ctx context.Context) (next time.Time, ok bool) {
	j, err := r.Store.Read()
	if err != nil {
		return r.fail("The image cannot read its record of the change files."), false
	}
	gap, open := j.open()
	full, covered := j.covering(r.known.Backups)
	if !open || !covered || full.Label == r.damaged || r.Now().Before(r.unsureUntil) {
		return time.Time{}, true
	}
	o := r.Tool.verify(ctx, full.Label)
	if ctx.Err() != nil {
		return time.Time{}, false
	}
	switch v := ParseVerify(o); {
	case v.proves(full.Label):
	case v.Damaged(full.Label):
		r.damaged, r.damagedAt = full.Label, r.Now()
		r.Desk.damage(full.Label)
		r.damagedTimes++
		return r.fail("The new full backup " + full.Label + " has damaged files."), false
	default:
		// The other backups must go on.
		r.unsureUntil = r.Now().Add(smallEvery)
		if o.failed() && classify(string(o.Stderr)).Retry() {
			r.unsureUntil = r.Now().Add(time.Hour)
		}
		r.say("backup_failed", message.BackupFailed, facts{"reason": "not confirmed", "next": stamp(r.unsureUntil)},
			"The backup tool did not confirm the new full backup "+full.Label+", so the gap stays open.", "The next check is at "+stamp(r.unsureUntil)+".")
		return time.Time{}, true
	}
	closed, err := r.Store.close(full)
	if err != nil {
		return r.fail("The image cannot write its record of the change files."), false
	}
	if !closed {
		// The check can take hours, and there is a new gap since then.
		return r.Now(), false
	}
	r.damagedTimes = 0
	// The backup is the first state after the gap that a restore can use.
	since, sentence := gap.First.begin()
	r.say("gap_closed", message.GapClosed, facts{"backup": full.Label, "from": gap.First.From.String(), "to": full.Last.String(), "since": since, "until": stamp(full.Stop)},
		"The backup is "+full.Label+".", fmt.Sprintf("The gap goes from %s to the end of this backup, %s at %s.", gap.First.From, full.Last, stamp(full.Stop)), sentence)
	return time.Time{}, true
}

func (r *Runner) plan(needsFull bool) Plan { return r.planAfter(r.failures, needsFull) }

func (r *Runner) planAfter(failures int, needsFull bool) Plan {
	// Two damaged backups, one after the other, are not an accident. More of
	// them do not help, and they cost much.
	if retry := r.damagedAt.Add(smallEvery); needsFull && r.damaged != "" && r.damagedTimes > 1 && r.Now().Before(retry) {
		return Plan{Wait, "two new full backups had damaged files", retry}
	}
	return Next(Facts{Repository: r.known, NeedsFull: needsFull, Failures: failures, LastFailure: r.lastFailure, Now: r.Now()})
}

// upToDate is the reason of the schedule when no backup is due. It is the only
// one that a request can replace. If the text changes, each request is refused.
const upToDate = "the backups are up to date"

// planRequest is the plan for a request of an operator. The pause after a
// failure does not count, because the operator can know that the problem is
// gone. All other rules protect the backups, so they stay.
func (r *Runner) planRequest(needsFull bool) Plan {
	plan := r.planAfter(0, needsFull)
	if plan.Job == Wait && plan.Reason == upToDate {
		return Plan{Incremental, "an operator asked for it", r.Now()}
	}
	return plan
}

// compare looks for the change files in S3 itself, and not in the answers to
// Postgres. "last" is the newest file from before the listing.
func (r *Runner) compare(last Segment) (needsFull bool, err error) {
	oldest := slices.IndexFunc(r.known.Backups, Backup.Good)
	if last != (Segment{}) && oldest >= 0 {
		stored := r.known.Files.Stored(r.known.ArchiveID)
		if err := r.Store.Verify(stored, r.known.Backups[oldest].First, last, r.Now()); err != nil {
			return false, err
		}
	}
	j, err := r.Store.Read()
	if err != nil {
		return false, err
	}
	return j.NeedsFull(r.known.Backups), nil
}

// confirm looks for the new backup in S3. The success of the tool is not a
// proof.
func (r *Runner) confirm(ctx context.Context, before Repository) (label, problem string) {
	r.known = r.Tool.inspect(ctx, r.Want)
	if r.known.State == Unknown {
		r.Desk.miss()
		return "", "The image cannot read the new backup: " + r.known.Failure.String() + "."
	}
	// The newest one is the last one.
	i := len(r.known.Backups) - 1
	if i < 0 || slices.ContainsFunc(before.Backups, func(old Backup) bool { return old.Label == r.known.Backups[i].Label }) {
		return "", "The new backup is not in S3."
	}
	b := r.known.Backups[i]
	if !b.Good() {
		return "", "The new backup is not correct: " + b.Problem + "."
	}
	// The tool uploads files before Postgres asks for them, so the journal can
	// be some files behind.
	for deadline := time.Now().Add(r.Arrival); ctx.Err() == nil; {
		j, err := r.Store.Read()
		if err == nil && j.reached(b.Last) && !j.NeedsFull(r.known.Backups) {
			return b.Label, ""
		}
		if time.Now().After(deadline) {
			break
		}
		wait(ctx, 100*time.Millisecond)
	}
	return "", "Postgres did not send all change files of the new backup."
}

// unread is the answer when S3 cannot be read. If S3 is only away, a look
// costs nothing, so the next one is soon, and the log does not repeat it.
func (r *Runner) unread(what string, f Failure) time.Time {
	if !f.Retry() {
		r.away = false
		return r.fail(what + f.String() + ".")
	}
	r.Desk.end(RequestFailed, "", what+f.String()+".")
	now := r.Now()
	if next := now.Add(time.Minute); r.away && now.Sub(r.awaySaid) < time.Hour {
		r.lastFailure = now
		return next
	}
	r.away, r.awaySaid, r.lastFailure = true, now, now
	r.say("backup_failed", message.BackupFailed, facts{"reason": f.String()}, what+f.String()+".", "The image looks at S3 each minute.")
	return now.Add(time.Minute)
}

// fail reports a problem, and returns the time of the next try.
func (r *Runner) fail(detail string) time.Time {
	r.Desk.end(RequestFailed, "", detail)
	r.failures++
	r.lastFailure = r.Now()
	next := r.lastFailure.Add(delay(r.failures))
	r.say("backup_failed", message.BackupFailed, facts{"reason": detail, "next": stamp(next)}, detail, "The next try is at "+stamp(next)+".")
	return next
}
