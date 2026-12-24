package restore

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Gap is a change file that is missing, although S3 proves that there were
// later changes. Postgres ends quietly at such a file.
type Gap struct {
	// Missing is the first change file that a restore cannot use.
	Missing string
	// Later is the number of files that S3 has from there on, and Last the
	// newest one. A backup or a timeline can prove later changes without a file.
	Later int
	Last  string
	// Safe is the last change file before the gap, and Received is when S3 got
	// it. This is not the time of a commit: the changes in the file are older.
	// Safe is empty if the backup itself is not complete.
	Safe     string
	Received time.Time
}

const (
	// gapLooks and gapPause limit how long a restore waits for a file that is
	// still on its way. The time is not a proof: if the file does not arrive,
	// there is no restore.
	gapLooks = 13
	gapPause = 10 * time.Second
)

// problem says that a gap stops the restore, before anything changed.
func (g Gap) problem(r Reason) error {
	return &Problem{Reason: r, Detail: "the change file " + g.Missing + " is missing, and there were later changes", Gap: &g}
}

// settled makes the plan. If there is a gap, the missing file can still be on
// its way, for example from parallel uploads. So the engine reads the complete
// list again, some times. The last answer counts.
func (e *Engine) settled(ctx context.Context, from Repository, target time.Time) (Plan, error) {
	for looks := 1; ; looks++ {
		archive, err := look(ctx, from)
		if err != nil {
			return Plan{}, err
		}
		p, err := choose(archive, e.Major, target, e.now())
		var found *Problem
		if !errors.As(err, &found) || found.Gap == nil || looks == gapLooks {
			return p, err
		}
		if looks == 1 && e.OnGap != nil {
			e.OnGap(*found.Gap)
		}
		if err := e.pause(ctx); err != nil {
			return Plan{}, err
		}
	}
}

// current looks at S3 again after the replay, which can take hours. "last" is
// the last change file that Postgres received.
//
// The own place must not have anything newer: the database would open without
// it. A different database can go on, so a copy ends somewhere. But it must not
// end at a gap.
func (e *Engine) current(ctx context.Context, p Plan, last string) error {
	if !p.Target.IsZero() {
		return nil
	}
	from := e.Own
	if p.Kind == Copy {
		from = e.Source
	}
	end, err := parseSegment(last)
	if err != nil {
		return because(ReasonEvidence, "Postgres names no change file", err)
	}
	n, _ := end.number(p.SegmentSize)
	for looks := 1; ; looks++ {
		a, err := look(ctx, from)
		if err != nil {
			return err
		}
		if a.State != Usable || a.SystemID != p.SystemID {
			return problem(ReasonMoved, "the backups of this database are not there now")
		}
		stored, err := index(a.Files, p.SegmentSize)
		if err != nil {
			return err
		}
		later, newest := stored.from(p.Timeline, n+1)
		if p.Kind == Newest {
			if later > 0 {
				return problem(ReasonMoved, "S3 has the change file "+segmentAt(p.Timeline, newest, p.SegmentSize).String()+" now, and the last one in the restore is "+last)
			}
			t, err := readHistories(a.Histories)
			if err != nil {
				return err
			}
			for id := range stored {
				t.highest = max(t.highest, id)
			}
			if t.highest > p.Highest {
				return problem(ReasonMoved, fmt.Sprintf("S3 has the new timeline %d", t.highest))
			}
			return nil
		}
		if later == 0 || stored[p.Timeline][n+1].usable {
			return nil
		}
		if looks == gapLooks {
			return problem(ReasonGap, "the change file "+segmentAt(p.Timeline, n+1, p.SegmentSize).String()+" is missing, and there are later ones")
		}
		if err := e.pause(ctx); err != nil {
			return err
		}
	}
}

func (e *Engine) pause(ctx context.Context) error {
	if e.Pause != nil {
		return errors.Join(e.Pause(ctx, gapPause), ctx.Err())
	}
	select {
	case <-ctx.Done():
	case <-time.After(gapPause):
	}
	return ctx.Err()
}
