package tls

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

// flows are the good runs: the two public port tests and each case of tls acme.
var flows = []Case{"", Port6432, Staging, Domain, Production, NoPort80, Web, Renewal, Long}

func (c Case) title() string { return "tls " + string(c) }

// flow is a run without a fault.
func flow(t *testing.T, c Case) (*fake, *Driver) {
	if c != "" && c != Port6432 {
		f, d := newACME(t, c, "")
		return f.fake, d
	}
	f := newFake()
	d := driver(f)
	d.Case = c
	helper(t, f, d, second, nil)
	d.Time.Ready, d.Time.Gone = 20*time.Second, 20*time.Second // A slow computer must not break a run.
	return f, d
}

// expected is what a run does for a common fault of the account.
type expected struct {
	want string // The text in the error of the run. Without it, the run passes.
	open bool   // The cleanup has no proof, so a ledger stays open.
	// unread tells that the run never read the public address. The app is gone, but nobody proved that
	// the address is closed.
	unread bool
	stays  bool // The case waits for the next start. It does no cleanup.
	waits  bool // The run looks until a limit.
	// again is the command that a passed run sends one more time after the lost answer.
	again   string
	only    string             // The tool sends no other command.
	foreign bool               // The account has one more foreign app for each one of the run.
	hidden  bool               // The secret arrives, and the run passes. Nothing shows or saves it.
	tests   []func(*testing.T) // These tests of the tool plant the fault.
	not     string             // Why the run cannot have the fault.
}

const (
	noZone   = "the tool has no storage zone"
	noChange = "the case does not change its app before the cleanup"
)

// common is for the run with an own certificate, and special has the differences of the cases.
var (
	common = map[string]expected{
		"public":                    {want: "an endpoint that is not planned"},
		"pull zone":                 {not: noZone},
		"second app":                {want: "more than one app", open: true},
		"other name of the app":     {want: "do not belong together", open: true},
		"other name of the zone":    {not: noZone},
		"volume stays attached":     {not: "the tool stops an app only directly before its deletion, and then proves that the volume is gone"},
		"lost creation of the app":  {want: "no answer"},
		"lost creation of the zone": {not: noZone},
		"lost stop":                 {again: "apps undeploy"},
		"lost deletion of the app":  {again: "apps list"},
		"lost deletion of the zone": {not: noZone},
		"app stays":                 {want: "NOT REMOVED: app", open: true},
		"zone stays":                {not: noZone},
		"404 for a different app":   {want: "does not say that the app is gone", open: true},
		"volume stays":              {want: "the volume still exists", open: true},
		"second volume":             {want: "second or a different volume", open: true},
		"new volume":                {want: "second or a different volume", open: true},
		"stop at each command":      {tests: []func(*testing.T){TestStop, TestACMEStop, TestLongContinues}},
		"killed, then cleanup":      {tests: []func(*testing.T){TestKilled, TestRenewalAfterKill, TestLongContinues}},
		"too many open runs":        {tests: []func(*testing.T){TestOpenRuns}},
		"foreign names":             {foreign: true},
		"secret in an answer":       {want: "not exactly the planned ones", waits: true},
		"other version":             {want: "does not have the version", open: true, only: "--version"},
	}
	// The app of a case is public from the start, so the fault is an endpoint without the known form.
	acme = map[string]expected{
		"public": {want: "the endpoint has no address yet", unread: true, waits: true},
		// The script gives more than the tool reads, so the tool takes only the names that it knows.
		"secret in an answer": {hidden: true},
	}
	special = map[Case]map[string]expected{
		Port6432:   {"secret in an answer": {want: "not exactly the planned ones", waits: true}},
		Production: {"new volume": {not: noChange}},
		NoPort80:   {"new volume": {not: noChange}},
		Long:       {"new volume": {not: noChange}, "other version": {want: "The run has no app yet", stays: true, only: "--version"}},
	}
)

// TestCommonFaults does the complete list of the common faults on each good run.
func TestCommonFaults(t *testing.T) {
	for _, c := range flows {
		t.Run(c.title(), func(t *testing.T) {
			t.Parallel()
			table := maps.Clone(common)
			if c != "" {
				maps.Copy(table, acme)
			}
			maps.Copy(table, special[c])
			commonFaults(t, c, table)
		})
	}
}

func commonFaults(t *testing.T, c Case, table map[string]expected) {
	normal, d := flow(t, c)
	if _, err := d.Run(t.Context(), root(t), spec(t)); err != nil {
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
		f, d := flow(t, c)
		x.Plant(f.Account)
		lost := f.Lose
		if e.waits {
			d.Time.Ready = time.Second
		}
		if e.open || e.unread {
			d.Time.Gone = time.Second
		}
		var mu sync.Mutex
		var shown strings.Builder // What the operator sees.
		leaked := false
		log := d.Log
		d.Log = func(line string) {
			mu.Lock()
			shown.WriteString(line + "\n")
			mu.Unlock()
			log(line)
		}
		d.CLI = altered{d.CLI, func(_, out string) string {
			mu.Lock()
			defer mu.Unlock()
			leaked = leaked || strings.Contains(out, "leaked=")
			return out
		}}
		dir := root(t)
		s, err := d.Run(t.Context(), dir, spec(t))
		fmt.Fprint(&shown, err)
		if text := shown.String(); strings.Contains(text, hunter) || d.leaks(text) {
			t.Error("the error or the log shows a secret")
		}
		cleanup := "complete"
		if e.stays {
			cleanup = ""
		} else if e.open || e.unread {
			cleanup = "incomplete"
		}
		if s.Cleanup != cleanup || (e.want == "") != (err == nil && s.Result == Pass) || err != nil && !strings.Contains(err.Error(), e.want) {
			t.Fatalf("%s, cleanup %q: %v", s.Result, s.Cleanup, err)
		}
		if e.want == "" {
			switch {
			case e.again != "":
				if n, usual := sent(since(f, lost), e.again), sent(since(normal, lost), e.again); n != usual+1 {
					t.Errorf("%s: %d times after the lost answer, and %d without the fault", e.again, n, usual)
				}
			case e.foreign && len(f.Foreign) != len(normal.Foreign)+sent(normal.Calls, "apps deploy"), e.hidden && !leaked, !e.foreign && !e.hidden:
				t.Error("nothing shows the fault")
			}
		}
		if e.only != "" && slices.ContainsFunc(f.Calls, func(call string) bool { return call != e.only }) {
			t.Errorf("more than %s: %q", e.only, f.Calls)
		}
		for _, command := range []string{"apps deploy", "apps endpoints add"} {
			if sent(f.Calls, command) > sent(normal.Calls, command) {
				t.Errorf("a creation repeats: %s", command)
			}
		}
		if !e.open && !e.stays {
			clean(t, f, d)
			gone(t, d, s)
			return
		}
		if openRuns(t, dir) == 0 {
			t.Error("no ledger is open")
		}
		safe(t, f, d)
	})
}

