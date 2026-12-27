package base

import (
	"encoding/json/v2"
	"slices"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Place is a region of the platform. The setting platform.Regions has the ones for new runs.
type Place = platform.Place

// Tier is the kind of all zones.
const Tier = "ssd"

// Proves reads the region in the answer of "apps show". The platform permits only this region for
// the app, and shows no pod in a different one. A pod with a name must be in this region.
func Proves(p Place, show []byte, pod string) error {
	var app struct {
		Settings struct {
			Allowed  []string `json:"allowedRegionIds"`
			Required []string `json:"requiredRegionIds"`
		} `json:"regionSettings"`
		Overview struct {
			Regions []struct {
				Region string `json:"region"`
				Pods   []struct {
					Name string `json:"name"`
				} `json:"pods"`
			} `json:"regions"`
		} `json:"overview"`
	}
	if json.Unmarshal(show, &app) != nil || len(app.Settings.Allowed) == 0 || len(app.Settings.Required) == 0 {
		return platform.Plain("apps show does not name the region of the app")
	}
	for _, region := range slices.Concat(app.Settings.Allowed, app.Settings.Required) {
		if region != p.Code() {
			return Stop("the app can run in a different region than " + p.Code())
		}
	}
	found := pod == ""
	for _, r := range app.Overview.Regions {
		if len(r.Pods) > 0 && r.Region != p.Code() {
			return Stop("the app runs in a different region than " + p.Code())
		}
		for _, x := range r.Pods {
			found = found || x.Name == pod
		}
	}
	if !found {
		return platform.Plain("apps show does not name the region of the pod yet")
	}
	return nil
}

// Instance is one place of a volume.
type Instance struct {
	Region string `json:"region"`
}

// Holds refuses a volume in a different region. A volume without an instance shows no region, so
// Proves is necessary too.
func Holds(p Place, list []Instance) error {
	if slices.ContainsFunc(list, func(i Instance) bool { return i.Region != p.Code() }) {
		return Stop("a volume is in a different region than " + p.Code())
	}
	return nil
}
