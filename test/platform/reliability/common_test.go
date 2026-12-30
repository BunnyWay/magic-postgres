package reliability

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

// expected is what a track does for a common fault of the account.
type expected struct {
	want string // The text in the error of the run. Without it, the run passes.
	open bool   // The cleanup has no proof, so the run stays open.
	at   int    // The fault begins at this deployment. A track with a receiver deploys it first.
	// again is the command that a passed run sends one more time after the lost answer.
	again   string
	lost    string             // Why the run passes without the answer of a creation.
	only    string             // The tool sends no other command.
	foreign bool               // The account has one more foreign app or zone for each one of the run.
	tests   []func(*testing.T) // These tests of the tool plant the fault, for all tracks.
	not     string             // Why the track cannot have the fault.
}

const (
	oneDeployment = "the track deploys each app only one time"
	noStop        = "the track stops no app before the cleanup, and the cleanup proves that the volume is gone"
)

// common is the same for all tracks, and special has the differences.
var (
	common = map[string]expected{
		"public":                    {want: "no endpoint"},
		"pull zone":                 {want: "no pull zone"},
		"second app":                {not: oneDeployment},
		"other name of the app":     {want: "do not belong together", open: true},
		"other name of the zone":    {want: "do not belong together", open: true},
		"volume stays attached":     {not: noStop},
		"lost creation of the app":  {want: "no answer"},
		"lost creation of the zone": {want: "no answer"},
		"lost stop":                 {again: "apps undeploy"},
		"lost deletion of the app":  {again: "apps list"},
		"lost deletion of the zone": {again: "storage zones list"},
		"app stays":                 {want: "NOT REMOVED: app", open: true},
		"zone stays":                {want: "NOT REMOVED: zone", open: true},
		"404 for a different app":   {want: "does not say that the app is gone", open: true},
		"volume stays":              {want: "the volume still exists", open: true},
		"second volume":             {want: "second or a different volume", open: true},
		"new volume":                {not: oneDeployment},
		"stop at each command":      {tests: []func(*testing.T){TestInterrupted}},
		"killed, then cleanup":      {tests: []func(*testing.T){TestKilled}},
		"too many open runs":        {tests: []func(*testing.T){TestOpenRuns}},
		"foreign names":             {foreign: true},
		"secret in an answer":       {want: "unknown line"},
		"other version":             {want: "does not have the version", only: "--version"},
	}
	secondApp = expected{want: "more than one app"} // The cleanup finds it, and removes both.
	newVolume = expected{want: "second or a different volume", open: true}
	attached  = expected{want: "still attached"}

	// deleting is for the cases of the deletion. They stop the app before the cleanup.
	deleting = map[string]expected{"public": {want: "no endpoint", at: 2}, "volume stays attached": attached,
		"secret in an answer": {want: "the list of the receiver does not have the known form"}}

	special = map[Track]map[string]expected{
		Persistence: {"second app": secondApp, "new volume": newVolume, "volume stays attached": attached},
		Moves:       {"second app": secondApp, "new volume": newVolume},
		Soak: {"second app": secondApp, "new volume": newVolume, "volume stays attached": attached,
			"public": {want: "no endpoint", at: 2}, "secret in an answer": {want: "unknown line", at: 2}},
		Events: {"public": {want: "no endpoint", at: 2},
			"secret in an answer": {want: "the list of the receiver does not have the known form"}},
		Events + " after-restore": deleting, Events + " after-interruption": deleting, Events + " lost-file": deleting,
		NoVolume:                 {"secret in an answer": {not: "the track runs no script in a container"}},
		Sidecar + " public-port": {"public": {want: "only port 5432 is public"}},
		WrongFolder + " database": {"secret in an answer": {not: "the track runs no script in a container"},
			"lost creation of the app": {lost: "the app never becomes ready, as in the normal form of the track"}},
		WrongFolder + " files": {"secret in an answer": {not: "the track runs no script in a container"},
			"lost creation of the app": {lost: "only the app decides, as in the normal form of the track"}},
		WrongFolder: {"lost creation of the app": {lost: "the first app never becomes ready, so the CLI can report an error. Then only the app decides"}},
	}
)

// TestCommonFaults does the complete list of the common faults on the good run of each track.
func TestCommonFaults(t *testing.T) {
	for _, track := range forms {
		t.Run(string(track), func(t *testing.T) {
			t.Parallel()
			table := maps.Clone(common)
			maps.Copy(table, special[track])
			commonFaults(t, track, table)
		})
	}
}

func commonFaults(t *testing.T, track Track, table map[string]expected) {
	normal := newFake()
	if _, err := driver(normal).Run(t.Context(), root(t), config(track)); err != nil {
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
		case x.Zone && !config(track).backups():
			t.Skip("the track has no zone")
		}
		t.Parallel()
		f := newFake()
		x.Plant(f.Account)
		f.At = e.at
		lost := f.Lose
		d := driver(f)
		var mu sync.Mutex // The soak works in two sessions.
		var shown strings.Builder
		d.Log = func(line string) {
			mu.Lock()
			defer mu.Unlock()
			shown.WriteString(line + "\n")
		}
		if e.want != "" { // Some of these runs look until a limit.
			d.Time.Ready = short
		}
		if e.open {
			d.Time.Gone = 500 * time.Millisecond
		}
		s, err := d.Run(t.Context(), root(t), config(track))
		fmt.Fprint(&shown, err)
		if text := shown.String(); strings.Contains(text, hunter) || strings.Contains(text, fakeKey) || d.Leaks(text) {
			t.Error("the error or the log shows a secret")
		}
		switch {
		case e.want != "":
			if err == nil || s.Result != "fail" || !strings.Contains(err.Error(), e.want) || e.open != (s.Cleanup == "incomplete") {
				t.Fatalf("%s, cleanup %s: %v", s.Result, s.Cleanup, err)
			}
		case err != nil || s.Result != "pass" || s.Cleanup != "complete":
			t.Fatalf("%s, cleanup %s: %v", s.Result, s.Cleanup, err)
		case e.again != "":
			if n, usual := sent(since(f, lost), e.again), sent(since(normal, lost), e.again); n != usual+1 {
				t.Errorf("%s: %d times after the lost answer, and %d without the fault", e.again, n, usual)
			}
		case e.foreign && len(f.Foreign) != len(normal.Foreign)+made(d.Book), e.lost != "" && (lost == "" || f.Lose != ""), !e.foreign && e.lost == "":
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
		if l, err := loadLedger(d.dir); err != nil || l.Closed {
			t.Errorf("the ledger is closed: %v", err)
		}
		safe(t, f, d)
	})
}

// made counts the resources that the run created. A case of WrongFolder creates only one of its two apps.
func made(l *Ledger) int {
	return len(slices.DeleteFunc(l.All(), func(r *Resource) bool { return r.State == Planned }))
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
