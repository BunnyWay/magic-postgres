package backup

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// afterBackup is the pause between a backup that an operator asked for and
	// the next request. Each backup has a cost, and nothing deletes it.
	afterBackup = 10 * time.Minute
	// afterFailure is the pause after a request without a backup. It is the same
	// as the first pause of the schedule.
	afterFailure = time.Minute
)

// Desk is where an operator asks for a backup, and reads the state of the
// backups. The schedule makes the backup, so there is never a second one at the
// same time. All methods can run in parallel, and none of them waits for S3.
//
// The zero value is ready, and refuses requests until the schedule works. The
// desk forgets everything after a restart.
type Desk struct {
	lock sync.Mutex
	// runner is nil if no schedule works.
	runner *Runner

	request Request
	// pause is the end of the pause after the last request.
	pause time.Time
	// busy tells if the tool makes a backup now.
	busy bool

	look   Look
	looked time.Time
	// backups are from the last complete list. damaged has the full backups with
	// wrong content, which a list cannot show.
	backups []Backup
	damaged []string

	work   Work
	failed bool
	next   time.Time
}

// Asked is the answer to a request.
type Asked int

const (
	// NotReady means that no schedule works, so nobody took the request.
	NotReady Asked = iota
	// Accepted means that the schedule has the request. It says nothing about the
	// backup.
	Accepted
	// AlreadyWaiting and AlreadyRunning add nothing.
	AlreadyWaiting
	AlreadyRunning
	// TooSoon means that the pause after the last request did not end.
	TooSoon
)

// RequestState tells what happened to a request.
type RequestState int

const (
	NoRequest RequestState = iota
	RequestWaiting
	// RequestRunning means that the tool makes the backup.
	RequestRunning
	// RequestDone means that the new backup is in S3, without a known problem.
	RequestDone
	RequestFailed
	// RequestRefused means that a rule of the schedule does not permit a backup.
	RequestRefused
	RequestCancelled
	// RequestStopped means that the schedule stopped first.
	RequestStopped
)

// Request is the last request of an operator.
type Request struct {
	// ID is zero if there is no request.
	ID    int
	State RequestState
	// Started is zero if the tool never started the backup.
	Asked, Started, Ended time.Time
	// Label is the new backup, only for RequestDone.
	Label string
	// Reason is for RequestFailed and RequestRefused. It has no text of the tool.
	Reason string
}

// Look is the result of the last look at S3.
type Look int

const (
	LookNone Look = iota
	// LookComplete means that S3 has backups of this database, or none, and that
	// the image compared the list with its record.
	LookComplete
	// LookFailed means that S3 did not answer, or has a different database.
	LookFailed
)

// Work is what the schedule does.
type Work int

const (
	WorkUnknown Work = iota
	WorkIdle
	// WorkRunning is a look at S3, a backup, or a check.
	WorkRunning
)

// Snapshot is what the image knows at one moment. Nobody changes it later.
type Snapshot struct {
	Taken   time.Time
	Request Request

	Look Look
	// Looked is the end of the last complete look, by the clock of the image. It
	// stays after a failed look. The date of a file in S3 has no effect on it.
	Looked time.Time
	// Last and Oldest are the newest and the oldest backup without a known
	// problem, from the last complete look. They are empty if there is none.
	Last, Oldest Backup

	Work Work
	// Failed tells that the last complete try failed, also during a new one.
	Failed bool
	Next   time.Time

	Uploads Uploads
	Gaps    Gaps
}

// Uploads are the change files that wait on the volume.
type Uploads struct {
	Known, Late bool
	Queue       Queue
}

// Gaps are the changes that are missing in S3.
type Gaps struct {
	// Proven means that a full backup of the last list has all changes after it.
	Proven bool
	// Open means that no checked full backup came after a gap.
	Open bool
	List []Gap
}

// RunWith is Run with a desk for the operator.
func (s *Service) RunWith(ctx context.Context, d *Desk) {
	r := s.runner()
	r.Desk = d
	r.Run(ctx)
}

// Ask gives a request to the schedule, and returns the last request. The
// schedule looks for requests each second.
func (d *Desk) Ask() (Asked, Request) {
	d.lock.Lock()
	defer d.lock.Unlock()
	switch {
	case d.runner == nil:
		return NotReady, d.request
	case d.request.State == RequestWaiting:
		return AlreadyWaiting, d.request
	case d.busy:
		return AlreadyRunning, d.request
	case d.runner.Now().Before(d.pause):
		return TooSoon, d.request
	}
	d.request = Request{ID: d.request.ID + 1, State: RequestWaiting, Asked: d.runner.Now()}
	return Accepted, d.request
}

