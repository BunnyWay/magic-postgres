// Package platform plans and records a validation run on Magic Containers.
//
// It keeps the budget, the time limits, and the names of all resources, and it
// proves the cleanup. It has no access to bunny.net: all answers come through
// interfaces. The package fake implements them for simulations, and the package
// bunny reads two lists of the real CLI. README.md has the steps, and the work
// that is necessary before a real run.
package platform

import (
	"bytes"
	"embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BunnyWay/magic-postgres/test/scale"
)

const (
	// TotalLimit is the most that all runs together can cost, in USD. The runs of
	// the package scale count too, so both have the same limit.
	TotalLimit = scale.TotalLimit

	// Repository is the only package that a run accepts. It is private, see
	// docs/private-release.md.
	Repository = "ghcr.io/bunnyway/magic-postgres-candidate"

	// stored and sent are multiples of the data, from the package scale.
	stored = 4
	sent   = 8
	// copies is how many instances, volumes, and endpoints can exist at the same
	// time: the old and the new one of a restore. Plan enforces it.
	copies = 2

	minCleanupHours = 1
	maxCleanupHours = 48
	// minVolume and maxVolume are the limits of the CLI, in whole GB. See the
	// folder templates.
	minVolume = 1
	maxVolume = 100
	// priceAge, spendAge, and allocationAge are how old a price, a measured cost,
	// and a sum of allocations can be.
	priceAge      = 24 * time.Hour
	spendAge      = time.Hour
	allocationAge = 24 * time.Hour
	// skew is the largest expected difference between two clocks.
	skew = 2 * time.Second
)

// Template is the kind of run.
type Template string

const (
	// Sidecar is Postgres as a second container of an app.
	Sidecar Template = "sidecar"
	// Standalone is Postgres alone, with a public endpoint.
	Standalone Template = "standalone"
	// Scale is a run of the package scale.
	Scale Template = "scale"
)

// Spec is what the operator wants. It is never evidence. It has no field for a
// secret or for a command.
type Spec struct {
	// Profile is the profile of the Bunny CLI. It has no default.
	Profile string `json:"profile"`
	// CLIVersion must be the version that the commands were compared with.
	CLIVersion string   `json:"cli_version"`
	Template   Template `json:"template"`
	// Disposable confirms that the run uses only its own resources, and no
	// customer data.
	Disposable bool `json:"disposable"`

	Region        string `json:"region"`
	StorageRegion string `json:"storage_region"`
	StorageTier   string `json:"storage_tier"`
	Image         string `json:"image"`

	// Data is the largest physical size of the database in this run.
	Data        scale.Bytes `json:"data"`
	AllowLarge  bool        `json:"allow_large"`
	Volume      scale.Bytes `json:"volume"`
	VolumeSpeed scale.Bytes `json:"volume_speed"`
	// Seed selects the data of a scale run.
	Seed string `json:"seed"`

	// After WorkHours, only the cleanup continues. CleanupHours is reserved for
	// it, and is part of the cost.
	WorkHours    float64 `json:"work_hours"`
	CleanupHours float64 `json:"cleanup_hours"`

	// Limit is the most that this run can cost, in USD.
	Limit float64 `json:"limit_usd"`
	// Allowance is a careful guess for the whole run, with the cleanup. It
	// replaces the prices that are unknown, and it is never a measured cost.
	Allowance *scale.Allowance `json:"allowance,omitempty"`
	Prices    Prices           `json:"prices_usd"`
}

// Prices are in USD. The operator reads them on the day of the run. With an
// allowance, each of them can be unknown.
type Prices struct {
	Read   time.Time `json:"read_at"`
	Source string    `json:"source"`

	VolumeGBHour  *float64 `json:"volume_gb_hour"`
	StorageGBHour *float64 `json:"storage_gb_hour"`
	// ComputeHour is one instance with all its containers.
	ComputeHour *float64 `json:"compute_hour"`
	TransferGB  *float64 `json:"transfer_gb"`
	// EndpointHour is one public address.
	EndpointHour *float64 `json:"endpoint_hour"`
	// Free has the reason for each price that is really zero.
	Free map[string]string `json:"free,omitempty"`
}

