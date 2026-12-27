package reliability

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// setting replaces the setting for one test. A person does the same with one edit of platform.Regions.
func setting(t *testing.T, list ...platform.Region) {
	t.Helper()
	before := platform.Regions
	platform.Regions = list
	t.Cleanup(func() { platform.Regions = before })
}

// TestSetting does the same case in each region. Only the setting changes. A stand-in for the
// platform permits all regions, so only the setting decides.
func TestSetting(t *testing.T) {
	owner := slices.Clone(platform.Regions)
	fourth, other := platform.Region{Apps: "XA", Zone: "XA"}, platform.Region{Apps: "XB", Zone: "XC"}
	for _, x := range []struct {
		name    string
		list    []platform.Region
		refused []base.Place
	}{
		{"the setting", owner, []base.Place{"XA", ""}},
		{"only one region", []platform.Region{fourth}, []base.Place{"DE", owner[0].Apps}},
		{"a fourth region", append(slices.Clone(owner), fourth), []base.Place{"XB"}},
		{"a replaced region", append([]platform.Region{other}, owner[1:]...), []base.Place{owner[0].Apps}},
	} {
		t.Run(x.name, func(t *testing.T) {
			setting(t, x.list...)
			for _, e := range x.list {
				c := config(S3Outage)
				c.Region = e.Apps
				f := newFake()
				d := driver(f)
				if s, err := d.Run(t.Context(), root(t), c); err != nil || s.Result != "pass" {
					t.Fatalf("%s: %+v %v", e.Apps, s, err)
				}
				clean(t, f, d)
				if len(f.regions) == 0 || slices.ContainsFunc(f.regions, func(r string) bool { return r != string(e.Apps) }) {
					t.Errorf("the apps are in %q, and not in %s", f.regions, e.Apps)
				}
				if got := f.places[d.Book.Zone.Name]; got != string(e.Zone) {
					t.Errorf("the zone is in %q, and the entry has %s", got, e.Zone)
				}
				var saved Summary
				text, _ := os.ReadFile(filepath.Join(d.dir, evidenceDir, "summary.json"))
				if json.Unmarshal(text, &saved) != nil || saved.Ledger.Config.Region != e.Apps || saved.Ledger.Zone.Region != e.Zone {
					t.Errorf("the evidence does not name %s and %s: %s", e.Apps, e.Zone, text)
				}
			}
			for _, region := range x.refused {
				c, f, dir := config(S3Outage), newFake(), root(t)
				c.Region = region
				_, err := driver(f).Run(t.Context(), dir, c)
				if err == nil || !strings.Contains(err.Error(), "the region of a new run must be one of") {
					t.Errorf("%q: got %v", region, err)
				}
				if made, _ := os.ReadDir(dir); len(made) > 0 || len(f.calls) > 0 {
					t.Errorf("%q: it made %v and sent %q", region, made, f.calls)
				}
				if _, err := Plan(c); err == nil {
					t.Errorf("%q: the dry run accepts it", region)
				}
			}
		})
	}
}
