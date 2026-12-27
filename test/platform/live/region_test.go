package live

import (
	"context"
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

var three = []base.Place{"DE", "PL", "ES"}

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

// TestRegions does the complete list in three regions.
func TestRegions(t *testing.T) {
	r := newRig(t)
	r.Regions = three
	plan := r.planned()
	if _, err := os.Stat(r.Root); !os.IsNotExist(err) {
		t.Error("the plan made the root folder")
	}
	runs := must(List())
	count := map[string]int{}
	for _, run := range runs {
		region := plan[strings.ReplaceAll(run.Key, "/", "-")]
		if count[region]++; !slices.Contains(run.Regions, base.Place(region)) {
			t.Errorf("%s does not permit %q", run.Key, region)
		}
		for _, key := range run.uses() {
			if used := plan[strings.ReplaceAll(key, "/", "-")]; used != region {
				t.Errorf("%s is in %s, but the evidence of %s is from %s", run.Key, region, key, used)
			}
		}
	}
	if len(count) != 3 || count["DE"] < 5 || count["PL"] < 5 || count["ES"] < 5 {
		t.Errorf("the runs do not spread: %v", count)
	}

	report := r.start(t.Context())
	r.want(report, passed, nil)
	for key, region := range r.deployed() {
		if region != plan[key] && !strings.HasPrefix(key, "retention-") && !strings.HasPrefix(key, "quick-start-") { // Their tools take no region.
			t.Errorf("%s got %q, and the plan has %q", key, region, plan[key])
		}
	}
	for _, row := range report.Rows {
		want := plan[strings.ReplaceAll(row.Run.Key, "/", "-")]
		if a := r.last(row.Run.Key); string(a.Region) != want || names(row.Regions) != want {
			t.Errorf("%s: the attempt has %q, and the table %q, and not %s", row.Run.Key, a.Region, names(row.Regions), want)
		}
	}

	// A second start has the same regions, also without the option. A different list is refused.
	r.calls()
	r.Regions = nil
	r.want(r.start(t.Context()), passed, nil)
	if calls := r.calls(); calls[0] != "" {
		t.Errorf("a passed run ran again: %q", calls)
	}
	if again := r.planned(); !maps.Equal(again, plan) {
		t.Errorf("the plan has %v, and not %v", again, plan)
	}
	r.Regions = []base.Place{"PL", "ES"}
	r.refused("the runs of this root folder are in DE, PL, ES")
	put(filepath.Join(r.Root, roundFile), `["UK"]`)
	r.Regions = nil
	r.refused("is damaged")
}

// TestStableRegions stops a round after one run. A later start does not count the turns again.
func TestStableRegions(t *testing.T) {
	r := newRig(t)
	r.Regions = three
	plan := r.planned()
	r.Only = []string{"moves"}
	r.start(t.Context())
	r.Regions, r.Only = nil, nil
	if again := r.planned(); !maps.Equal(again, plan) {
		t.Errorf("the plan has %v, and not %v", again, plan)
	}

	// An earlier round without the option is in DE.
	r = newRig(t)
	r.Only = []string{"moves"}
	r.start(t.Context())
	r.calls()
	r.Regions = three
	r.refused("the runs of this root folder are in DE.")

	// The region of a single run is not the one of the round.
	r = newRig(t)
	r.Only, r.Regions = []string{"moves/all"}, []base.Place{"ES"}
	r.start(t.Context())
	r.Only, r.Regions = nil, three
	if again := r.planned(); again["moves-all"] != "ES" || again["basic-guard"] != plan["basic-guard"] {
		t.Errorf("got %v", again)
	}
}

// noRegions reads a complete round without the option. No command, specification, record or
// evidence has a new word.
func noRegions(t *testing.T, r *rig) {
	t.Helper()
	for key, region := range r.planned() {
		if region != "DE" {
			t.Errorf("%s is in %s", key, region)
		}
	}
	if _, err := os.Stat(filepath.Join(r.Root, roundFile)); !os.IsNotExist(err) {
		t.Error("a round without the option has the file of the regions")
	}
	files, _ := filepath.Glob(filepath.Join(r.home, "command", "*"))
	attempts, _ := filepath.Glob(filepath.Join(r.Root, "*", "*", attemptFile))
	if len(files) != len(must(List())) || len(attempts) != len(files) {
		t.Fatalf("%d commands and %d attempts", len(files), len(attempts))
	}
	for _, file := range append(files, attempts...) {
		// The example of the drill always had its region.
		if text := string(must(os.ReadFile(file))); strings.Contains(text, "region") && !strings.Contains(file, "restore-size") {
			t.Errorf("%s has a region: %s", file, text)
		}
	}
	for _, run := range must(List()) {
		var doc any
		must(0, json.Unmarshal(must(os.ReadFile(r.last(run.Key).Evidence)), &doc))
		for _, path := range run.RegionIn {
			if got := find(doc, path); len(got) > 0 && !strings.HasPrefix(run.Key, sizes) {
				t.Errorf("%s has %s", run.Key, path)
			}
		}
	}
}

// TestIgnoredRegion has a tool that deploys in DE, and not in the selected region.
func TestIgnoredRegion(t *testing.T) {
	r := newRig(t)
	r.Only, r.Regions = []string{"basic/sidecar", "restore/lost", "crash/slow"}, []base.Place{"PL"}
	for _, key := range r.Only {
		r.mode(strings.ReplaceAll(key, "/", "-"), "ignores the region")
	}
	report := r.start(t.Context())
	r.want(report, failed, map[string]string{"basic/sidecar": failed, "restore/lost": failed, "crash/slow": failed})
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
}

// TestMove starts one run again in a different region.
func TestMove(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"basic/sidecar", "basic/guard"}
	r.mode("basic-sidecar", "fail")
	r.start(t.Context())
	first := must(os.ReadFile(filepath.Join(r.folder("basic/sidecar"), "1", attemptFile)))
	r.calls()

	r.mode("basic-sidecar", "")
	r.Only, r.Regions = []string{"basic/sidecar"}, []base.Place{"PL"}
	if plan := r.planned(); plan["basic-sidecar"] != "PL" {
		t.Errorf("got %v", plan)
	}
	report := r.start(t.Context())
	r.want(report, "open", map[string]string{"basic/sidecar": passed, "basic/guard": passed})
	if got := strings.Join(r.calls(), ", "); got != "start basic-sidecar, end basic-sidecar" {
		t.Errorf("got %s", got)
	}
	if text := report.Text(); !strings.Contains(text, " | DE, PL | ") {
		t.Errorf("the table does not name both regions:\n%s", text)
	}
	if again := must(os.ReadFile(filepath.Join(r.folder("basic/sidecar"), "1", attemptFile))); string(again) != string(first) || r.last("basic/sidecar").Region != "PL" {
		t.Error("the first attempt changed, or the second one is not in PL")
	}
	if _, err := os.Stat(filepath.Join(r.Root, roundFile)); !os.IsNotExist(err) {
		t.Error("the region of one run became the one of the round")
	}
	// The record decides later. The other runs stay in DE.
	r.Only, r.Regions = nil, nil
	if plan := r.planned(); plan["basic-sidecar"] != "PL" || plan["basic-guard"] != "DE" || plan["moves-all"] != "DE" {
		t.Errorf("got %v", plan)
	}
	r.Only = []string{"basic/sidecar"}
	r.mode("basic-sidecar", "fail")
	r.Image, r.Commit = hub(previousTag), strings.Repeat("2", 40)
	r.Previous = ""
	r.start(t.Context())
	if a := r.last("basic/sidecar"); a.Region != "PL" || a.Result != failed {
		t.Errorf("got %+v", a)
	}

	// The access check fails, so the move does not start. The pass in DE does not count for it.
	r.mode("access", "private image "+testedTag)
	r.Only, r.Regions, r.Image = []string{"basic/guard"}, []base.Place{"PL"}, hub(testedTag)
	r.Previous, r.Commit = hub(previousTag), strings.Repeat("1", 40)
	runs := slices.DeleteFunc(must(List()), func(o *Run) bool { return o.Key != "basic/guard" })
	for name, report := range map[string]Report{"start": must(r.Start(t.Context(), runs)), "table": must(r.Table(runs))} {
		if r.want(report, "open", map[string]string{"basic/guard": passed}); !strings.Contains(report.Text(), "**Not started in PL:** basic/guard") {
			t.Errorf("%s: the table does not name the run:\n%s", name, report.Text())
		}
	}
	r.mode("access", "")
	r.want(must(r.Start(t.Context(), runs)), passed, nil)

	// A region that the run does not permit.
	r.calls()
	r.Only, r.Regions = []string{"retention/default-days"}, []base.Place{"ES"}
	r.refused("ES is not possible, because this run permits only DE. Reason: It proves the text of the README")
}

