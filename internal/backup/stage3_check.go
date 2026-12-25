package backup

import "time"

// Check is a look at backups that already exist.
type Check int

const (
	CheckNone Check = iota
	// CheckList reads the history and the list of files, and no content.
	CheckList
	// CheckRead downloads the full repository. Nobody measured its cost, so it
	// runs only if someone asks for it and gives a limit.
	CheckRead
)

// Checks are all inputs of the schedule of checks.
type Checks struct {
	LastList, LastRead time.Time
	// ReadEvery and ReadLimit turn CheckRead on. Both are zero by default.
	ReadEvery time.Duration
	ReadLimit int64
	// Stored is the size of the repository, from Listing.Bytes. Zero means that
	// nobody knows it.
	Stored int64
	Now    time.Time
}

// NextCheck selects the next check.
func NextCheck(c Checks) Check {
	due := func(last time.Time, every time.Duration) bool {
		return last.After(c.Now.Add(clockError)) || !c.Now.Before(last.Add(every))
	}
	switch {
	case due(c.LastList, smallEvery):
		return CheckList
	case c.ReadEvery > 0 && c.Stored > 0 && c.Stored <= c.ReadLimit && due(c.LastRead, c.ReadEvery):
		return CheckRead
	}
	return CheckNone
}
