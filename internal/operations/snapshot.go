package operations

import (
	"time"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/control"
)

// Each table has the values that say something. All others stay unknown.
var (
	looks = map[backup.Look]control.StorageState{
		backup.LookComplete: control.StorageVerified, backup.LookFailed: control.StorageUnreadable,
	}
	requests = map[backup.RequestState]control.RequestState{
		backup.NoRequest: control.RequestNone, backup.RequestWaiting: control.RequestWaiting, backup.RequestRunning: control.RequestRunning,
		backup.RequestDone: control.RequestDone, backup.RequestFailed: control.RequestFailed, backup.RequestRefused: control.RequestRefused,
		backup.RequestCancelled: control.RequestCancelled, backup.RequestStopped: control.RequestStopped,
	}
)

func moment(t time.Time) control.Moment { return control.Moment{Time: t} }

// fill adds what the backups know.
func fill(to *control.Status, s backup.Snapshot) {
	to.Taken, to.Backups = moment(s.Taken), control.BackupsOn
	to.Storage = control.Storage{State: looks[s.Look], Looked: moment(s.Looked)}
	to.Last, to.Oldest = control.Last{State: control.LastNone}, control.Oldest{State: control.OldestNone}
	if s.Last.Label != "" {
		to.Last = control.Last{State: control.LastGood, Backup: s.Last.Label, Ended: moment(s.Last.Stop)}
	}
	if s.Oldest.Label != "" {
		to.Oldest = control.Oldest{State: control.OldestKnown, Backup: s.Oldest.Label, At: moment(s.Oldest.Stop)}
	}
	to.Job = control.Job{State: job(s), Failed: s.Failed, Next: moment(s.Next)}
	q := s.Request
	to.Request = control.Request{State: requests[q.State], Ran: !q.Started.IsZero(), Asked: moment(q.Asked), Ended: moment(q.Ended), Backup: q.Label}
	to.Changes = control.Changes{}
	if s.Uploads.Known {
		to.Changes = control.Changes{State: control.ChangesCurrent, Files: s.Uploads.Queue.Files, Oldest: moment(s.Uploads.Queue.Oldest)}
	}
	if s.Uploads.Late {
		to.Changes.State = control.ChangesLate
	}
	to.Gaps = gaps(s.Gaps)
}

func job(s backup.Snapshot) control.JobState {
	switch {
	case s.Work == backup.WorkRunning:
		return control.JobRunning
	case s.Work == backup.WorkUnknown:
		return control.JobUnknown
	case s.Failed:
		return control.JobFailed
	case s.Request.State == backup.RequestWaiting:
		return control.JobWaiting
	}
	return control.JobIdle
}

func gaps(g backup.Gaps) (to control.Gaps) {
	switch {
	case g.Open:
		to.State = control.GapsOpen
	case !g.Proven:
		to.State = control.GapsUnknown
	case len(g.List) > 0:
		to.State = control.GapsClosed
	default:
		to.State = control.GapsNone
	}
	for _, x := range g.List {
		to.List = append(to.List, control.Gap{From: x.From.String(), To: x.To.String(), Since: moment(x.Since), Found: moment(x.At), Open: x.Closed == ""})
	}
	return to
}