// TestMoveWithEvidence moves a run together with the runs that give its evidence.
func TestMoveWithEvidence(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"update/plain", "certificate/staging"}
	r.start(t.Context())
	r.calls()
	usd := must(r.Table(must(List()))).USD

	r.Only, r.Regions = []string{"update/plain"}, []base.Place{"ES"}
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

	// The staging certificate passed in DE, and its canary is now in ES.
	r.Only, r.Regions = []string{"certificate/production"}, nil
	r.refused("they are in different regions. Start it with -only certificate/production and one region")
	r.Regions = []base.Place{"ES"}
	r.want(r.start(t.Context()), "open", map[string]string{"certificate/production": passed})
	if a := r.last("certificate/staging"); a.Region != "ES" {
		t.Errorf("got %+v", a)
	}
}

// TestMovedEvidence has a run with a record in DE, and its evidence is now from PL. It keeps its
// region, so it does not start before the person moves it too.
func TestMovedEvidence(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"certificate/staging"}
	r.mode("certificate-staging", "fail")
	r.start(t.Context())
	r.mode("certificate-staging", "")
	r.Only, r.Regions = []string{"update/persistence"}, []base.Place{"PL"}
	r.start(t.Context())
	r.calls()

	r.Only, r.Regions = []string{"certificate/staging"}, nil
	r.refused("its region is DE, and it uses the evidence of update/persistence, and they are in different regions")
	if n := len(must(r.attempts("certificate/staging"))); n != 1 {
		t.Errorf("%d attempts", n)
	}
	r.Regions = []base.Place{"PL"}
	r.want(r.start(t.Context()), "open", map[string]string{"certificate/staging": passed})
	if a := r.last("certificate/staging"); a.Region != "PL" {
		t.Errorf("got %+v", a)
	}
}