// Spend is the cost of the test runs since the first one. USD is nil if it is
// unknown, and an unknown cost refuses.
//
//   - Measured: a bill of all runs, also of this one.
//   - Allocated: the sum of the estimates of all other runs, also of the open
//     ones and of those outside of the folder. It is never a measured cost.
type Spend struct {
	USD    *float64         `json:"usd"`
	Basis  scale.SpentBasis `json:"basis"`
	At     time.Time        `json:"at"`
	Source string           `json:"source"`
}

func (s Spend) check(now time.Time) error {
	switch {
	case s.USD == nil:
		return errors.New("spent: unknown. Give the bill, or the sum of the estimates, of all earlier runs")
	case s.Basis != scale.SpentMeasured && s.Basis != scale.SpentAllocated:
		return fmt.Errorf("spent: basis: use %s or %s", scale.SpentMeasured, scale.SpentAllocated)
	case !(*s.USD >= 0 && *s.USD <= math.MaxFloat64):
		return errors.New("spent: not an amount")
	case s.At.After(now.Add(skew)):
		return errors.New("spent: the time is in the future")
	}
	age := spendAge
	if s.Basis == scale.SpentAllocated {
		age = allocationAge
	}
	if now.Sub(s.At) > age {
		return fmt.Errorf("spent: older than %v. Look at all runs again", age)
	}
	return checkText("spent: source", s.Source)
}

//go:embed examples
var examples embed.FS

// Example returns a specification that a person must complete. It refuses.
func Example(t Template) (Spec, error) {
	f, err := examples.Open("examples/" + string(t) + ".json")
	if err != nil {
		return Spec{}, err
	}
	defer f.Close()
	return ReadSpec(f)
}

// ReadSpec reads a file, and refuses each unknown, repeated, or misspelled field.
func ReadSpec(r io.Reader) (s Spec, _ error) { return s, decode(r, &s) }

// Decode reads one JSON value, with the same rules as ReadSpec.
func Decode(text []byte, into any) error { return decode(bytes.NewReader(text), into) }

func decode(r io.Reader, into any) error {
	return json.UnmarshalRead(r, into, json.RejectUnknownMembers(true))
}

var (
	// word is a value that can be an argument of the CLI. It never starts with a
	// hyphen, so it is never an option.
	word = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}\z`)
	// imageName has a tag too, because the CLI always sends one. Only the digest
	// selects the image.
	imageName = regexp.MustCompile(`^` + regexp.QuoteMeta(Repository) + `:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}@(sha256:[0-9a-f]{64})\z`)
	// reported is a name from the platform. It can be without the tag.
	reported = regexp.MustCompile(`^` + regexp.QuoteMeta(Repository) + `(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?@(sha256:[0-9a-f]{64})\z`)
	secret   = regexp.MustCompile(`(?i)://[^/\s]*@|(password|passwd|secret|token|access_?key|api[_-]?key)["']?\s*[:=]|bearer\s|gh[a-z]_[a-z0-9]{10}|github_pat_|eyJ[a-z0-9_-]{10}|-----BEGIN|[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}[0-9a-f]{8}-`)
)

// checkText accepts one visible line without a secret. The error never shows the
// text.
func checkText(name, text string) error {
	if strings.TrimSpace(text) == "" || len(text) > 300 || !utf8.ValidString(text) ||
		strings.ContainsFunc(text, func(c rune) bool { return !unicode.IsPrint(c) }) {
		return fmt.Errorf("%s: give one line of text", name)
	}
	if secret.MatchString(text) {
		return fmt.Errorf("%s: the text looks like a secret", name)
	}
	return nil
}

