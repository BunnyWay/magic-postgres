package live

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// setting replaces the setting for one test. A person does the same with one edit of
// platform.Regions.
func setting(t *testing.T, list ...platform.Region) {
	t.Helper()
	before := platform.Regions
	platform.Regions = list
	t.Cleanup(func() { platform.Regions = before })
}

// three replaces the setting with fixed regions, so a test can name them. It is not the setting: an
// edit of that changes nothing here.
func three(t *testing.T) {
	t.Helper()
	setting(t, platform.Region{Apps: "PL", Zone: "DE"}, platform.Region{Apps: "ES", Zone: "DE"}, platform.Region{Apps: "IT", Zone: "DE"})
}

// deployed returns the region that each tool got, by the folder of its run.
func (r *rig) deployed() map[string]string {
	all := map[string]string{}
	for _, e := range must(os.ReadDir(filepath.Join(r.home, "deployed"))) {
		all[e.Name()] = string(must(os.ReadFile(filepath.Join(r.home, "deployed", e.Name()))))
	}
	return all
}

// planned returns the region of each run in the plan.
func (r *rig) planned() map[string]string {
	r.Helper()
	all := map[string]string{}
	for line := range strings.Lines(must(r.Plan(must(List())))) {
		if cells := strings.Split(strings.Trim(line, "| \n"), " | "); strings.Contains(cells[0], "/") && len(cells) == 7 {
			all[strings.ReplaceAll(cells[0], "/", "-")] = cells[6]
		}
	}
	return all
}

// last returns the newest attempt of a run.
func (r *rig) last(key string) *Attempt {
	r.Helper()
	list := must(r.attempts(key))
	if len(list) == 0 {
		r.Fatalf("%s has no attempt", key)
	}
	return list[len(list)-1]
}

func (r *rig) refused(want string) {
	r.Helper()
	if _, err := r.Start(r.Context(), must(List())); err == nil || !strings.Contains(err.Error(), want) {
		r.Errorf("got %v, and not %q", err, want)
	}
	if calls := r.calls(); calls[0] != "" {
		r.Errorf("started %q", calls)
	}
}

// TestRegions does the complete list. Each run gets a region of the setting, and nothing else
// decides about it.
func TestRegions(t *testing.T) {
	r := newRig(t)
	plan := r.planned()
	if _, err := os.Stat(r.Root); !os.IsNotExist(err) {
		t.Error("the plan made the root folder")
	}
	var entries []string
	for _, e := range platform.Regions {
		entries = append(entries, fmt.Sprintf("%s (zone in %s)", e.Apps, e.Zone))
	}
	if text := must(r.Plan(must(List()))); !strings.Contains(text, "Regions for new attempts: "+strings.Join(entries, ", ")+".") {
		t.Errorf("the plan does not name the regions:\n%s", text)
	}
	runs := must(List())
	spreads(t, runs, plan)
	report := r.start(t.Context())
	r.want(report, passed, nil)
	if got := r.deployed(); !maps.Equal(got, plan) {
		t.Errorf("the tools got %v, and the plan has %v", got, plan)
	}
	for _, row := range report.Rows {
		want := plan[strings.ReplaceAll(row.Run.Key, "/", "-")]
		if a := r.last(row.Run.Key); string(a.Region) != want || row.regions() != want {
			t.Errorf("%s: the attempt has %q, and the table %q, and not %s", row.Run.Key, a.Region, row.regions(), want)
		}
	}

	// A second start has the same regions. A different list is refused.
	r.calls()
	r.Regions = platform.RegionNames()
	r.want(r.start(t.Context()), passed, nil)
	if calls := r.calls(); calls[0] != "" {
		t.Errorf("a passed run ran again: %q", calls)
	}
	if again := r.planned(); !maps.Equal(again, plan) {
		t.Errorf("the plan has %v, and not %v", again, plan)
	}
	if r.Regions = r.Regions[:1]; len(platform.Regions) > 1 {
		r.refused("new runs of this root folder are in " + names(platform.RegionNames()))
	}
	put(filepath.Join(r.Root, roundFile), `["a region"]`)
	r.Regions = nil
	r.refused("is damaged")
}