// TestMoveWithResources refuses a different region while the last attempt can still have resources.
func TestMoveWithResources(t *testing.T) {
	r := newRig(t)
	r.Only, r.Regions = []string{"basic/sidecar"}, []base.Place{"ES"}
	r.mode("basic-sidecar", "left")
	r.start(t.Context())
	r.calls()

	// The cleanup does not work, so nothing starts.
	r.Regions = []base.Place{"PL"}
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
	r := newRig(t)
	r.Only, r.Regions = []string{small}, []base.Place{"PL"}
	r.mode(smallName, "load")
	cmd, _ := r.process("load ")
	must(0, cmd.Process.Signal(syscall.SIGTERM))
	cmd.Wait()
	r.mode(smallName, "")
	r.calls()

	r.Regions = []base.Place{"ES"}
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

// TestWrongRegions refuses each wrong choice before any cost.
func TestWrongRegions(t *testing.T) {
	for _, text := range []string{"", "UK", "DE,UK", "DE,DE", "de", "DE, PL", "DE,"} {
		if _, err := ParseRegions(text); err == nil {
			t.Errorf("%q is good", text)
		}
	}
	if got := must(ParseRegions("ES,DE")); !slices.Equal(got, []base.Place{"DE", "ES"}) {
		t.Errorf("got %q", got)
	}
	r := newRig(t)
	r.Regions = []base.Place{"UK"}
	r.refused("the regions are some of DE, PL, ES")
	r.Regions = []base.Place{"PL", "ES"}
	r.refused("the round has only PL, ES, and this run permits only DE. Reason: ")
	if _, err := os.Stat(filepath.Join(r.Root, roundFile)); !os.IsNotExist(err) {
		t.Error("a refused round has a file")
	}
	r.Only = []string{"basic", "restore"}
	for key, region := range r.planned() {
		if region == "DE" {
			t.Errorf("%s is in DE", key)
		}
	}

	for problem, rest := range map[string]string{
		"must permit DE":        `"regions": ["PL"], "region_limit": "x"`,
		"only known regions":    `"regions": ["DE", "UK"], "region_limit": "x"`,
		"needs a reason":        `"regions": ["DE", "PL"], "region_in": ["x"]`,
		"does not permit all":   `"regions": ["DE", "PL", "ES"], "region_in": ["x"], "region_limit": "x"`,
		"must take the region":  `"regions": ["DE", "PL", "ES"], "region_in": ["x"], "command": "x"`,
		"evidence must name it": `"regions": ["DE", "PL", "ES"]`,
	} {
		if !strings.Contains(rest, `"command"`) {
			rest += `, "command": "{common}"`
		}
		_, err := load(fstest.MapFS{"tests/a.json": {Data: []byte(`{"name": "a", "gate": 3, "runs": [{"name": "b", "minutes": 1, "usd": 1, ` + rest + `}]}`)}})
		if err == nil || !strings.Contains(err.Error(), problem) {
			t.Errorf("%s: got %v", problem, err)
		}
	}
}
