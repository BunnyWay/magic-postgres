package base

import (
	"cmp"
	"encoding/json/v2"
	"fmt"
	"slices"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Place is the region of all apps of a run. It is in the configuration of the run, so the ledger
// and the evidence have it, and it never changes. Nothing is Region, also in older ledgers. The
// zone is always in Region: only there, a zone can have Tier.
type Place string

// Places are the regions that a run can select.
var Places = []Place{Region, "PL", "ES"}

// Code is the name of the region for the platform.
func (p Place) Code() string { return string(cmp.Or(p, Region)) }

// Check refuses each other region.
func (p Place) Check() error {
	if p != "" && !slices.Contains(Places, p) {
		return platform.Plain(fmt.Sprintf("the region must be one of %v", Places))
	}
	return nil
}

// Proves reads the region in the answer of "apps show". The platform permits only this region for
// the app, and shows no pod in a different one. A pod with a name must be in this region.
func (p Place) Proves(show []byte, pod string) error {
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
func (p Place) Holds(list []Instance) error {
	if slices.ContainsFunc(list, func(i Instance) bool { return i.Region != p.Code() }) {
		return Stop("a volume is in a different region than " + p.Code())
	}
	return nil
}
