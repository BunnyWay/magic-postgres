// Package fake is a stand-in for bunny.net, for tests and for simulations. It is
// in memory, and it starts no program. Its answers say nothing about the real
// platform: each ID starts with SIMULATED, and all prices are invented.
package fake

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// Secret is in each error text and output. It must never appear in a file or in
// a log.
const Secret = "SIMULATED-secret-text"

// Source is the origin of all answers.
const Source = "SIMULATED, no real platform"

const (
	manifest = `{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
"annotations": {"note": "SIMULATED"}, "config": {}, "layers": [{}]}`
)

// Faults breaks the stand-in. Drop and lose work only one time.
type Faults struct {
	// LoseCreate creates the resource, and returns an error.
	LoseCreate bool
	// DropCreate creates nothing, and returns an error.
	DropCreate bool
	// Twice creates each app two times.
	Twice bool
	// LoseDelete deletes, and returns an error.
	LoseDelete bool
	// KeepDeleted is how many deletions have no effect.
	KeepDeleted  int
	FailStop     bool
	PartialLists bool
	OtherImage   bool

	Public        bool
	OtherManifest bool
	NoCost        bool
	Cost          float64
	FailCase      string
}

type item struct {
	kind platform.Kind
	platform.Resource
}

// Platform implements all interfaces of the package platform.
type Platform struct {
	Faults Faults
	// Before and After get each command.
	Before, After func(call string)

	mu     sync.Mutex
	now    time.Time
	items  []item
	calls  []string
	number int
	image  string
}

// New returns an account that already has an app and a zone of somebody else.
func New(now time.Time) *Platform {
	return &Platform{now: now, items: []item{
		{platform.App, platform.Resource{ID: "SIMULATED-foreign-1", Name: "production-app"}},
		{platform.Zone, platform.Resource{ID: "SIMULATED-foreign-2", Name: "production-zone"}},
	}}
}

// Now is a clock that moves with each look, with each command, and with Wait.
func (p *Platform) Now() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.now = p.now.Add(time.Millisecond)
	return p.now
}

// Advance moves the clock.
func (p *Platform) Advance(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.now = p.now.Add(d)
}

// Wait moves the clock, and does not really wait.
func (p *Platform) Wait(ctx context.Context, d time.Duration) error {
	p.Advance(d)
	return ctx.Err()
}

// Spec completes an example with invented values.
func (p *Platform) Spec(t platform.Template) (platform.Spec, error) {
	s, err := platform.Example(t)
	if err != nil {
		return s, err
	}
	price := func(v float64) *float64 { return &v }
	s.Profile, s.Disposable = "SIMULATED", true
	s.Image = fmt.Sprintf("%s:simulated@sha256:%x", platform.Repository, sha256.Sum256([]byte(manifest)))
	s.Allowance = nil
	s.Prices = platform.Prices{
		Read: p.Now(), Source: Source,
		VolumeGBHour: price(0.0001), StorageGBHour: price(0.0001), ComputeHour: price(0.01),
		TransferGB: price(0.001), EndpointHour: price(0.01),
	}
	return s, nil
}

// Practical returns a run without prices and without a bill.
func (p *Platform) Practical(t platform.Template) (platform.Spec, platform.Spend, error) {
	s, err := p.Spec(t)
	zero := 0.0
	s.Prices, s.Allowance = platform.Prices{}, &scale.Allowance{USD: 8, Source: Source}
	return s, platform.Spend{USD: &zero, Basis: scale.SpentAllocated, At: p.Now(), Source: "SIMULATED, no earlier run"}, err
}

// Calls returns all commands.
func (p *Platform) Calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

// Left returns the names of everything that exists.
func (p *Platform) Left() (names []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, i := range p.items {
		names = append(names, i.Name)
	}
	slices.Sort(names)
	return names
}

// Run reads the arguments like the CLI, and changes only the memory.
func (p *Platform) Run(ctx context.Context, c platform.Command) (platform.Answer, error) {
	call := strings.Join(c.Args(), " ")
	if p.Before != nil {
		p.Before(call)
	}
	a, err := p.run(c)
	if p.After != nil {
		p.After(call)
	}
	return a, err
}

