package recoveryguard

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

const nativeRun = "native"

// goodRuns are the good runs of both commands. The others are the groups of the restore.
var goodRuns = append([]string{"run", nativeRun}, GroupNames...)

// good prepares a good run. do does it, and returns its result and the state of its cleanup.
func good(t *testing.T, name string) (f *fake, d *Driver, do func() (result, cleanup string, err error)) {
	var r *Restore
	switch name {
	case "run":
		f = newFake()
		d = driver(f)
		return f, d, func() (string, string, error) {
			s, err := d.Run(t.Context(), root(t), config())
			return s.Result, s.Cleanup, err
		}
	case nativeRun:
		of := newNativeFake("")
		n := native(of)
		return of.fake, n.Driver, func() (string, string, error) {
			s, err := n.Run(t.Context(), root(t), config())
			return s.Result, s.Cleanup, err
		}
	case groupDeletion:
		f, r = deletionRun(t, "")
	case groupUnclear:
		f, r = unclearRun(t, "")
	default:
		of := newRestoreFake("")
		f, r = of.fake, restore(of, name)
	}
	return f, r.Driver, func() (string, string, error) {
		s, err := r.Run(t.Context(), root(t), config())
		return s.Result, s.Cleanup, err
	}
}

// expected is what a run does for a common fault of the account.
type expected struct {
	want string // The text in the error of the run. Without it, the run passes.
	open bool   // The cleanup has no proof, so the run stays open.
	// again is the command that the cleanup of a passed run sends one more time.
	again   string
	only    string             // The tool sends no other command.
	foreign bool               // The account has one more foreign zone, and one more foreign app for each app.
	unseen  string             // Why the run passes although an answer has a secret.
	tests   []func(*testing.T) // These tests of the tool plant the fault.
	not     string             // Why the run cannot have the fault.
}

const oneDeployment = "the run deploys each app only one time"

// common is the same for all runs, and special has the differences.
var (
	common = map[string]expected{
		"public":                    {want: "no endpoint"},
		"pull zone":                 {want: "no pull zone"},
		"second app":                {not: oneDeployment},
		"other name of the app":     {want: "do not belong together", open: true},
		"other name of the zone":    {want: "do not belong together", open: true},
		"volume stays attached":     {want: "still attached"},
		"lost creation of the app":  {want: "no answer"},
		"lost creation of the zone": {want: "no answer"},
		"lost stop":                 {want: "no answer"},
		"lost deletion of the app":  {again: "apps list"},
		"lost deletion of the zone": {again: "storage zones list"},
		"app stays":                 {want: "NOT REMOVED: app", open: true},
		"zone stays":                {want: "NOT REMOVED: zone", open: true},
		"404 for a different app":   {want: "does not say that the app is gone", open: true},
		"volume stays":              {want: "the volume still exists", open: true},
		"second volume":             {want: "second or a different volume", open: true},
		"new volume":                {not: oneDeployment},
		"stop at each command":      {tests: []func(*testing.T){TestInterrupted, TestNativeInterrupted, TestRestoreInterrupted, TestDeletionInterrupted}},
		"killed, then cleanup":      {tests: []func(*testing.T){TestKilled, TestRestoreKilled, TestDeletionKilled}},
		"too many open runs":        {tests: []func(*testing.T){TestReserve}}, // All runs reserve their folders there.
		"foreign names":             {foreign: true},
		"secret in an answer":       {want: "unknown line"},
		"other version":             {want: "does not have the version", only: "--version"},
	}
	special = map[string]map[string]expected{
		nativeRun: {"secret in an answer": {unseen: "the run only looks for fixed lines in the status, and saves no answer of a container"}},
		groupInterrupted: { // It starts the source and the restored app again.
			"second app": {want: "no stable refusal"}, // The cleanup finds the second app, and removes both.
			"new volume": {want: "second or a different volume", open: true},
		},
		groupUnclear: {
			"secret in an answer":      {not: "the run sends no commands to the container"},
			"lost creation of the app": {not: "TestUnclear checks the app after a lost deploy response"},
		},
	}
)