// spreads proves that the plan uses each region of the setting, and only these. Runs that share
// evidence are in one region.
func spreads(t *testing.T, runs []*Run, plan map[string]string) {
	t.Helper()
	count := map[string]int{}
	for _, run := range runs {
		region := plan[strings.ReplaceAll(run.Key, "/", "-")]
		count[region]++
		for _, key := range run.uses() {
			if used := plan[strings.ReplaceAll(key, "/", "-")]; used != region {
				t.Errorf("%s is in %s, but the evidence of %s is from %s", run.Key, region, key, used)
			}
		}
	}
	for _, p := range platform.RegionNames() {
		if count[string(p)] < 3 {
			t.Errorf("the runs do not spread: %v", count)
		}
	}
	if len(count) != len(platform.Regions) {
		t.Errorf("the plan has %v, and the setting %v", count, platform.RegionNames())
	}
}

// TestSetting changes only the setting: one region, a fourth region, and a replaced region. The same
// list and the same tools then use it. The stand-ins permit each region.
func TestSetting(t *testing.T) {
	owner := slices.Clone(platform.Regions)
	fourth, other := platform.Region{Apps: "XA", Zone: "XA"}, platform.Region{Apps: "XB", Zone: "XC"}
	for name, x := range map[string]struct {
		list []platform.Region
		at   platform.Place // The complete test of the list is in TestRegions.
	}{
		"only one region":   {owner[:1], owner[0].Apps},
		"a fourth region":   {append(slices.Clone(owner), fourth), "XA"},
		"a replaced region": {append([]platform.Region{other}, owner[1:]...), "XB"},
	} {
		t.Run(name, func(t *testing.T) {
			setting(t, x.list...)
			r := newRig(t)
			spreads(t, must(List()), r.planned())
			r.Only, r.Regions = []string{"tls/outside", "basic/sidecar", "retention/plain", "quick-start/readme", "restore-size/80gb"}, []platform.Place{x.at}
			r.start(t.Context())
			got := r.deployed()
			for _, key := range r.Only {
				folder := strings.ReplaceAll(key, "/", "-")
				if a := r.last(key); a.Region != x.at || a.Result != passed || got[folder] != string(x.at) {
					t.Errorf("%s: %+v, and the tool got %q\n%s", key, a, got[folder], r.out)
				}
			}
			second := platform.Place(must(os.ReadFile(filepath.Join(r.home, "witnesses", "tls-outside"))))
			if !slices.Contains(platform.RegionNames(), second) || (second == x.at) != (len(x.list) == 1) {
				t.Errorf("tls/outside is in %s, and its second computer in %s", x.at, second)
			}
			r.calls()
			for _, p := range []platform.Place{"DE", "XB", owner[0].Apps, "XA"} {
				if slices.Contains(platform.RegionNames(), p) {
					continue
				}
				r.Root, r.Regions = filepath.Join(r.home, "refused"), []platform.Place{p}
				r.refused("the regions are some of " + names(platform.RegionNames()))
				if _, err := os.Stat(r.Root); !os.IsNotExist(err) {
					t.Errorf("%s: a refused round has a folder", p)
				}
				if _, err := ParseRegions(string(p)); err == nil {
					t.Errorf("the option can add %s", p)
				}
			}
		})
	}
}

// TestStableRegions stops a round after one run. A later start does not count the turns again.
func TestStableRegions(t *testing.T) {
	three(t)
	r := newRig(t)
	r.Regions = []platform.Place{"IT", "PL"}
	plan := r.planned()
	r.Only = []string{"moves"}
	r.start(t.Context())
	r.Regions, r.Only = nil, nil
	if again := r.planned(); !maps.Equal(again, plan) || slices.Contains(slices.Collect(maps.Values(again)), "ES") {
		t.Errorf("the plan has %v, and not %v", again, plan)
	}

	// The region of a single run is not the one of the round.
	r = newRig(t)
	all := r.planned()
	r.Only, r.Regions = []string{"moves/all"}, []platform.Place{"ES"}
	r.start(t.Context())
	r.Only, r.Regions = nil, nil
	if again := r.planned(); again["moves-all"] != "ES" || again["basic-guard"] != all["basic-guard"] {
		t.Errorf("got %v", again)
	}
}

