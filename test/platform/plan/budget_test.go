package plan

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// practical is a run without prices: the operator gives only a careful guess.
func practical(template Template) Spec {
	s := testSpec(template)
	s.Prices, s.Allowance = Prices{}, &scale.Allowance{USD: 12, Source: "twice a similar app"}
	return s
}

// sizes returns the same run with a small, a normal, and the largest database.
func sizes(s Spec) (list []Spec) {
	for _, v := range []struct{ data, volume scale.Bytes }{{50e6, 1e9}, {1e9, 5e9}, {66e9, 100e9}} {
		s.Data, s.Volume, s.AllowLarge, s.WorkHours, s.Limit = v.data, v.volume, true, 24, 90
		list = append(list, s)
	}
	return list
}

func has(problems []string, want string) bool {
	return strings.Contains(strings.Join(problems, "\n"), want)
}

// TestAllowance shows that an allowance replaces prices, and no other check, at
// each size.
func TestAllowance(t *testing.T) {
	for _, template := range []Template{Sidecar, Standalone, Scale} {
		for _, s := range sizes(practical(template)) {
			if problems := s.Preflight(day, nil); len(problems) > 0 {
				t.Errorf("%s, %v: %q", template, s.Data, problems)
			}
			if cost, ok := s.Cost(s.WorkHours + s.CleanupHours); !ok || cost != 12 {
				t.Errorf("%s, %v: the cost is %v, %v", template, s.Data, cost, ok)
			}
		}
	}
	for name, c := range map[string]struct {
		change func(*Spec)
		want   string
	}{
		"no allowance":       {func(s *Spec) { s.Allowance = nil }, "volume_gb_hour"},
		"zero":               {func(s *Spec) { s.Allowance.USD = 0 }, "allowance"},
		"negative":           {func(s *Spec) { s.Allowance.USD = -1 }, "allowance"},
		"NaN":                {func(s *Spec) { s.Allowance.USD = math.NaN() }, "allowance"},
		"endless":            {func(s *Spec) { s.Allowance.USD = math.Inf(1) }, "allowance"},
		"above a round":      {func(s *Spec) { s.Allowance.USD, s.Limit = 1000.01, 1000 }, "allowance"},
		"above its limit":    {func(s *Spec) { s.Limit = 11 }, "estimate"},
		"no source":          {func(s *Spec) { s.Allowance.Source = "" }, "allowance"},
		"secret in source":   {func(s *Spec) { s.Allowance.Source = "token=abc" }, "secret"},
		"below known price":  {func(s *Spec) { s.Prices = testSpec(Sidecar).Prices; s.Prices.EndpointHour = usd(5) }, "known prices"},
		"NaN price":          {func(s *Spec) { s.Prices = testSpec(Sidecar).Prices; s.Prices.EndpointHour = usd(math.NaN()) }, "endpoint_hour"},
		"price without date": {func(s *Spec) { s.Prices.EndpointHour = usd(0.01) }, "prices: read"},
		"endless work":       {func(s *Spec) { s.WorkHours = math.Inf(1) }, "max_hours"},
		"no cleanup":         {func(s *Spec) { s.CleanupHours = 0 }, "cleanup_hours"},
		"endless cleanup":    {func(s *Spec) { s.CleanupHours = math.Inf(1) }, "cleanup_hours"},
		"no volume":          {func(s *Spec) { s.Volume = 0 }, "volume"},
		"no data":            {func(s *Spec) { s.Data = 0 }, "size"},
	} {
		for _, s := range sizes(practical(Standalone)) {
			allowance := *s.Allowance
			s.Allowance = &allowance
			c.change(&s)
			if problems := s.Preflight(day, nil); !has(problems, c.want) {
				t.Errorf("%s, %v: want %q, got %q", name, s.Data, c.want, problems)
			}
		}
	}
	// A bill and an allowance are independent.
	for _, mixed := range []struct {
		Spec
		*Spend
	}{{practical(Sidecar), testSpend(1)}, {testSpec(Sidecar), nil}} {
		if problems := mixed.Spec.Preflight(day, mixed.Spend); len(problems) > 0 {
			t.Errorf("mixed: %q", problems)
		}
	}
}

