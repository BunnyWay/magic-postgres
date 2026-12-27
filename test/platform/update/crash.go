package update

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/crash"
)

// lateFiles is how many change files wait at the end of the long outage. Postgres ends one in each
// BACKUP_INTERVAL, so the outage is several times longer than this interval.
const lateFiles = 5

// Crash is one abrupt end of Postgres, and the rows of the app in the same pod.
type Crash struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
	// Cluster is the state in the files of the database after the end.
	Cluster string `json:"cluster"`
	// Confirmed is the list of the app, and Kept is what the database has after its next start,
	// up to the last confirmed row. The sums of both lists must be equal too.
	Confirmed int      `json:"confirmed"`
	Kept      int      `json:"kept"`
	Before    Revision `json:"before"`
	After     Revision `json:"after"`
}

// crashed ends Postgres with SIGKILL, and lets next start it again. The main program is frozen
// before that, so it cannot stop cleanly, start again, or send changes. Then no confirmed row
// may be missing.
func (d *Driver) crashed(ctx context.Context, name string, now *Revision, next func() error) error {
	end, err := crash.Script(now.SystemID)
	if err != nil {
		return base.Stop("the system ID of the database is not known")
	}
	c := Crash{Name: name, At: time.Now().UTC(), Before: *now}
	// Nobody sends the crash a second time. After a lost answer, the look decides.
	_, lost := d.ask(ctx, "crash", end)
	if err := d.until(ctx, d.Time.Ready, "proof of the crash", func() error {
		got, err := d.ask(ctx, "end of the database", crash.EndScript)
		if err != nil {
			return err
		}
		alive, err := strconv.Atoi(got["alive"])
		if err != nil {
			return platform.Plain("the number of the processes is not known")
		}
		// After a lost answer, the crash can still go on, so it looks again.
		if problems := crash.Problems(got["cluster"], got["supervisor"], alive); len(problems) > 0 {
			return platform.Plain("this was no crash: " + strings.Join(problems, "; "))
		}
		c.Cluster = got["cluster"]
		return nil
	}); err != nil {
		return errors.Join(lost, err)
	}
	var last, sum string
	if err := d.until(ctx, d.Time.Ready, "list of the app", func() (err error) {
		got, err := d.askIn(ctx, client, "confirmed rows", confirmedScript(now.Started))
		if err != nil {
			return err
		}
		if c.Confirmed, err = strconv.Atoi(got["confirmed"]); err != nil || c.Confirmed == 0 || !digits.MatchString(got["last"]) {
			return base.Stop("the app has no confirmed row from before the crash")
		}
		last, sum = got["last"], got["sum"]
		return nil
	}); err != nil {
		return err
	}
	if err := next(); err != nil {
		return err
	}
	if err := d.until(ctx, d.Time.Ready, "kept rows", func() error {
		got, err := d.ask(ctx, "kept rows", keptScript(c.Before.Started, last))
		if err != nil {
			return err
		}
		if c.Kept, err = strconv.Atoi(got["kept"]); err != nil || c.Kept != c.Confirmed || got["sum"] != sum {
			return base.Stop(fmt.Sprintf("CONFIRMED ROWS OF THE APP ARE LOST OR CHANGED: it had %d, and the database has %d", c.Confirmed, c.Kept))
		}
		return nil
	}); err != nil {
		return err
	}
	c.After = *now
	d.result.Crashes = append(d.result.Crashes, c)
	return nil
}

// restart ends Postgres, and lets the platform start the same container again on the same
// volume. during can act before the proof of the new start.
func (d *Driver) restart(ctx context.Context, name string, now Revision, during func() error) (Revision, error) {
	before := now
	err := d.crashed(ctx, name, &now, func() error {
		// The end of the container also ends this connection, so only the new start is a proof.
		_, lost := d.ask(ctx, "end of the container", crash.RestartScript)
		if during != nil {
			if err := during(); err != nil {
				return errors.Join(lost, err)
			}
		}
		if err := d.until(ctx, d.Time.Ready, "new start of the database", func() (err error) {
			if err = d.live(ctx); err != nil {
				return err
			}
			if now, err = d.look(ctx, before.Rows); err != nil {
				return err
			}
			switch {
			case now.SystemID != before.SystemID || now.Volume != before.Volume:
				return errOther
			case now.Build != before.Build:
				return base.Stop("a different image runs after the crash")
			case now.Started <= before.Started:
				return platform.Plain("the database did not start again")
			}
			return nil
		}); err != nil {
			return errors.Join(lost, err)
		}
		d.started(ctx, name)
		return nil
	})
	return now, err
}

// waitNeedle is the message of a start that waits for S3.
var waitNeedle = [2]string{"MP305", "[magic] WARNING MP305:"}

// waiting counts the starts in the present pod that waited for S3.
func (d *Driver) waiting(ctx context.Context) (n int, err error) {
	args := d.logArgs(waitNeedle[0])
	reply, err := d.Call(ctx, base.EmptyDir, d.Time.Call, args, "api GET <log with MP305>")
	if err != nil {
		return 0, err
	}
	var any struct{ Items []struct{} }
	if reply.Code != 0 || json.Unmarshal(reply.Out, &any, json.MatchCaseInsensitiveNames(true)) != nil {
		return 0, platform.Plain("the log has no answer")
	}
	for _, e := range events(reply.Out, waitNeedle) {
		if e.Pod == d.Book.App.Pod {
			n++
		}
	}
	return n, nil
}

// waits proves that the image started in the present pod after the first ones, and that it waits.
func (d *Driver) waits(ctx context.Context, before int) error {
	if err := d.live(ctx); err != nil {
		return err
	}
	n, err := d.waiting(ctx)
	if err == nil && n <= before {
		err = platform.Plain("the image does not say that it waits for S3")
	}
	return err
}