// TestOldRound has a root folder from before the setting. Its runs are in DE, and some records do
// not name a region. The records keep their region, but no new attempt gets it.
func TestOldRound(t *testing.T) {
	three(t)
	for name, saved := range map[string]string{"without the option": "", "with DE": `["DE"]`, "with DE and PL": `["DE","PL"]`} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.Only = []string{"basic", small, "update/plain"}
			r.mode("basic-guard", "fail")
			r.mode("basic-no-volume", "left")
			r.mode(smallName, "fail")
			owner := slices.Clone(platform.Regions)
			setting(t, platform.Region{Apps: "DE", Zone: "DE"})
			r.start(t.Context())
			for _, key := range []string{"basic/sidecar", "basic/no-volume", small, "update/persistence"} {
				a := r.last(key)
				if a.Region = ""; key == small { // A signal stopped it, so it can continue.
					a.Result, a.Ended = running, time.Time{}
				}
				must(0, a.save())
			}
			if must(0, os.Remove(filepath.Join(r.Root, roundFile))); saved != "" {
				put(filepath.Join(r.Root, roundFile), saved)
			}
			for _, key := range []string{"basic-guard", "basic-no-volume", smallName} {
				r.mode(key, "")
			}
			setting(t, owner...)
			r.calls()

			plan := r.planned()
			for key, want := range map[string]bool{"basic-sidecar": true, smallName: true, "update-plain": true, "basic-guard": false, "basic-no-volume": false} {
				if (plan[key] == "DE") != want {
					t.Errorf("%s is in %s", key, plan[key])
				}
			}
			before := len(must(r.attempts(small)))
			report := r.start(t.Context())
			calls := r.calls()
			for _, want := range []string{"cleanup basic-no-volume", "start basic-no-volume", "start basic-guard", "continue " + smallName} {
				if !slices.Contains(calls, want) {
					t.Errorf("no %q: %q", want, calls)
				}
			}
			if slices.Contains(calls, "start basic-sidecar") || slices.Contains(calls, "start update-plain") {
				t.Errorf("a passed run ran again: %q", calls)
			}
			if a := r.last(small); a.Region != "" || a.Result != passed || a.Continued != 1 || len(must(r.attempts(small))) != before {
				t.Errorf("the old run did not continue in its region: %+v", a)
			}
			for key, region := range r.deployed() {
				if key != smallName && region != plan[key] {
					t.Errorf("%s got %s, and the plan has %s", key, region, plan[key])
				}
			}
			// DE is not in the setting, so its failure needs no pass there.
			r.want(report, "open", map[string]string{"basic/sidecar": passed, "basic/guard": passed, "basic/no-volume": passed, small: passed, "update/plain": passed})
			if text := report.Text(); strings.Contains(text, "**Failed in") || !strings.Contains(text, "| DE fail, "+plan["basic-guard"]+" pass |") {
				t.Errorf("the table does not name the region of each attempt:\n%s", text)
			}

			// A new run with evidence from DE has no region before the person selects one for both.
			r.Only = []string{"update"}
			r.refused("from DE, and a new run is only in PL, ES, IT. Start it with -only update/first-rollback and one region")
			r.Only, r.Regions = []string{"update/backups"}, []platform.Place{"IT"}
			r.want(r.start(t.Context()), "open", map[string]string{"update/backups": passed})
			if a := r.last("update/persistence"); a.Region != "IT" {
				t.Errorf("the evidence is from %q", a.Region)
			}
		})
	}
}

// TestIgnoredRegion has a tool that deploys in DE, and not in the selected region.
func TestIgnoredRegion(t *testing.T) {
	three(t)
	r := newRig(t)
	r.Only, r.Regions = []string{"basic/sidecar", "restore/lost", "crash/slow", "quick-start/readme"}, []platform.Place{"PL"}
	for _, key := range r.Only {
		r.mode(strings.ReplaceAll(key, "/", "-"), "ignores the region")
	}
	report := r.start(t.Context())
	r.want(report, failed, map[string]string{"basic/sidecar": failed, "restore/lost": failed, "crash/slow": failed, "quick-start/readme": failed})
	if text := report.Text(); !strings.Contains(text, "ledger.config.region is not PL") || !strings.Contains(text, "apps.*.config.region is not PL") {
		t.Errorf("the table does not name the region:\n%s", text)
	}
	// Also without a region in the evidence, there is no pass.
	run := &Run{Command: "{common}", RegionIn: []string{"apps.*.config.region"}}
	for text, good := range map[string]bool{
		`{}`: false, `{"apps": []}`: false,
		`{"apps": [{"config": {"region": "PL"}}, {"config": {}}]}`:               false,
		`{"apps": [{"config": {"region": "PL"}}, {"config": {"region": "DE"}}]}`: false,
		`{"apps": [{"config": {"region": "PL"}}, {"config": {"region": "PL"}}]}`: true,
	} {
		if problems := run.placed([]byte(text), "PL"); good != (len(problems) == 0) {
			t.Errorf("%s: %q", text, problems)
		}
	}
	// The evidence of an older run in DE has no field. An attempt in a region of the setting needs it.
	run = &Run{Command: "{region}", RegionIn: []string{"region"}}
	for _, x := range []struct {
		text   string
		region platform.Place
		good   bool
	}{{`{}`, "DE", true}, {`{"region": "PL"}`, "DE", false}, {`{}`, "PL", false}, {`{"region": "PL"}`, "PL", true}} {
		if problems := run.placed([]byte(x.text), x.region); x.good != (len(problems) == 0) {
			t.Errorf("%s in %s: %q", x.text, x.region, problems)
		}
	}
}