// TestScaleBudget shows that the scale test gets the same allowance.
func TestScaleBudget(t *testing.T) {
	if b := practical(Scale).scale().Budget; b.Allowance == nil || *b.Allowance != *practical(Scale).Allowance {
		t.Errorf("wrong budget %+v", b)
	}
}

func startWith(t *testing.T, folder Folder, c *clock, spec Spec, spend *Spend) (*rig, error) {
	t.Helper()
	s, err := folder.Start(spec, spend, false)
	if err != nil {
		return nil, err
	}
	r := &rig{s, t, c, folder}
	r.ok(s.RecordImage(ImageCheck{At: c.Now(), Digest: spec.Digest(), Source: "test"}))
	return r, nil
}

func startPractical(t *testing.T) *rig {
	t.Helper()
	c := &clock{now: day}
	r, err := startWith(t, Folder{Dir: t.TempDir(), Now: c.Now}, c, practical(Sidecar), nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestPracticalRun shows that a run without a bill keeps all limits.
func TestPracticalRun(t *testing.T) {
	begin := func(r *rig) error {
		r.t.Helper()
		r.ok(r.RecordImage(ImageCheck{At: r.clock.Now(), Digest: testSpec(Sidecar).Digest(), Source: "test"}))
		r.empty()
		name, err := r.Plan(platform.App, "db")
		r.ok(err)
		_, err = r.Begin(platform.App, name)
		return err
	}
	for name, c := range map[string]struct {
		change func(*rig)
		want   string // Empty if the creation is good.
	}{
		"no bill for hours":    {func(r *rig) { r.clock.Add(3 * time.Hour) }, ""},
		"pause without a bill": {func(r *rig) { r.ok(r.Pause("look")); r.clock.Add(time.Hour) }, "paused"},
	} {
		t.Run(name, func(t *testing.T) {
			r := startPractical(t)
			c.change(r)
			if c.want == "paused" {
				r.ok(r.RecordImage(ImageCheck{At: r.clock.Now(), Digest: testSpec(Sidecar).Digest(), Source: "test"}))
				r.empty()
				r.ok(r.Resume())
				return
			}
			if err := begin(r); c.want == "" {
				r.ok(err)
			} else {
				r.refused(err, c.want)
			}
		})
	}
}

// TestAllowanceWithBill shows that a bill above the plan stops the next creation,
// before the money for the cleanup is gone.
func TestAllowanceWithBill(t *testing.T) {
	c := &clock{now: day}
	spec := practical(Sidecar)
	spec.Limit = 12
	r, err := startWith(t, Folder{Dir: t.TempDir(), Now: c.Now}, c, spec, testSpend(1))
	if err != nil {
		t.Fatal(err)
	}
	r.empty()
	name, err := r.Plan(platform.App, "db")
	r.ok(err)
	r.ok(r.spend(4)) // 3 USD directly after the start, and 12 USD for the rest
	_, err = r.Begin(platform.App, name)
	r.refused(err, "its limit")
}

// TestPracticalEvidence shows that an allowance is never a measured cost.
func TestPracticalEvidence(t *testing.T) {
	run := func(r *rig) *Evidence { return r.finish(nil) }
	e := run(startPractical(t))
	if e.Verdict != VerdictComplete || e.Cost.Measured != nil || e.Cost.Allocated != 12 ||
		e.Cost.Basis != scale.BasisAllowance || e.Cost.Source != "twice a similar app" {
		t.Errorf("%s: %q, %+v", e.Verdict, e.Missing, e.Cost)
	}
	text, err := json.Marshal(e)
	if err != nil || !strings.Contains(string(text), `"measured_usd":null`) || !strings.Contains(string(text), `"allocated_basis":"allowance"`) {
		t.Errorf("the evidence hides that nobody measured the cost: %v\n%s", err, text)
	}

	e = run(start(t, Sidecar))
	if e.Verdict != VerdictIncomplete || !has(e.Missing, "cost") || e.Cost.Measured != nil {
		t.Errorf("no bill after the cleanup: %s, %q, %+v", e.Verdict, e.Missing, e.Cost)
	}
	e = finished(t, nil)
	if e.Cost.Measured == nil || *e.Cost.Measured != 1 || e.Cost.Basis != scale.BasisPrices {
		t.Errorf("measured from 1 to 2 USD: %+v", e.Cost)
	}
}
