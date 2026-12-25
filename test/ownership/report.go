package ownership

import (
	"fmt"
	"slices"
	"strings"
)

// The checks of one run.
const (
	// CheckCreate: a second create of the same object fails, and changes nothing.
	CheckCreate = "create"
	// CheckCreateRace: exactly one of several parallel creates succeeds.
	CheckCreateRace = "create-race"
	// CheckUpdate: a write with an old ETag fails, and changes nothing.
	CheckUpdate = "update"
	// CheckUpdateRace: exactly one of several parallel updates succeeds.
	CheckUpdateRace = "update-race"
	// CheckRead: a new client immediately reads the last write.
	CheckRead = "read"
	// CheckList: a new client immediately lists each object once, over pages.
	CheckList = "list"
)

var required = []string{CheckCreate, CheckCreateRace, CheckUpdate, CheckUpdateRace, CheckRead, CheckList}

// Verdict is the result of one check. Only Pass is good.
type Verdict int

const (
	// Inconclusive is the zero value.
	Inconclusive Verdict = iota
	Pass
	Fail
	NotSupported
)

func (v Verdict) String() string {
	switch v {
	case Pass:
		return "pass"
	case Fail:
		return "FAIL"
	case NotSupported:
		return "NOT SUPPORTED"
	}
	return "INCONCLUSIVE"
}

// Check is the result of one check. It has only fixed texts and numbers.
type Check struct {
	Name    string
	Verdict Verdict
	Reason  string
	// Status is the HTTP status of the request that decided, or 0.
	Status int
	// Overlap is, for a race, the smallest number of requests that were on
	// their way together with the winner. It includes the winner.
	Overlap int
}

// CleanupState says what is left in the zone.
type CleanupState int

const (
	// CleanupIncomplete is the zero value: objects are left, or can be left.
	CleanupIncomplete CleanupState = iota
	// CleanupUncertain: the list is empty, but a write with an unknown outcome
	// can still arrive.
	CleanupUncertain
	Clean
)

func (s CleanupState) String() string {
	switch s {
	case Clean:
		return "clean"
	case CleanupUncertain:
		return "UNCERTAIN"
	}
	return "INCOMPLETE"
}

// Cleanup is the end of a run.
type Cleanup struct {
	State CleanupState
	// Recheck names the objects of this run that exist or can still appear.
	Recheck []string
	// Foreign counts objects under the prefix that this run did not write. The
	// run never deletes them.
	Foreign int
}

// Report is the result of one run.
type Report struct {
	// Prefix starts the name of each object of the run.
	Prefix   string
	Checks   []Check
	Cleanup  Cleanup
	Requests int
}

// Observed returns true if this run saw each required behaviour once, and
// removed its objects. It is no permission to use S3 as a lock.
func (r Report) Observed() bool {
	if len(r.Checks) != len(required) || r.Cleanup.State != Clean {
		return false
	}
	for _, name := range required {
		if !slices.ContainsFunc(r.Checks, func(c Check) bool { return c.Name == name && c.Verdict == Pass }) {
			return false
		}
	}
	return true
}

// String never contains the endpoint, the zone, the key, or a text of S3.
func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "run %s: %d requests\n", r.Prefix, r.Requests)
	for _, c := range r.Checks {
		fmt.Fprintf(&b, "%-12s %s", c.Name, c.Verdict)
		if c.Overlap > 0 {
			fmt.Fprintf(&b, ", %d together", c.Overlap)
		}
		if c.Reason != "" {
			fmt.Fprintf(&b, ": %s", c.Reason)
		}
		if c.Status != 0 {
			fmt.Fprintf(&b, " (HTTP %d)", c.Status)
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "%-12s %s, %d foreign objects\n", "cleanup", r.Cleanup.State, r.Cleanup.Foreign)
	for _, key := range r.Cleanup.Recheck {
		fmt.Fprintf(&b, "  check again: %s\n", key)
	}
	fmt.Fprintf(&b, "all observed: %t\n", r.Observed())
	b.WriteString("This is one observation. It is not a guarantee, not a lock, and not a fence.\n")
	return b.String()
}