// TestMove starts a failed run again in a different region. Its pass there does not count for the
// region of the failure.
func TestMove(t *testing.T) {
	three(t)
	r := newRig(t)
	const key, name = "basic/sidecar", "basic-sidecar"
	runs := slices.DeleteFunc(must(List()), func(o *Run) bool { return o.Key != key })
	start := func(region platform.Place, mode, verdict string, results ...string) Report {
		t.Helper()
		r.mode(name, mode)
		r.Only, r.Regions = []string{key}, []platform.Place{region}
		if plan := r.planned(); plan[name] != string(region) {
			t.Errorf("got %v", plan)
		}
		r.want(must(r.Start(t.Context(), runs)), verdict, nil)
		r.Only, r.Regions = nil, nil
		report := must(r.Table(runs)) // It must not need the options of the start.
		r.want(report, verdict, nil)
		if text := report.Text(); !strings.Contains(text, " | "+strings.Join(results, ", ")+" | ") {
			t.Errorf("the table does not have %q:\n%s", results, text)
		}
		return report
	}
	start("PL", "fail", failed, "PL")
	first := must(os.ReadFile(filepath.Join(r.folder(key), "1", attemptFile)))
	for _, want := range []string{"PL fail, ES pass", "PL fail, ES pass, IT pass"} {
		results := strings.Split(want, ", ")
		region, _, _ := strings.Cut(results[len(results)-1], " ")
		if text := start(platform.Place(region), "", "open", results...).Text(); !strings.Contains(text, "**Failed in PL, and no pass there:** "+key) {
			t.Errorf("the table does not name the failure:\n%s", text)
		}
	}
	if again := must(os.ReadFile(filepath.Join(r.folder(key), "1", attemptFile))); string(again) != string(first) {
		t.Error("the first attempt changed")
	}
	if _, err := os.Stat(filepath.Join(r.Root, roundFile)); !os.IsNotExist(err) {
		t.Error("the region of one run became the one of the round")
	}
	start("PL", "", passed, "PL fail", "ES pass", "IT pass", "PL pass")
	start("ES", "fail", failed, "PL fail", "ES pass", "IT pass", "PL pass", "ES fail")
	if a := r.last(key); a.Region != "ES" {
		t.Errorf("got %+v", a)
	}

	// The access check fails, so the move does not start. The pass in PL does not count for it.
	start("ES", "", passed, "PL fail", "ES pass", "IT pass", "PL pass", "ES fail", "ES pass")
	r.mode("access", "private image "+testedTag)
	r.Only, r.Regions = []string{key}, []platform.Place{"IT"}
	for name, report := range map[string]Report{"start": must(r.Start(t.Context(), runs)), "table": must(r.Table(runs))} {
		if r.want(report, "open", map[string]string{key: passed}); !strings.Contains(report.Text(), "**Not started in IT:** "+key) {
			t.Errorf("%s: the table does not name the run:\n%s", name, report.Text())
		}
	}
	r.mode("access", "")
	r.want(must(r.Start(t.Context(), runs)), passed, nil)
}

// TestInterruptedRetry stops the new attempt after a failure. It gives no result, so the failure stays,
// also with a pass in a different region.
func TestInterruptedRetry(t *testing.T) {
	three(t)
	r := newRig(t)
	const key, name = "basic/sidecar", "basic-sidecar"
	runs := slices.DeleteFunc(must(List()), func(o *Run) bool { return o.Key != key })
	r.Only, r.Regions = []string{key}, []platform.Place{"PL"}
	r.mode(name, "fail")
	r.want(must(r.Start(t.Context(), runs)), failed, nil)
	r.mode(name, "wait")
	r.calls()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() {
		r.wait("start " + name)
		stop()
	}()
	r.Start(ctx, runs)
	if a := r.last(key); len(must(r.attempts(key))) != 2 || a.Result == passed || a.Result == failed {
		t.Fatalf("the retry has a result: %+v", a)
	}
	r.mode(name, "")
	r.Regions = []platform.Place{"ES"}
	report := must(r.Start(t.Context(), runs))
	if r.want(report, "open", map[string]string{key: passed}); !strings.Contains(report.Text(), "**Failed in PL, and no pass there:** "+key) {
		t.Errorf("the table does not name the failure:\n%s", report.Text())
	}
	r.Regions = []platform.Place{"PL"}
	r.want(must(r.Start(t.Context(), runs)), passed, nil)
}

