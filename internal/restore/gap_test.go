package restore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// waiting counts the pauses of an engine, and changes S3 in one of them.
type waiting struct {
	w      *world
	pauses int
	total  time.Duration
	heard  []Gap
}

func (x *waiting) engine(at int, change func()) *Engine {
	e := x.w.engine()
	e.OnGap = func(g Gap) { x.heard = append(x.heard, g) }
	e.Pause = func(ctx context.Context, d time.Duration) error {
		x.pauses++
		x.total += d
		if x.pauses == at {
			change()
		}
		return ctx.Err()
	}
	return e
}

// holed is a place that lost one change file near its end.
func holed(w *world) {
	w.own.archive = simple()
	w.own.archive.Files = without(w.own.archive.Files, name(1, 59))
}

// TestGapStays has a file that never arrives. Nothing starts, also if the
// customer starts the container many times.
func TestGapStays(t *testing.T) {
	w := newWorld(t)
	request := w.grant(Request{})
	holed(w)
	for range 2 {
		x := &waiting{w: w}
		w.calls = nil
		_, err := x.engine(0, nil).Run(t.Context(), request)
		var p *Problem
		if !errors.As(err, &p) || p.Reason != ReasonGap || p.Gap == nil || p.Gap.Missing != name(1, 59) || p.Gap.Safe != name(1, 58) {
			t.Fatalf("%v", err)
		}
		if x.pauses != gapLooks-1 || x.total != 2*time.Minute || len(x.heard) != 1 || x.heard[0] != *p.Gap {
			t.Errorf("%d pauses, %v, the customer heard %+v", x.pauses, x.total, x.heard)
		}
		if n := len(slices.DeleteFunc(slices.Clone(w.calls), func(c string) bool { return c != "own look" })); n != gapLooks {
			t.Errorf("%d looks at S3", n)
		}
		if slices.Contains(w.calls, "tool") || slices.Contains(w.calls, "owner") {
			t.Errorf("the restore began: %v", w.calls)
		}
		w.unchanged("gap")
	}
}

// TestGapFills has a file that is only late. The restore then has all changes.
func TestGapFills(t *testing.T) {
	w := newWorld(t)
	w.own.archive = simple()
	request := w.grant(Request{})
	holed(w)
	x := &waiting{w: w}
	r, err := x.engine(3, func() { w.own.archive = simple() }).Run(t.Context(), request)
	if err != nil || r.Plan.End != name(1, 60) || x.pauses != 3 || len(x.heard) != 1 {
		t.Errorf("%+v %v, %d pauses, %+v", r, err, x.pauses, x.heard)
	}
	// A complete place has no wait.
	w = newWorld(t)
	x = &waiting{w: w}
	if _, err := x.engine(0, nil).Run(t.Context(), w.grant(Request{})); err != nil || x.pauses != 0 || len(x.heard) != 0 {
		t.Errorf("%v, %d pauses", err, x.pauses)
	}
}

// TestGapAndOtherAnswers has the ways out of the wait.
func TestGapAndOtherAnswers(t *testing.T) {
	for title, c := range map[string]struct {
		change func(*world, context.CancelFunc)
		reason Reason
	}{
		"S3 fails":      {func(w *world, _ context.CancelFunc) { w.on["own look"] = fails }, ReasonUnreadable},
		"nothing there": {func(w *world, _ context.CancelFunc) { emptyOwn(w) }, ReasonNoBackup},
		"stop":          {func(w *world, cancel context.CancelFunc) { cancel() }, ""},
	} {
		w := newWorld(t)
		request := w.grant(Request{})
		holed(w)
		x := &waiting{w: w}
		ctx, cancel := context.WithCancel(t.Context())
		_, err := x.engine(2, func() { c.change(w, cancel) }).Run(ctx, request)
		cancel()
		if c.reason == "" && !errors.Is(err, context.Canceled) || c.reason != "" && reasonOf(err) != c.reason || x.pauses != 2 {
			t.Errorf("%s: %v, %d pauses", title, err, x.pauses)
		}
		w.unchanged(title)
	}
}