// TestCommonFaults does the complete list of the common faults on each good run.
func TestCommonFaults(t *testing.T) {
	for _, name := range goodRuns {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			table := maps.Clone(common)
			maps.Copy(table, special[name])
			commonFaults(t, name, table)
		})
	}
}

func commonFaults(t *testing.T, name string, table map[string]expected) {
	normal, _, do := good(t, name)
	if _, _, err := do(); err != nil {
		t.Fatal(err)
	}
	standin.Each(t, table, func(t *testing.T, x standin.Fault, e expected) {
		switch {
		case x.Own != (len(e.tests) > 0):
			t.Fatal("a test of the tool must plant exactly the faults that the account cannot plant")
		case x.Own:
			t.Skip("a different test of this tool has it")
		case e.not != "":
			t.Skip(e.not)
		}
		t.Parallel()
		f, d, do := good(t, name)
		x.Plant(f.Account)
		var mu sync.Mutex // The group load works in several sessions.
		var shown strings.Builder
		d.Log = func(line string) {
			mu.Lock()
			defer mu.Unlock()
			shown.WriteString(line + "\n")
		}
		if e.want != "" {
			d.Time.Ready, d.Time.Poll = short, 10*time.Millisecond // Some of these runs look until a limit.
		}
		if e.open || e.only != "" {
			d.Time.Gone = short / 5
		}
		answers := &witness{CLI: d.CLI}
		if e.unseen != "" {
			d.CLI = answers
		}
		result, cleanup, err := do()
		fmt.Fprint(&shown, err)
		if text := shown.String(); strings.Contains(text, hunter) || strings.Contains(text, fakeKey) || d.leaks(text) {
			t.Error("the error or the log shows a secret")
		}
		switch {
		case e.want != "":
			if err == nil || result != "fail" || !strings.Contains(err.Error(), e.want) || e.open != (cleanup == "incomplete") {
				t.Fatalf("%s, cleanup %s: %v", result, cleanup, err)
			}
		case err != nil || result != "pass" || cleanup != "complete":
			t.Fatalf("%s, cleanup %s: %v", result, cleanup, err)
		case e.again != "":
			if n, usual := sent(inCleanup(f), e.again), sent(inCleanup(normal), e.again); f.Lose != "" || n != usual+1 {
				t.Errorf("%s: %d times in the cleanup, and %d without the fault", e.again, n, usual)
			}
		case e.foreign && len(f.Foreign) != len(normal.Foreign)+len(d.units)+1, e.unseen != "" && !answers.secret, !e.foreign && e.unseen == "":
			t.Error("nothing shows the fault")
		}
		if e.only != "" && slices.ContainsFunc(f.Calls, func(call string) bool { return call != e.only }) {
			t.Errorf("more than %s: %q", e.only, f.Calls)
		}
		for _, command := range []string{"apps deploy", "storage zones create"} {
			if sent(f.Calls, command) > sent(normal.Calls, command) {
				t.Errorf("a creation repeats: %s", command)
			}
		}
		if !e.open {
			clean(t, f, d)
			return
		}
		if !slices.ContainsFunc(d.units, func(u *unit) bool {
			l, err := base.Load[Record](u.dir)
			return err == nil && !l.Closed
		}) {
			t.Error("all ledgers are closed")
		}
		safe(t, f, d)
	})
}

// witness sees if an answer has the secret of the account.
type witness struct {
	base.CLI
	secret bool
}

func (w *witness) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	reply, err := w.CLI.Run(ctx, dir, args)
	w.secret = w.secret || strings.Contains(string(reply.Out), "leaked=")
	return reply, err
}

// sent is how often the calls have a command.
func sent(calls []string, command string) (n int) {
	for _, call := range calls {
		if strings.HasPrefix(call, command+" ") {
			n++
		}
	}
	return n
}

// inCleanup has the calls from the first deletion on. Before it, the number of looks can change.
func inCleanup(f *fake) []string {
	return f.Calls[max(0, slices.IndexFunc(f.Calls, func(call string) bool { return strings.HasPrefix(call, "apps delete ") })):]
}