// TestSecondComputer has a platform that does not prove the region of the second computer. The test
// then does not start its tool. TestSetting has the good case.
func TestSecondComputer(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"tls/outside"}
	t.Setenv("LIVE_TRIES", "2")
	for _, mode := range []string{"permitted elsewhere", "no region", "elsewhere"} {
		r.mode("witness", mode)
		r.want(r.start(t.Context()), failed, map[string]string{"tls/outside": failed})
		if calls := r.calls(); !slices.Contains(calls, "delete witness") || slices.Contains(calls, "start tls-outside") {
			t.Errorf("%s: %q", mode, calls)
		}
	}
}

// TestMoveWithEvidence moves a run together with the runs that give its evidence.
func TestMoveWithEvidence(t *testing.T) {
	three(t)
	r := newRig(t)
	r.Regions = []platform.Place{"PL"}
	r.Only = []string{"update/plain", "certificate/staging"}
	r.start(t.Context())
	r.calls()
	usd := must(r.Table(must(List()))).USD

	r.Only, r.Regions = []string{"update/plain"}, []platform.Place{"ES"}
	if text := must(r.Plan(must(List()))); !strings.Contains(text, "| update/persistence | pass, starts again |") || !strings.Contains(text, "Open: 6 USD.") {
		t.Errorf("the plan does not have the repeated runs:\n%s", text)
	}
	expensive := must(List()) // The repeated runs count before the start.
	expensive[slices.IndexFunc(expensive, func(o *Run) bool { return o.Key == "update/persistence" })].USD = platform.RoundLimit - usd - 3
	if _, err := r.Start(t.Context(), expensive); err == nil || !strings.Contains(err.Error(), "nothing started") {
		t.Errorf("above the limit: got %v", err)
	}
	r.want(r.start(t.Context()), "open", map[string]string{"update/plain": passed})
	for _, key := range []string{"update/persistence", "update/persistence-previous", "update/plain"} {
		if a := r.last(key); a.Region != "ES" || a.Result != passed {
			t.Errorf("%s: %+v", key, a)
		}
	}
	if report := must(r.Table(must(List()))); report.USD != usd+6 {
		t.Errorf("the round has %v USD", report.USD)
	}
	r.calls()
	r.start(t.Context())
	if calls := r.calls(); calls[0] != "" {
		t.Errorf("a run in the selected region ran again: %q", calls)
	}

	// The staging certificate passed in PL, and its canary is now in ES.
	r.Only, r.Regions = []string{"certificate/production"}, nil
	r.refused("they are in different regions. Start it with -only certificate/production and one region")
	r.Regions = []platform.Place{"ES"}
	r.want(r.start(t.Context()), "open", map[string]string{"certificate/production": passed})
	if a := r.last("certificate/staging"); a.Region != "ES" {
		t.Errorf("got %+v", a)
	}
}

// TestMovedEvidence has a run with a record in PL, and its evidence is now from ES. It keeps its
// region, so it does not start before the person moves it too.
func TestMovedEvidence(t *testing.T) {
	three(t)
	r := newRig(t)
	r.Only, r.Regions = []string{"certificate/staging"}, []platform.Place{"PL"}
	r.mode("certificate-staging", "fail")
	r.start(t.Context())
	r.mode("certificate-staging", "")
	r.Only, r.Regions = []string{"update/persistence"}, []platform.Place{"ES"}
	r.start(t.Context())
	r.calls()

	r.Only, r.Regions = []string{"certificate/staging"}, nil
	r.refused("its region is PL, and it uses the evidence of update/persistence, and they are in different regions")
	if n := len(must(r.attempts("certificate/staging"))); n != 1 {
		t.Errorf("%d attempts", n)
	}
	r.Regions = []platform.Place{"ES"}
	r.want(r.start(t.Context()), "open", map[string]string{"certificate/staging": passed})
	if a := r.last("certificate/staging"); a.Region != "ES" {
		t.Errorf("got %+v", a)
	}
}