// Digest returns the digest of the image, or nothing if the name is wrong.
func (s Spec) Digest() string {
	if m := imageName.FindStringSubmatch(s.Image); m != nil {
		return m[1]
	}
	return ""
}

// scale returns the same run for the package scale. Its checks apply to each
// template and size.
func (s Spec) scale(spend Spend, reserved float64) scale.Spec {
	budget := &scale.Budget{
		Currency: "USD", Limit: s.Limit,
		VolumeGBHour: s.Prices.VolumeGBHour, StorageGBHour: s.Prices.StorageGBHour,
		ComputeHour: s.Prices.ComputeHour, TransferGB: s.Prices.TransferGB,
	}
	if spend.USD != nil {
		all := *spend.USD + reserved
		budget.Spent, budget.SpentBasis, budget.SpentSource = &all, spend.Basis, strings.TrimSpace(spend.Source)
		if reserved > 0 { // A sum with an estimate is not a measured cost.
			budget.SpentBasis = scale.SpentAllocated
			budget.SpentSource += fmt.Sprintf(", and %.2f USD for runs with a late bill", reserved)
		}
	}
	if a := s.Allowance; a != nil {
		budget.Allowance = &scale.Allowance{USD: a.USD, Source: strings.TrimSpace(a.Source)}
	}
	for name, reason := range s.Prices.Free {
		if name != "endpoint_hour" {
			if budget.Free == nil {
				budget.Free = map[string]string{}
			}
			budget.Free[name] = reason
		}
	}
	return scale.Spec{
		Size: s.Data, Seed: s.Seed, AllowLarge: s.AllowLarge, Disposable: s.Disposable,
		Region: s.Region, Runtime: "magic-containers", Image: s.Image,
		SourceVolume: s.Volume, RestoreVolume: s.Volume, VolumeSpeed: s.VolumeSpeed,
		MaxHours: s.WorkHours, Budget: budget,
	}
}

// Cost is the worst case if all resources exist for some more hours. It is false
// if a part is unknown. An allowance is for the whole run, so a part of the time
// has a part of the allowance. An allowance never replaces a size or a time.
func (s Spec) Cost(hours float64) (float64, bool) {
	priced, all, valid := s.priced(hours)
	a, planned := s.Allowance, s.WorkHours+s.CleanupHours
	switch {
	case !valid || a == nil && !all:
		return 0, false
	case a == nil:
		return priced, true
	case !(a.USD > 0 && a.USD <= TotalLimit) || !(planned > 0 && planned <= 1e6):
		return 0, false
	}
	return max(priced, a.USD*hours/planned), true
}

// Reserve is the part of the cost that is for the cleanup.
func (s Spec) Reserve() float64 {
	all, _ := s.Cost(s.WorkHours + s.CleanupHours)
	work, _ := s.Cost(s.WorkHours)
	return all - work
}

// priced is the worst case of the parts with a price. It rounds up each size and
// time, because the platform can do that too. all tells that no price is
// missing, and valid that no number is wrong.
func (s Spec) priced(hours float64) (usd float64, all, valid bool) {
	p := s.Prices
	all = true
	price := func(v *float64) float64 {
		if v == nil {
			all = false
			return 0
		}
		return *v
	}
	for _, v := range p.list() {
		if v != nil && !(*v >= 0 && *v <= TotalLimit) {
			return 0, false, false
		}
	}
	if !(hours >= 0 && hours <= 1e6) || s.Data <= 0 || s.Volume <= 0 {
		return 0, false, false
	}
	data, volume := math.Ceil(float64(s.Data)/1e9), math.Ceil(float64(s.Volume)/1e9)
	hourly := copies*(volume*price(p.VolumeGBHour)+price(p.ComputeHour)+price(p.EndpointHour)) + stored*data*price(p.StorageGBHour)
	usd = (math.Ceil(hours)+1)*hourly + sent*data*price(p.TransferGB)
	return usd, all, true
}

