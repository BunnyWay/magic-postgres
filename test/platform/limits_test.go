package platform

import (
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/scale"
)

// TestTotalLimit fixes the limit, so a change in the scale test does not go
// unnoticed.
func TestTotalLimit(t *testing.T) {
	for name, limit := range map[string]int{"platform": TotalLimit, "scale": scale.TotalLimit} {
		if limit != 500 {
			t.Errorf("%s: the limit is %d USD. Only the owner of the budget can change it", name, limit)
		}
	}
}

// TestOwnTotal shows that our higher estimate counts for the total, and not only
// the one of the scale test.
func TestOwnTotal(t *testing.T) {
	s := testSpec(Sidecar)
	cost, _ := s.Cost(s.WorkHours + s.CleanupHours)
	spend := testSpend(TotalLimit - cost + 0.01)
	if problems := s.scale(spend, 0).Preflight(); len(problems) > 0 {
		t.Fatalf("the scale test already refuses: %q", problems)
	}
	if problems := s.Preflight(day, spend, 0); len(problems) != 1 || !strings.Contains(problems[0], "together") {
		t.Errorf("got %q", problems)
	}
}

// TestTotalDuringRun shows that a higher cost of all runs stops the next
// creation, although the run is below its own limit.
func TestTotalDuringRun(t *testing.T) {
	c := &clock{now: day}
	s, err := Folder{Dir: t.TempDir(), Now: c.Now}.Start(testSpec(Sidecar), testSpend(490), false)
	r := &rig{Session: s, t: t, clock: c}
	r.ok(err)
	r.ok(r.RecordImage(ImageCheck{At: c.Now(), Digest: testSpec(Sidecar).Digest(), Private: true, Source: "test"}))
	r.empty()
	name, err := r.Plan(App, "db")
	r.ok(err)
	r.ok(r.spend(499))
	_, err = r.Begin(App, name)
	r.refused(err, "all runs")
}

// TestListFromBeforeDeletion shows that only a list from after a deletion proves
// it.
func TestListFromBeforeDeletion(t *testing.T) {
	r := start(t, Sidecar)
	name := r.app()
	before := r.clock.Now()
	_, err := r.BeginDelete(Volume, "v1")
	r.ok(err)
	r.ok(r.Observe(Listing{Kind: Volume, App: "a1", At: before, Complete: true, Source: "test"}))
	r.state(Volume, name+"-data", Deleting)
}

// TestCloseWaits shows that the last lists must come some time after the last
// deletion.
func TestCloseWaits(t *testing.T) {
	r := start(t, Sidecar)
	r.empty()
	zone, err := r.Plan(Zone, "backup")
	r.ok(err)
	_, err = r.Begin(Zone, zone)
	r.ok(err)
	r.ok(r.list(Zone, "", true, Resource{ID: "z1", Name: zone}))
	_, err = r.BeginDelete(Zone, "z1")
	r.ok(err)
	r.ok(r.list(Zone, "", true))
	r.state(Zone, zone, Gone)
	r.empty()
	r.refused(r.Close(), "list")
	r.clock.Add(settle)
	r.empty()
	r.ok(r.Close())
}

// TestChangedFile shows that a wrong name in the file never leads to a deletion.
func TestChangedFile(t *testing.T) {
	run := Run{ID: "mpv-x", Entries: []*Entry{{Kind: App, Resource: Resource{ID: "a", Name: "production"}, State: Owned, SeenAt: day}}}
	if _, err := run.target(App, "a", day); err == nil {
		t.Error("the run deletes a resource with a different name")
	}
}
