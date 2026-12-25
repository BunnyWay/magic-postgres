// Package scale tests a backup and a restore of a large database.
//
// It fills a database with known data, records digests outside of it, and
// compares the restored copy. It needs only a connection text, so it works with
// each image and on each platform. README.md has the steps of a large run.
package scale

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Bytes is a size. Its text form is for example "128MiB" or "80GB".
type Bytes int64

var units = []struct {
	name string
	size float64
}{
	{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10},
	{"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}, {"kB", 1e3}, {"B", 1}, {"", 1},
}

// UnmarshalText reads a size.
func (b *Bytes) UnmarshalText(text []byte) error {
	for _, u := range units {
		number, ok := strings.CutSuffix(string(text), u.name)
		if !ok {
			continue
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
		// The limit also refuses NaN.
		if err != nil || !(n >= 0 && n*u.size < 1<<60) {
			break
		}
		*b = Bytes(math.Round(n * u.size))
		return nil
	}
	return fmt.Errorf("%q is not a size. Use for example 128MiB or 80GB", text)
}

// MarshalText writes a size without rounding.
func (b Bytes) MarshalText() ([]byte, error) { return fmt.Append(nil, int64(b), "B"), nil }

func (b Bytes) String() string {
	switch {
	case b >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(b)/1e9)
	default:
		return fmt.Sprintf("%.1f MB", float64(b)/1e6)
	}
}

const (
	// largeSize is the limit for a run without allow_large, and for a run that is
	// local only.
	largeSize Bytes = 1 << 30
	// maxSize is the largest size of a database or a volume. It is far below the
	// sizes where a calculation overflows.
	maxSize Bytes = 100e12
	// headroom is the part of the volume that must stay free for change files
	// and for the work of Postgres.
	headroom = 0.5

	// These numbers are the worst case, as multiples of the size. We measured up
	// to 2.3 times the size in change files.
	//
	// passes is how often a run reads or writes all data at volume speed: load
	// with its change files (4), check of the source, backup, restore, and check
	// of the copy.
	passes = 8
	// stored is what S3 holds: change files, one full copy, and a reserve.
	stored = 4
	// sent is what goes to S3 and back, with a reserve.
	sent = 8
	// cleanupHours is how long the resources can exist after the time limit.
	cleanupHours = 2

	// maxRunHours is the largest time limit of a run.
	maxRunHours = 7 * 24
	// TotalLimit is the most that all runs together can cost, in USD. It is
	// stronger than the limit of a single run.
	TotalLimit = 500
)

// imageName is a name with a complete digest. It refuses a placeholder.
var imageName = regexp.MustCompile(`^[a-z0-9][A-Za-z0-9._/:-]*@sha256:([0-9a-f]{64})\z`)

const (
	localRegion  = "local"
	localRuntime = "docker"
)

// Spec describes one run. The operator writes it before a run on the platform.
type Spec struct {
	// Size is the physical size of the database.
	Size Bytes `json:"size"`
	// Seed selects the data. The same seed gives the same data.
	Seed string `json:"seed"`
	// AllowLarge confirms a size above 1 GiB.
	AllowLarge bool `json:"allow_large"`
	// Disposable confirms that the run uses only its own resources, and no
	// customer data.
	Disposable bool `json:"disposable"`

	Region  string `json:"region"`
	Runtime string `json:"runtime"`
	// Image has the digest, because a tag can move during the run.
	Image string `json:"image"`

	SourceVolume  Bytes `json:"source_volume"`
	RestoreVolume Bytes `json:"restore_volume"`
	// VolumeSpeed is in bytes per second.
	VolumeSpeed Bytes `json:"volume_speed"`
	// MaxHours is the time limit of the run. After it, no command uses the
	// database or plans a resource.
	MaxHours float64 `json:"max_hours"`
	Budget   *Budget `json:"budget"`
	// Full is only for the host driver. See Full.
	Full *Full `json:"full_volume,omitzero"`
}

// Budget has the current prices, or an allowance for the whole run. The operator
// gives them before the run, so no price in the code becomes old.
type Budget struct {
	// Currency is always USD, because TotalLimit has this currency.
	Currency string `json:"currency"`
	// Limit is for this run. Spent is for all earlier runs, also the open ones.
	Limit float64  `json:"limit"`
	Spent *float64 `json:"spent"`
	// SpentBasis and SpentSource tell where Spent comes from. They are necessary
	// with an allowance. Without them, the output says that the origin is not
	// stated.
	SpentBasis  SpentBasis `json:"spent_basis,omitempty"`
	SpentSource string     `json:"spent_source,omitempty"`

	// Allowance replaces the prices that are unknown.
	Allowance *Allowance `json:"allowance,omitempty"`

	VolumeGBHour  *float64 `json:"volume_gb_hour"`
	StorageGBHour *float64 `json:"storage_gb_hour"`
	// ComputeHour is the price of one instance.
	ComputeHour *float64 `json:"compute_hour"`
	TransferGB  *float64 `json:"transfer_gb"`
	// Free has the reason for each price that is really zero, by the name of the
	// price. A zero without a reason is a price that nobody filled in.
	Free map[string]string `json:"free,omitempty"`
}

// SpentBasis is the kind of the amount in Spent.
type SpentBasis string

const (
	// SpentMeasured is a cost that somebody read on the platform.
	SpentMeasured SpentBasis = "measured"
	// SpentAllocated is the sum of the estimates of all earlier runs.
	SpentAllocated SpentBasis = "allocated"
)

// Allowance is a careful guess of the cost of the whole run, with its cleanup.
// It is for a run without exact prices, and it is never a measured cost.
type Allowance struct {
	USD float64 `json:"usd"`
	// Source tells how the operator found the amount.
	Source string `json:"source"`
}

type namedPrice struct {
	name  string
	value *float64
}

func (b *Budget) prices() []namedPrice {
	return []namedPrice{
		{"volume_gb_hour", b.VolumeGBHour}, {"storage_gb_hour", b.StorageGBHour},
		{"compute_hour", b.ComputeHour}, {"transfer_gb", b.TransferGB},
	}
}

// DefaultSpec returns a small run for a local, disposable database.
func DefaultSpec() Spec {
	return Spec{Size: 128 << 20, Seed: "magic", Region: localRegion, Runtime: localRuntime, VolumeSpeed: 10e6, MaxHours: 2}
}

// local tells if the run is on this computer. Each other name of a region or a
// runtime is the platform.
func (s Spec) local() bool { return s.Region == localRegion && s.Runtime == localRuntime }

// LocalOnly tells if the run needs no budget: it is small, and it stays on this
// computer. If somebody gives a budget, then the run needs all fields.
func (s Spec) LocalOnly() bool {
	return s.local() && s.Size <= largeSize && s.Budget == nil && s.Full == nil
}

// CheckSize compares a measured size of the data with the target. The layout has
// only complete chunks, so a difference of half a chunk is normal.
func (s Spec) CheckSize(measured Bytes) error {
	allowed := 0.03*float64(s.Size) + chunkSize/2
	if math.Abs(float64(measured)-float64(s.Size)) > allowed {
		return fmt.Errorf("the measured size is %v, and the target is %v", measured, s.Size)
	}
	return nil
}

// Estimate is the expected time and the highest expected cost of a run.
type Estimate struct {
	Hours float64 `json:"hours"`
	// Cost is nil if it is unknown. An unknown cost is never zero. It is always
	// an estimate, and never a measured cost.
	Cost *float64 `json:"cost"`
	// Basis tells where Cost comes from. It is empty if Cost is unknown.
	Basis Basis `json:"basis,omitempty"`
	// Checked tells that the cost is below all limits. Only then can the run
	// plan resources.
	Checked bool `json:"checked"`
}

// Basis is the origin of an estimated cost.
type Basis string

const (
	// BasisPrices is a calculation from all prices.
	BasisPrices Basis = "prices"
	// BasisAllowance is the allowance of the operator.
	BasisAllowance Basis = "allowance"
)

// Estimate returns a rough time and the cost in the worst case: the resources
// exist until the time limit, and after it until the end of the cleanup. The
// time does not contain the replay, because that depends on the writes after the
// backup. An allowance replaces the calculated cost. It checks nothing. See
// Preflight.
func (s Spec) Estimate() (e Estimate) {
	if s.VolumeSpeed <= 0 {
		return e
	}
	e.Hours = passes * float64(s.Size) / float64(s.VolumeSpeed) / 3600
	switch b := s.Budget; {
	case b == nil:
	case b.Allowance != nil:
		cost := b.Allowance.USD
		e.Cost, e.Basis = &cost, BasisAllowance
	case !slices.ContainsFunc(b.prices(), func(p namedPrice) bool { return p.value == nil }):
		cost := s.priced(e.Hours)
		e.Cost, e.Basis = &cost, BasisPrices
	}
	return e
}

// priced returns the cost of all parts that have a price.
func (s Spec) priced(hours float64) float64 {
	price := func(p *float64) float64 {
		if p == nil {
			return 0
		}
		return *p
	}
	b := s.Budget
	gb := float64(s.Size) / 1e9
	life := max(hours, s.MaxHours) + cleanupHours
	if s.Full != nil {
		life = max(life, s.Full.LifetimeHours)
	}
	volumes := (float64(s.SourceVolume) + float64(s.RestoreVolume)) / 1e9
	return life*(volumes*price(b.VolumeGBHour)+
		stored*gb*price(b.StorageGBHour)+
		2*price(b.ComputeHour)) +
		sent*gb*price(b.TransferGB)
}

// Preflight returns all reasons to refuse the run. Each comparison is written so
// that NaN is a problem too.
func (s Spec) Preflight() (problems []string) {
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if s.Size < baseSize+chunkSize {
		add("size: smaller than %v", Bytes(baseSize+chunkSize))
	} else if s.Size > maxSize {
		add("size: larger than %v", maxSize)
		return problems // All other numbers follow from the size.
	}
	if s.Seed == "" {
		add("seed: not set")
	}
	if strings.TrimSpace(s.Region) == "" {
		add("region: not set")
	} else if s.Region == localRegion && !s.local() {
		add("region: %s is only for the runtime %s", localRegion, localRuntime)
	}
	if strings.TrimSpace(s.Runtime) == "" {
		add("runtime: not set")
	}
	if s.VolumeSpeed <= 0 {
		add("volume_speed: not set")
	}
	estimate := s.Estimate()
	if s.MaxHours == 0 {
		add("max_hours: not set")
	} else if !(s.MaxHours > 0 && s.MaxHours <= maxRunHours) {
		add("max_hours: use a number up to %d", maxRunHours)
	} else if estimate.Hours > s.MaxHours {
		add("max_hours: the estimate is %.1f hours", estimate.Hours)
	}
	if s.LocalOnly() {
		return problems
	}

	if s.Size > largeSize && !s.AllowLarge {
		add("allow_large: necessary for more than %v", largeSize)
	}
	if !s.Disposable {
		add("disposable: confirm that the run uses only its own resources, and no customer data")
	}
	if digest := imageName.FindStringSubmatch(s.Image); digest == nil || strings.Count(digest[1], digest[1][:1]) == 64 {
		add("image: use a name with a real digest: <name>@sha256:<64 digits>")
	}
	// The cost counts only if each part of it is correct.
	complete := estimate.Cost != nil && s.MaxHours > 0 && s.MaxHours <= maxRunHours
	need := Bytes(float64(s.Size) * (1 + headroom))
	if s.Full != nil {
		problems, need = append(problems, s.fullProblems()...), 0
	}
	for _, v := range []struct {
		name string
		size Bytes
	}{{"source_volume", s.SourceVolume}, {"restore_volume", s.RestoreVolume}} {
		if v.size < need {
			add("%s: %v is too small, use %v", v.name, v.size, need)
		} else if v.size > 2*maxSize {
			add("%s: %v is too large", v.name, v.size)
			complete = false
		}
	}
	if s.Budget == nil {
		add("budget: not set")
		return problems
	}
	return append(problems, s.Budget.problems(estimate, s.priced(estimate.Hours), complete)...)
}

// problems checks the budget. priced is the cost of the parts with a price. Both
// amounts count only if they are complete.
func (b *Budget) problems(estimate Estimate, priced float64, complete bool) (problems []string) {
	add := func(format string, args ...any) {
		problems = append(problems, "budget: "+fmt.Sprintf(format, args...))
	}
	if b.Currency != "USD" {
		add("currency is not USD")
	}
	for _, p := range b.prices() {
		reason, free := b.Free[p.name]
		switch {
		case p.value == nil && b.Allowance != nil && !free:
		// No real price per hour or GB is above the limit for all runs.
		case p.value == nil || !(*p.value >= 0 && *p.value <= TotalLimit):
			add("%s is not a price", p.name)
			complete = false
		case *p.value == 0 && strings.TrimSpace(reason) == "":
			add("%s is zero. Fill in the price, or give the reason in free", p.name)
			complete = false
		case *p.value > 0 && free:
			add("free has a reason for %s, but the price is not zero", p.name)
		}
	}
	for name := range b.Free {
		if !slices.ContainsFunc(b.prices(), func(p namedPrice) bool { return p.name == name }) {
			add("free has the unknown price %q", name)
		}
	}
	if a := b.Allowance; a != nil {
		if !(a.USD > 0 && a.USD <= TotalLimit) {
			add("allowance: usd is not between 0 and %d USD", TotalLimit)
			complete = false
		} else if complete && !(priced <= a.USD) {
			add("allowance: the known prices alone give %.2f USD, and the allowance is %.2f USD", priced, a.USD)
		}
		if !printable(a.Source) {
			add("allowance: source: tell in one line where the amount comes from")
		}
	}
	if !(b.Limit > 0 && b.Limit <= TotalLimit) {
		add("limit is not between 0 and %d USD", TotalLimit)
	} else if complete && !(*estimate.Cost <= b.Limit) {
		add("the estimate is %.2f USD, and the limit is %.2f USD", *estimate.Cost, b.Limit)
	}
	if b.Spent == nil || !(*b.Spent >= 0 && *b.Spent <= math.MaxFloat64) {
		add("spent is not set. Give the measured cost of all earlier runs, or the sum of their estimates")
	} else if complete && !(*b.Spent+*estimate.Cost <= TotalLimit) {
		add("all runs together would cost %.2f USD, and the limit is %d USD", *b.Spent+*estimate.Cost, TotalLimit)
	}
	stated := b.SpentBasis != "" || b.SpentSource != "" || b.Allowance != nil
	if stated && b.SpentBasis != SpentMeasured && b.SpentBasis != SpentAllocated {
		add("spent_basis: use %s or %s", SpentMeasured, SpentAllocated)
	}
	if stated && !printable(b.SpentSource) {
		add("spent_source: tell in one line where the amount comes from")
	}
	return problems
}