// TestMomentBeforeGap needs no wait, because Postgres proves the moment. If it
// does not, the answer names the gap.
func TestMomentBeforeGap(t *testing.T) {
	w := newWorld(t)
	holed(w)
	x := &waiting{w: w}
	if r, err := x.engine(0, nil).Run(t.Context(), w.grant(Request{Target: at(45)})); err != nil || x.pauses != 0 || !w.exists() {
		t.Errorf("%+v %v, %d pauses", r, err, x.pauses)
	}
	w = newWorld(t)
	holed(w)
	w.on["replay"] = func(context.Context) error { return problem(ReasonTooNew, "x") }
	if _, err := w.run(w.grant(Request{Target: at(58)})); reasonOf(err) != ReasonGap || !strings.Contains(err.Error(), name(1, 59)) || w.exists() {
		t.Errorf("%v", err)
	}
}

// TestLateChanges has files that arrive during the restore. The database does
// not have them, so it must not open as the newest data.
func TestLateChanges(t *testing.T) {
	add := func(numbers ...uint64) func(*world) {
		return func(w *world) {
			for _, n := range numbers {
				w.own.archive.Files = append(w.own.archive.Files, File{Name: name(1, n), At: at(150)})
			}
		}
	}
	for title, c := range map[string]struct {
		change func(*world)
		reason Reason
	}{
		"nothing":            {func(*world) {}, ""},
		"next file":          {add(61), ReasonMoved},
		"after a gap":        {add(62), ReasonMoved},
		"other timeline":     {func(w *world) { w.own.archive.Histories = []History{history(2, 150, "1\t0/01E80000\tx\n")} }, ReasonMoved},
		"backups are gone":   {func(w *world) { emptyOwn(w) }, ReasonMoved},
		"other database":     {func(w *world) { w.own.archive.SystemID = 8 }, ReasonMoved},
		"S3 does not answer": {func(w *world) { w.on["own look"] = fails }, ReasonUnreadable},
	} {
		w := newWorld(t)
		w.own.archive = simple()
		w.on["replay ended"] = func(context.Context) error { c.change(w); return nil }
		_, err := w.run(w.grant(Request{}))
		if reasonOf(err) != c.reason || w.exists() != (c.reason == "") {
			t.Errorf("%s: %v, exists %v", title, err, w.exists())
		}
		var p *Problem
		if errors.As(err, &p) && p.Gap != nil {
			t.Errorf("%s: the problem says that nothing changed yet", title)
		}
	}
	// Postgres already read a newer file, so it is not missing.
	w := newWorld(t)
	w.own.archive = simple()
	w.on["replay ended"] = func(context.Context) error { add(61)(w); return nil }
	w.change = func(e *Evidence) { e.LastFile = name(1, 61) }
	if _, err := w.run(w.grant(Request{})); err != nil {
		t.Error(err)
	}
	// A moment has its own proof.
	w = newWorld(t)
	w.own.archive = simple()
	w.on["replay ended"] = func(context.Context) error { add(61, 63)(w); return nil }
	if _, err := w.run(w.grant(Request{Target: at(45)})); err != nil {
		t.Error(err)
	}
}

// TestCopyOfWorkingSource has a source that writes during the copy. New files
// are normal there, but a gap at the end of the copy is not.
func TestCopyOfWorkingSource(t *testing.T) {
	for title, c := range map[string]struct {
		during []uint64
		filled bool
		reason Reason
		pauses int
	}{
		"goes on":           {[]uint64{61, 62}, false, "", 0},
		"file is late":      {[]uint64{62}, true, "", 1},
		"file is not there": {[]uint64{62}, false, ReasonGap, gapLooks - 1},
	} {
		w := newWorld(t)
		emptyOwn(w)
		x := &waiting{w: w}
		arrive := func(n uint64) {
			w.source.archive.Files = append(w.source.archive.Files, File{Name: name(1, n), At: at(150)})
		}
		w.on["replay ended"] = func(context.Context) error {
			for _, n := range c.during {
				arrive(n)
			}
			return nil
		}
		at := 0
		if c.filled {
			at = 1
		}
		_, err := x.engine(at, func() { arrive(61) }).Run(t.Context(), w.grant(Request{Source: &stage}))
		if reasonOf(err) != c.reason || w.exists() != (c.reason == "") || x.pauses != c.pauses {
			t.Errorf("%s: %v, exists %v, %d pauses", title, err, w.exists(), x.pauses)
		}
	}
}