func (p Prices) list() []*float64 {
	return []*float64{p.VolumeGBHour, p.StorageGBHour, p.ComputeHour, p.TransferGB, p.EndpointHour}
}

// Preflight returns all reasons to refuse a new run. reserved is what other runs
// can still cost.
func (s Spec) Preflight(now time.Time, spend Spend, reserved float64) (problems []string) {
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	check := func(err error) {
		if err != nil {
			add("%v", err)
		}
	}
	if !word.MatchString(s.Profile) {
		add("profile: give the exact profile of the Bunny CLI. There is no default")
	}
	if s.CLIVersion != HelpVersion {
		add("cli_version: the commands were compared with the version %s", HelpVersion)
	}
	switch s.Template {
	case Sidecar, Standalone, Scale:
	default:
		add("template: use %s, %s, or %s", Sidecar, Standalone, Scale)
	}
	if !word.MatchString(s.Region) {
		add("region: not a region")
	}
	if !word.MatchString(s.StorageRegion) {
		add("storage_region: not a region")
	}
	if s.StorageTier != "hdd" && s.StorageTier != "ssd" {
		add("storage_tier: use hdd or ssd")
	} else if s.StorageTier == "ssd" && s.StorageRegion != "DE" {
		add("storage_region: an ssd zone is always in DE")
	}
	if s.Digest() == "" {
		add("image: use %s:<tag>@sha256:<digest>", Repository)
	}
	if !(s.CleanupHours >= minCleanupHours && s.CleanupHours <= maxCleanupHours) {
		add("cleanup_hours: use %d to %d", minCleanupHours, maxCleanupHours)
	}

	if gb := s.Volume / 1e9; s.Volume%1e9 != 0 || gb < minVolume || gb > maxVolume {
		add("volume: use whole GB, from %d to %d", minVolume, maxVolume)
	}

	p := s.Prices
	if a := s.Allowance; a != nil {
		check(checkText("allowance: source", a.Source))
	}
	if s.Allowance == nil || slices.ContainsFunc(p.list(), func(v *float64) bool { return v != nil }) {
		if age := now.Sub(p.Read); age > priceAge || age < -skew {
			add("prices: read them on the day of the run")
		}
		check(checkText("prices: source", p.Source))
	}
	for name, reason := range p.Free {
		check(checkText("prices: free "+name, reason))
	}
	reason, free := p.Free["endpoint_hour"]
	switch e := p.EndpointHour; {
	case e == nil && s.Allowance != nil && !free:
	case e == nil || !(*e >= 0 && *e <= TotalLimit):
		add("prices: endpoint_hour is not a price")
	case *e == 0 && strings.TrimSpace(reason) == "":
		add("prices: endpoint_hour is zero. Give the reason in free")
	case *e > 0 && free:
		add("prices: free has a reason for endpoint_hour, but the price is not zero")
	}
	if !(s.Limit > 0 && s.Limit <= TotalLimit) {
		add("limit_usd: use more than 0, and %d at most", TotalLimit)
	}
	check(spend.check(now))
	problems = append(problems, s.scale(spend, reserved).Preflight()...)

	cost, known := s.Cost(s.WorkHours + s.CleanupHours)
	if !known {
		add("budget: the cost is unknown")
		return problems
	}
	if priced, _, _ := s.priced(s.WorkHours + s.CleanupHours); s.Allowance != nil && !(priced <= s.Allowance.USD) {
		add("budget: the known prices alone give %.2f USD, and the allowance is %.2f USD", priced, s.Allowance.USD)
	}
	if !(cost <= s.Limit) {
		add("budget: the estimate is %.2f USD, and the limit is %.2f USD", cost, s.Limit)
	}
	if spend.USD == nil || !(reserved >= 0) || !(*spend.USD+reserved+cost <= TotalLimit) {
		add("budget: all runs together must cost %d USD at most. This run needs %.2f USD", TotalLimit, cost)
	}
	return problems
}