func (p *Platform) run(c platform.Command) (a platform.Answer, _ error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.now = p.now.Add(time.Second)
	args := c.Args()
	p.calls = append(p.calls, strings.Join(args, " "))
	broken := errors.New("password=" + Secret)
	option := func(name string) string {
		if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	if option("--profile") == "" || option("--output") != "json" {
		return a, broken
	}
	first := func() string { return args[len(strings.Fields(string(c.Op())))] }

	switch c.Op() {
	case platform.ListApps, platform.ListZones, platform.ListVolumes:
		kind := map[platform.Op]platform.Kind{
			platform.ListApps: platform.App, platform.ListZones: platform.Zone, platform.ListVolumes: platform.Volume,
		}[c.Op()]
		a.Complete = !p.Faults.PartialLists
		for _, i := range p.items {
			if i.kind == kind && i.App == option("--id") && a.Complete {
				a.Resources = append(a.Resources, i.Resource)
			}
		}
		return a, nil

	case platform.ShowApp:
		if p.find(platform.App, option("--id")) < 0 {
			return a, broken
		}
		a.Facts = platform.Facts{Image: p.image, Region: "DE", Runtime: "SIMULATED", CPU: "SIMULATED", Memory: "SIMULATED", Volume: "SIMULATED"}
		if p.Faults.OtherImage {
			a.Facts.Image = platform.Repository + "@sha256:" + strings.Repeat("ab", 32)
		}
		return a, nil

	case platform.CreateZone, platform.DeployApp:
		if p.Faults.DropCreate {
			p.Faults.DropCreate = false
			return a, broken
		}
		var created platform.Resource
		if c.Op() == platform.CreateZone {
			created = p.create(platform.Zone, first(), "")
		} else {
			p.image = first()
			for i := 0; i == 0 || i == 1 && p.Faults.Twice; i++ {
				created = p.create(platform.App, option("--name"), "")
				p.create(platform.Volume, option("--name")+"-data", created.ID)
			}
		}
		if p.Faults.LoseCreate {
			p.Faults.LoseCreate = false
			return a, broken
		}
		a.Resources = []platform.Resource{created}
		return a, nil

	case platform.UndeployApp:
		if p.Faults.FailStop || p.find(platform.App, option("--id")) < 0 {
			return a, broken
		}
		return a, nil

	case platform.DeleteApp, platform.DeleteZone, platform.RemoveVolume:
		kind, id := platform.App, option("--id")
		if c.Op() != platform.DeleteApp {
			kind, id = platform.Zone, first()
		}
		if c.Op() == platform.RemoveVolume {
			kind = platform.Volume
		}
		i := p.find(kind, id)
		if i < 0 {
			return a, broken
		}
		if p.Faults.KeepDeleted > 0 {
			p.Faults.KeepDeleted--
			return a, nil
		}
		p.items = slices.Delete(p.items, i, i+1)
		if p.Faults.LoseDelete {
			p.Faults.LoseDelete = false
			return a, broken
		}
		return a, nil
	}
	return a, broken
}

func (p *Platform) create(kind platform.Kind, name, app string) platform.Resource {
	p.number++
	r := platform.Resource{ID: fmt.Sprintf("SIMULATED-%s-%d", kind, p.number), Name: name, App: app}
	p.items = append(p.items, item{kind, r})
	return r
}

func (p *Platform) find(kind platform.Kind, id string) int {
	return slices.IndexFunc(p.items, func(i item) bool { return i.kind == kind && i.ID == id })
}

// Manifest implements platform.Registry.
func (p *Platform) Manifest(context.Context, string) ([]byte, error) {
	if p.Faults.OtherManifest {
		return []byte(manifest + " "), nil
	}
	return []byte(manifest), nil
}

// Anonymous implements platform.Registry.
func (p *Platform) Anonymous(context.Context, string) (bool, error) { return p.Faults.Public, nil }

// Spent implements platform.Meter.
func (p *Platform) Spent(context.Context) (platform.Spend, error) {
	s := platform.Spend{Basis: scale.SpentMeasured, At: p.Now(), Source: Source}
	if !p.Faults.NoCost {
		cost := 1 + p.Faults.Cost
		s.USD = &cost
	}
	return s, nil
}

// Check implements platform.Checker. It checks nothing.
func (p *Platform) Check(_ context.Context, name string, _ platform.Resource) (bool, []byte, error) {
	return name != p.Faults.FailCase, []byte("password=" + Secret), nil
}