// openRuns returns the number of the runs in this folder without a complete cleanup.
func openRuns(t *testing.T, dir string) (n int) {
	t.Helper()
	runs, err := base.Runs[Config](dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range runs {
		if !l.Closed {
			n++
		}
	}
	return n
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

// since has the calls from the first one with this command on. Before it, the number of looks can change.
func since(f *fake, command string) []string {
	return f.Calls[max(0, slices.IndexFunc(f.Calls, func(call string) bool { return strings.HasPrefix(call, command+" ") })):]
}

var changes = regexp.MustCompile(`^apps (deploy|undeploy|delete|restart|env push|endpoints (add|remove)) `)

// TestKilled ends the tool like SIGKILL, directly before each command that changes something, and
// before the command after it. A new process cleans up with only the folder of the dead run.
// TestRenewalAfterKill and TestLongContinues end the two other cases at selected steps.
func TestKilled(t *testing.T) {
	for _, c := range []Case{"", Port6432, Staging, Domain, Production, NoPort80, Web} {
		t.Run(c.title(), func(t *testing.T) {
			t.Parallel()
			f, d := flow(t, c)
			if _, err := d.Run(t.Context(), root(t), spec(t)); err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, call := range f.Calls {
				if !changes.MatchString(call) {
					continue
				}
				n++
				at, command := n, changes.FindString(call) // The cases run after this loop.
				for _, after := range []bool{false, true} {
					t.Run(fmt.Sprint(at, map[bool]string{false: " before ", true: " after "}[after], command), func(t *testing.T) {
						t.Parallel()
						killed(t, c, at, command, after)
					})
				}
			}
		})
	}
}

// killed ends the run at the change number n, which is command.
func killed(t *testing.T, c Case, n int, command string, after bool) {
	f, d := flow(t, c)
	parent, dead := root(t), root(t)
	seen, over, calls := 0, false, 0
	f.Hook = func(call string) {
		if over {
			panic("killed") // Run also cleans up after a panic, but a dead process sends nothing.
		}
		over = after && seen == n
		if changes.MatchString(call) {
			if seen++; seen == n && !strings.HasPrefix(call, command) {
				t.Errorf("the change %d is %q", n, call)
			}
			over = over || !after && seen == n
		}
		if !over {
			return
		}
		calls = len(f.Calls)
		if err := os.CopyFS(dead, os.DirFS(parent)); err != nil {
			t.Error(err)
		}
		panic("killed")
	}
	func() {
		defer func() {
			if x := recover(); x != "killed" {
				t.Fatalf("nothing killed the run: %v", x)
			}
		}()
		d.Run(t.Context(), parent, spec(t))
	}()
	if len(f.Calls) != calls {
		t.Fatalf("the dead process sent %q", f.Calls[calls:])
	}
	f.Hook = nil
	again := &Driver{CLI: d.CLI, Class: d.Class, Time: d.Time, Dial: d.Dial, Log: func(string) {}, spec: d.spec} // clean compares the region.
	if err := again.Cleanup(t.Context(), filepath.Join(dead, d.Book.Run)); err != nil {
		t.Fatal(err)
	}
	clean(t, f, again)
	if _, err := os.Stat(filepath.Join(again.Dir, base.PrivateDir)); !os.IsNotExist(err) {
		t.Error("the folder with the secrets still exists")
	}
	opened := sent(f.Calls, "apps endpoints add") > 0 || c != "" && sent(f.Calls, "apps deploy") > 0
	if opened && again.state.Endpoint.End == endNever {
		t.Error("the record says that the endpoint never existed")
	}
}

// TestOpenRuns starts nothing next to three open runs. The case renewal needs two places.
func TestOpenRuns(t *testing.T) {
	for _, c := range flows {
		for _, places := range []int{0, 1} {
			if places == 1 && c != Renewal {
				continue
			}
			t.Run(fmt.Sprintf("%s with %d", c.title(), places), func(t *testing.T) {
				dir, s := root(t), spec(t)
				for range 3 - places {
					if _, _, err := base.Reserve(dir, s.config(), simulated); err != nil {
						t.Fatal(err)
					}
				}
				f, d := flow(t, c)
				if _, err := d.Run(t.Context(), dir, s); err == nil || !strings.Contains(err.Error(), "3 runs are open in this folder") || sent(f.Calls, "apps deploy") > 0 {
					t.Errorf("%v, commands %q", err, f.Calls)
				}
				if n := openRuns(t, dir); n != 3-places {
					t.Errorf("%d open runs", n)
				}
			})
		}
	}
}
