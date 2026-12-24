package scale

import (
	"fmt"
	"regexp"
	"time"
)

// These lines come from Postgres itself, so they do not depend on the image.
var (
	recoveryStarts = regexp.MustCompile(`(?m)^(\S+ \S+) (?:UTC|GMT) .*LOG:  starting (?:backup|archive|point-in-time) recovery`)
	recoveryEnds   = regexp.MustCompile(`(?m)^(\S+ \S+) (?:UTC|GMT) .*LOG:  archive recovery complete`)
)

// PhasesFromLog reads the transfer and the replay from the log of Postgres. The
// restore started at the given time. The log must use UTC.
func PhasesFromLog(log string, started time.Time) ([]Phase, error) {
	find := func(line *regexp.Regexp, after time.Time) (time.Time, error) {
		for _, found := range line.FindAllStringSubmatch(log, -1) {
			at, err := time.Parse("2006-01-02 15:04:05.999", found[1])
			if err != nil {
				return at, err
			}
			if !at.Before(after) {
				return at, nil
			}
		}
		return time.Time{}, fmt.Errorf("the log has no line %q after %v", line, after)
	}
	replay, err := find(recoveryStarts, started)
	if err != nil {
		return nil, err
	}
	end, err := find(recoveryEnds, replay)
	if err != nil {
		return nil, err
	}
	const source = "log of Postgres"
	return []Phase{
		{Name: PhaseTransfer, Start: started, End: replay, Source: source},
		{Name: PhaseReplay, Start: replay, End: end, Source: source},
	}, nil
}
