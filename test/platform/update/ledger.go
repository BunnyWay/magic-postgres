package update

import (
	"encoding/json/v2"
	"fmt"
	"slices"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// The names of the two tracks are the ones of the tool reliability, because its command cleanup
// must read each ledger of this tool.
const (
	persistence = "persistence"
	withZone    = "s3-outage"
)

const (
	maxMinutes   = 60
	maxAllowance = 5
)

// Config is the part of the specification that the ledger has. Its form never changes: the
// command `reliability cleanup` reads it, and this tool reads the one of a persistence run.
type Config struct {
	Track    string `json:"track"`
	Profile  string `json:"profile"`
	Image    string `json:"image"`
	Registry string `json:"registry"`
	// Region has all apps of the run.
	Region    base.Place `json:"region,omitzero"`
	Minutes   int        `json:"minutes"`
	Allowance float64    `json:"allowance_usd"`
	// Outside is only in older results. Nothing reads the value.
	Outside *float64 `json:"outside_usd,omitzero"`
}

// config is what the ledger has for a run with this image.
func (s Spec) config(i Image) Config {
	c := Config{Track: persistence, Profile: s.Profile, Image: i.Name, Registry: s.Registry, Region: s.Region, Minutes: s.Minutes, Allowance: s.Allowance}
	if s.backups() {
		c.Track = withZone
	}
	return c
}

// Check refuses a configuration that is not complete.
func (c Config) Check() error {
	switch {
	case !slices.Contains([]string{persistence, withZone}, c.Track):
		return platform.Plain("the ledger has a different track")
	case c.Minutes < 1 || c.Minutes > maxMinutes:
		return platform.Plain(fmt.Sprintf("the test needs a limit from 1 to %d minutes", maxMinutes))
	case !(c.Allowance > 0 && c.Allowance <= maxAllowance):
		return platform.Plain(fmt.Sprintf("the allowance must be above 0, and %d USD at most", maxAllowance))
	}
	if err := c.Region.Check(); err != nil {
		return err
	}
	return target(c.Profile, c.Region, base.Resource{ID: "check", Name: "check"},
		[]platform.TargetContainer{{Name: database, Image: c.Image, Registry: c.Registry}}).Check()
}

// Account is the profile of the CLI.
func (c Config) Account() string { return c.Profile }

// Parts has the resources of a run.
func (c Config) Parts() base.Parts {
	return base.Parts{App: c.Track, Zone: c.Track == withZone, Volume: volumeName, Region: c.Region}
}

func target(profile string, place base.Place, r base.Resource, containers []platform.TargetContainer) platform.Target {
	return platform.Target{Profile: profile, App: r.ID, Name: r.Name, Region: place.Code(), Pod: r.Pod, Containers: containers,
		Volume: platform.TargetVolume{ID: r.Volume, Name: volumeName, GB: volumeGB}}
}

// persistenceRun is the result of the tool reliability for one image. It has all fields, because an
// unknown one is refused.
type persistenceRun struct {
	Result    string               `json:"result"`
	Track     string               `json:"track"`
	Class     string               `json:"class"`
	Takeover  string               `json:"automatic_takeover"`
	Fencing   string               `json:"fencing"`
	Refusal   string               `json:"product_refusal"`
	Passed    []base.Step          `json:"passed_steps"`
	Failed    *base.Step           `json:"failed_step,omitzero"`
	NotProven []string             `json:"not_proven"`
	Cleanup   string               `json:"cleanup"`
	Problems  string               `json:"problems,omitempty"`
	Ledger    *base.Ledger[Config] `json:"ledger"`
	Ended     time.Time            `json:"ended_at"`
}

// canary accepts only a passed persistence run with exactly this image and this
// registry, whose cleanup was complete. It returns the name of the run.
func (s Spec) canary(i Image, class string) (string, error) {
	var c persistenceRun
	text, err := readFile(i.Canary)
	if err != nil || json.Unmarshal(text, &c, json.RejectUnknownMembers(true)) != nil || c.Ledger == nil || c.Ledger.App == nil {
		return "", platform.Plain("there is no result of a persistence run")
	}
	l := c.Ledger
	switch {
	case c.Class != class || l.Class != class:
		return "", platform.Plain("the persistence run has the class " + c.Class + ", and not " + class)
	case c.Track != persistence || l.Config.Track != persistence:
		return "", platform.Plain("the result is not from a persistence run")
	case c.Result != "pass" || len(c.Passed) == 0 || c.Problems != "":
		return "", platform.Plain("the persistence run did not pass")
	case c.Cleanup != "complete" || !l.Closed || l.App.State != base.Gone || l.App.ID == "" || l.App.Volume == "":
		return "", platform.Plain("the persistence run has no complete cleanup")
	case l.Config.Image != i.Name || l.Config.Registry != s.Registry || l.Config.Profile != s.Profile:
		return "", platform.Plain("the persistence run had a different image, registry, or profile")
	}
	return l.Run, nil
}
