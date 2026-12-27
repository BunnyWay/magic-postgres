package plan

import (
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// TestRoundLimit fixes the limit, so a change in the scale test does not go
// unnoticed.
func TestRoundLimit(t *testing.T) {
	for name, limit := range map[string]int{"platform": platform.RoundLimit, "scale": scale.RoundLimit} {
		if limit != 1000 {
			t.Errorf("%s: the limit is %d USD. Only the owner of the budget can change it", name, limit)
		}
	}
}

// TestListFromBeforeDeletion shows that only a list from after a deletion proves
// it.
func TestListFromBeforeDeletion(t *testing.T) {
	r := start(t, Sidecar)
	name := r.app()
	before := r.clock.Now()
	_, err := r.BeginDelete(platform.Volume, "v1")
	r.ok(err)
	r.ok(r.Observe(Listing{Kind: platform.Volume, App: "a1", At: before, Complete: true, Source: "test"}))
	r.state(platform.Volume, name+"-data", Deleting)
}

// TestCloseWaits shows that the last lists must come some time after the last
// deletion.
func TestCloseWaits(t *testing.T) {
	r := start(t, Sidecar)
	r.empty()
	zone, err := r.Plan(platform.Zone, "backup")
	r.ok(err)
	_, err = r.Begin(platform.Zone, zone)
	r.ok(err)
	r.ok(r.list(platform.Zone, "", true, platform.Resource{ID: "z1", Name: zone}))
	_, err = r.BeginDelete(platform.Zone, "z1")
	r.ok(err)
	r.ok(r.list(platform.Zone, "", true))
	r.state(platform.Zone, zone, Gone)
	r.empty()
	r.refused(r.Close(), "list")
	r.clock.Add(settle)
	r.empty()
	r.ok(r.Close())
}

// TestChangedFile shows that a wrong name in the file never leads to a deletion.
func TestChangedFile(t *testing.T) {
	run := Run{ID: "mpv-x", Entries: []*Entry{{Kind: platform.App, Resource: platform.Resource{ID: "a", Name: "production"}, State: Owned, SeenAt: day}}}
	if _, err := run.target(platform.App, "a", day); err == nil {
		t.Error("the run deletes a resource with a different name")
	}
}