// TestMoveWithResources refuses a different region while the last attempt can still have resources.
func TestMoveWithResources(t *testing.T) {
	three(t)
	r := newRig(t)
	r.Only, r.Regions = []string{"basic/sidecar"}, []platform.Place{"ES"}
	r.mode("basic-sidecar", "left")
	r.start(t.Context())
	r.calls()

	// The cleanup does not work, so nothing starts.
	r.Regions = []platform.Place{"PL"}
	r.want(r.start(t.Context()), failed, map[string]string{"basic/sidecar": failed})
	if got := strings.Join(r.calls(), ", "); got != "cleanup basic-sidecar" {
		t.Errorf("got %s", got)
	}

	// A dead start: nobody knows what it has.
	a := r.last("basic/sidecar")
	a.Result, a.Gone = running, ""
	must(0, a.save())
	r.mode("basic-sidecar", "")
	r.refused("an attempt in ES can still have resources, so PL is not possible")
	s := &session{Config: r.Config, runs: must(List()), access: func() error { return nil }}
	if _, err := s.one(context.Background(), s.runs[slices.IndexFunc(s.runs, func(o *Run) bool { return o.Key == "basic/sidecar" })]); err == nil || !strings.Contains(err.Error(), "can still have resources") {
		t.Errorf("after the wait for a different process: got %v", err)
	}
	r.Regions = nil
	r.want(r.start(t.Context()), "open", map[string]string{"basic/sidecar": passed})
	if a := r.last("basic/sidecar"); a.Region != "ES" {
		t.Errorf("the next attempt is in %q, and not in the region of the record", a.Region)
	}
}

// TestContinueRegion continues an interrupted restore in its region. A different region changes nothing.
func TestContinueRegion(t *testing.T) {
	three(t)
	r := newRig(t)
	r.Only, r.Regions = []string{small}, []platform.Place{"PL"}
	r.mode(smallName, "load")
	cmd, _ := r.process("load ")
	must(0, cmd.Process.Signal(syscall.SIGTERM))
	cmd.Wait()
	r.mode(smallName, "")
	r.calls()

	r.Regions = []platform.Place{"ES"}
	r.refused("an attempt in PL can still have resources, so ES is not possible")
	s := &session{Config: r.Config, runs: must(List()), access: func() error { return nil }}
	if _, err := s.one(t.Context(), s.runs[slices.IndexFunc(s.runs, func(o *Run) bool { return o.Key == small })]); err == nil || !strings.Contains(err.Error(), "can still have resources") {
		t.Errorf("after the wait for a different process: got %v", err)
	}
	if a := r.last(small); a.Result != running || a.Continued != 0 {
		t.Errorf("the refused region changed the attempt: %+v", a)
	}

	r.Regions = nil
	if plan := r.planned(); plan[smallName] != "PL" {
		t.Errorf("got %v", plan)
	}
	r.want(r.start(t.Context()), "open", map[string]string{small: passed})
	if got, want := r.calls(), []string{"continue " + smallName, "end " + smallName}; !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	if list := must(r.attempts(small)); len(list) != 1 || list[0].Region != "PL" || list[0].Continued != 1 {
		t.Errorf("got %d attempts, the last one %+v", len(list), list[len(list)-1])
	}
}

// TestWrongRegions refuses each wrong choice before any cost, and each run that has no region.
func TestWrongRegions(t *testing.T) {
	three(t)
	for _, text := range []string{"", "UK", "DE", "DE,PL", "PL,PL", "pl", "PL, ES", "PL,"} {
		if _, err := ParseRegions(text); err == nil {
			t.Errorf("%q is good", text)
		}
	}
	if got := must(ParseRegions("ES,PL")); !slices.Equal(got, []platform.Place{"PL", "ES"}) {
		t.Errorf("got %q", got)
	}
	for rest, problem := range map[string]string{
		`"region_in": ["x"], "command": "x"`:                              "must take the region",
		`"command": "{common}"`:                                           "evidence must name it",
		`"region_in": ["x"], "command": "{common}", "regions": ["PL"]`:    "regions",
		`"region_in": ["x"], "command": "{common}", "region_limit": "PL"`: "region_limit",
	} {
		_, err := load(fstest.MapFS{"tests/a.json": {Data: []byte(`{"name": "a", "gate": 3, "runs": [{"name": "b", "minutes": 1, "usd": 1, ` + rest + `}]}`)}})
		if err == nil || !strings.Contains(err.Error(), problem) {
			t.Errorf("%s: got %v", rest, err)
		}
	}
}