// Cancel takes a request back. It is false if this request does not wait any
// more: a backup that started goes on.
func (d *Desk) Cancel(id int) bool {
	d.lock.Lock()
	defer d.lock.Unlock()
	if d.request.State != RequestWaiting || d.request.ID != id {
		return false
	}
	d.request.State, d.request.Ended = RequestCancelled, d.runner.Now()
	return true
}

// Snapshot reads the volume, but not S3.
func (d *Desk) Snapshot() Snapshot {
	d.lock.Lock()
	s := Snapshot{
		Taken: time.Now(), Request: d.request, Look: d.look, Looked: d.looked,
		Work: d.work, Failed: d.failed, Next: d.next,
	}
	r, backups := d.runner, slices.Clone(d.backups)
	for i, b := range backups {
		if slices.ContainsFunc(d.damaged, func(full string) bool { return b.Label == full || strings.HasPrefix(b.Label, full+"_") }) {
			backups[i].Problem = "its content is damaged"
		}
	}
	d.lock.Unlock()

	for _, b := range backups {
		if b.Good() {
			if s.Oldest.Label == "" {
				s.Oldest = b
			}
			s.Last = b
		}
	}
	if r == nil {
		return s
	}
	s.Taken = r.Now()
	// The order is important. The image records a gap before the files leave the
	// queue, so the record must be newer than the queue.
	if q, err := ReadQueue(r.WAL, r.Store.SegmentSize); err == nil {
		s.Uploads = Uploads{Known: true, Late: q.late(s.Taken), Queue: q}
	}
	if j, err := r.Store.Read(); err == nil {
		_, open := j.open()
		s.Gaps = Gaps{Proven: s.Look != LookNone && !j.NeedsFull(backups), Open: open, List: j.Gaps}
	}
	return s
}

// The other methods are for the schedule.

func (d *Desk) change(do func()) {
	d.lock.Lock()
	defer d.lock.Unlock()
	do()
}

func (d *Desk) open(r *Runner) { d.change(func() { d.runner = r }) }

// close ends a request that has no result. Nothing here is a fact any more, if
// it needs a schedule.
func (d *Desk) close() {
	d.end(RequestStopped, "", "")
	d.change(func() { d.runner, d.work, d.next = nil, WorkUnknown, time.Time{} })
}

func (d *Desk) waiting() (yes bool) {
	d.change(func() { yes = d.request.State == RequestWaiting })
	return yes
}

// begin is the last step before a backup. After it, nobody can take the request
// back. "due" means that the backup is necessary without a request too. If it
// is false, there must be no backup.
func (d *Desk) begin(due bool) (yes bool) {
	d.change(func() {
		asked := d.request.State == RequestWaiting
		if asked {
			d.request.State, d.request.Started = RequestRunning, d.runner.Now()
		}
		yes = asked || due
		d.busy = d.busy || yes
	})
	return yes
}

// end gives a request its result, and is false if there is no open one.
func (d *Desk) end(state RequestState, label, reason string) (yes bool) {
	d.change(func() {
		d.busy = false
		if yes = d.request.State == RequestWaiting || d.request.State == RequestRunning; !yes {
			return
		}
		d.request.State, d.request.Label, d.request.Reason = state, label, reason
		if d.runner == nil {
			return
		}
		d.request.Ended = d.runner.Now()
		d.pause = d.request.Ended.Add(afterFailure)
		if state == RequestDone {
			d.pause = d.request.Ended.Add(afterBackup)
		}
	})
	return yes
}

func (d *Desk) start() { d.change(func() { d.work = WorkRunning }) }

func (d *Desk) rest(next time.Time, failed bool) {
	d.change(func() { d.work, d.next, d.failed = WorkIdle, next, failed })
}

// see takes a complete list, after the image compared it with its record.
func (d *Desk) see(r Repository, at time.Time) {
	switch {
	case r.State == Usable, r.State == Empty, r.State == Incomplete && r.SystemID != 0:
		d.change(func() { d.look, d.looked, d.backups = LookComplete, at, slices.Clone(r.Backups) })
	default:
		d.miss()
	}
}

// list takes the backups after a change of the image itself. The image did not
// compare this list with its record, so the time of the look stays.
func (d *Desk) list(r Repository) { d.change(func() { d.backups = slices.Clone(r.Backups) }) }

// miss is for a look without a list of this database.
func (d *Desk) miss() { d.change(func() { d.look = LookFailed }) }

func (d *Desk) damage(full string) { d.change(func() { d.damaged = append(d.damaged, full) }) }
