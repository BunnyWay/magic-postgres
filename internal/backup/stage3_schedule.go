package backup

import "time"

const (
	fullEvery  = 7 * 24 * time.Hour
	smallEvery = 24 * time.Hour
	// clockError is a normal difference between two clocks.
	clockError = 5 * time.Minute
)

// Job is the next work of the schedule.
type Job int

const (
	Wait Job = iota
	Full
	Incremental
)

// Facts are all inputs of the schedule. The history comes from the repository,
// so a new volume or a missed time does not change the rules.
type Facts struct {
	Repository Repository
	// NeedsFull comes from Journal.
	NeedsFull bool
	// Failures counts the failed tries after the last good one.
	Failures    int
	LastFailure time.Time
	Now         time.Time
}

// Plan is the decision. At is the time to decide again. It is zero if time
// alone changes nothing.
type Plan struct {
	Job    Job
	Reason string
	At     time.Time
}

// Next selects the next backup.
func Next(f Facts) Plan {
	switch f.Repository.State {
	case Empty, Incomplete, Usable:
	default:
		return Plan{Wait, "the repository is not safe to write to: " + f.Repository.State.String(), time.Time{}}
	}
	if retry := f.LastFailure.Add(delay(f.Failures)); f.Failures > 0 && !f.LastFailure.After(f.Now) && retry.After(f.Now) {
		return Plan{Wait, "the last backup failed", retry}
	}

	var newest, newestFull, goodFull *Backup
	for i := range f.Repository.Backups {
		b := &f.Repository.Backups[i]
		if newest == nil || !b.Start.Before(newest.Start) {
			newest = b
		}
		if b.Full() && (newestFull == nil || !b.Start.Before(newestFull.Start)) {
			newestFull = b
		}
		if b.Full() && b.Good() && (goodFull == nil || !b.Start.Before(goodFull.Start)) {
			goodFull = b
		}
	}
	if newest != nil && newest.Start.After(f.Now.Add(clockError)) {
		return Plan{Wait, "the newest backup is in the future, so the clock is wrong", newest.Start}
	}

	reason := ""
	switch {
	case goodFull == nil:
		reason = "there is no good full backup"
	case f.NeedsFull:
		reason = "change files are missing after the last full backup"
	case !newest.Good():
		reason = "the newest backup is damaged"
	case !f.Now.Before(goodFull.Start.Add(fullEvery)):
		reason = "the last full backup is a week old"
	}
	if reason != "" {
		// Damaged data gives a damaged backup each time.
		if newestFull != nil && newestFull.Problem == damagedData && f.Now.Before(newestFull.Start.Add(smallEvery)) {
			return Plan{Wait, "the database has damaged data, so the newest full backup has it too", newestFull.Start.Add(smallEvery)}
		}
		return Plan{Full, reason, f.Now}
	}
	due := newest.Start.Add(smallEvery)
	if !f.Now.Before(due) {
		return Plan{Incremental, "the last backup is a day old", f.Now}
	}
	if full := goodFull.Start.Add(fullEvery); full.Before(due) {
		due = full
	}
	return Plan{Wait, "the backups are up to date", due}
}

// delay is the time between two tries: one minute, and up to one hour.
func delay(failures int) time.Duration {
	d := time.Minute
	for ; failures > 1 && d < time.Hour; failures-- {
		d *= 2
	}
	return min(d, time.Hour)
}
