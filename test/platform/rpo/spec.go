// Package rpo specifies one small test of the writes that a crash costs on Magic
// Containers, and checks its evidence. It creates nothing and has no access to
// bunny.net: test/manualrestore/host does the run. README.md has the steps.
package rpo

import (
	"cmp"
	"fmt"
	"regexp"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// Class is where a run happened.
type Class string

const (
	Simulated  Class = "simulated"
	LocalImage Class = "local-image"
	Platform   Class = "platform"
)

// VolumeGB is the size of both volumes.
const VolumeGB = 2

// The hard limits. No specification can change them.
const (
	region       = "DE"
	database     = "db"
	volumeName   = "postgres-data"
	maxData      = scale.Bytes(100e6)
	maxOrders    = 10_000
	maxMinutes   = 60
	maxCleanup   = 60
	maxAllowance = 5
	// The pause between two orders. With more than maxPause, the checker of the package
	// scale cannot tell a slow writer from a pause.
	minPause = 200
	maxPause = 3000
	// maxHold is one upload interval of the image. More only repeats the same moments.
	maxHold = 30
	// looks is how many times a resource must be absent.
	looks = 3
	// markLimit is the longest time from the answer of the crash to the mark in the
	// journal. The mark comes late, so the loss is never too small.
	markLimit = 5 * time.Second
	// skew is the largest expected difference between two clocks.
	skew = 2 * time.Second
)

// Spec is what the operator selects. It has no field for a secret.
type Spec struct {
	Run      string `json:"run"`
	Class    Class  `json:"class"`
	Profile  string `json:"profile"`
	Registry string `json:"registry"`
	Image    string `json:"image"`
	// Minutes limits the test, and Cleanup the time after it.
	Minutes int `json:"minutes"`
	Cleanup int `json:"cleanup_minutes"`
	// PauseMS is the time between two orders in milliseconds. 0 means minPause.
	PauseMS int `json:"pause_ms,omitzero"`
	// HoldS is how many seconds the crash comes later. It moves the crash between two uploads.
	HoldS int `json:"hold_seconds,omitzero"`
	// Allowance is a careful guess for this run, and never a measured cost.
	Allowance float64 `json:"allowance_usd"`
	// Outside is the sum for all other runs, also the open ones. Nil refuses.
	Outside *float64 `json:"outside_usd"`
}

var (
	runName  = regexp.MustCompile(`^[0-9a-f]{8}\z`)
	number   = regexp.MustCompile(`^[0-9]{1,18}\z`)
	systemID = regexp.MustCompile(`^[1-9][0-9]{0,19}\z`)
)

// SourceName, CopyName, and ZoneName are the only resources of a run.
func (s Spec) SourceName() string { return "mpg-rpo-" + s.Run + "-source" }
func (s Spec) CopyName() string   { return "mpg-rpo-" + s.Run + "-copy" }
func (s Spec) ZoneName() string   { return "mpg-rpo-" + s.Run + "-s3" }

// Pause is the time between two orders.
func (s Spec) Pause() time.Duration {
	return time.Duration(cmp.Or(s.PauseMS, minPause)) * time.Millisecond
}

// Hold is how much later the crash comes.
func (s Spec) Hold() time.Duration { return time.Duration(s.HoldS) * time.Second }

// target is the only accepted form of an app of this run.
func (s Spec) target(name, id, pod, volume string) platform.Target {
	return platform.Target{Profile: s.Profile, App: id, Name: name, Region: region, Pod: pod,
		Containers: []platform.TargetContainer{{Name: database, Image: s.Image, Registry: s.Registry}},
		Volume:     platform.TargetVolume{ID: volume, Name: volumeName, GB: VolumeGB}}
}

// Check returns all reasons to refuse the specification.
func (s Spec) Check() (problems []string) {
	need := func(ok bool, format string, args ...any) {
		if !ok {
			problems = append(problems, fmt.Sprintf(format, args...))
		}
	}
	need(runName.MatchString(s.Run), "run: use 8 hexadecimal characters")
	need(s.Class == Simulated || s.Class == LocalImage || s.Class == Platform, "class: use %s, %s, or %s", Simulated, LocalImage, Platform)
	need(number.MatchString(s.Registry), "registry: use its number from the account")
	need(s.Minutes >= 1 && s.Minutes <= maxMinutes, "minutes: use 1 to %d", maxMinutes)
	need(s.Cleanup >= 1 && s.Cleanup <= maxCleanup, "cleanup_minutes: use 1 to %d", maxCleanup)
	need(s.PauseMS == 0 || s.PauseMS >= minPause && s.PauseMS <= maxPause, "pause_ms: use %d to %d", minPause, maxPause)
	need(s.HoldS >= 0 && s.HoldS <= maxHold, "hold_seconds: use 0 to %d", maxHold)
	need(s.Allowance > 0 && s.Allowance <= maxAllowance, "allowance_usd: use more than 0, and %d at most", maxAllowance)
	if s.Outside == nil {
		need(false, "outside_usd: the cost of all other runs is unknown")
	} else {
		need(*s.Outside >= 0 && *s.Outside+s.Allowance <= platform.TotalLimit, "outside_usd: all runs together must cost %d USD at most", platform.TotalLimit)
	}
	if err := s.target("check", "check", "", "").Check(); err != nil {
		problems = append(problems, err.Error())
	}
	return problems
}
