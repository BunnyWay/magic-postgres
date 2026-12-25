package platform

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/scale"
)

// practical is a run without prices: the operator gives only a careful guess.
func practical(template Template) Spec {
	s := testSpec(template)
	s.Prices, s.Allowance = Prices{}, &scale.Allowance{USD: 12, Source: "twice a similar app"}
	return s
}

func allocated(v float64) Spend {
	return Spend{USD: &v, Basis: scale.SpentAllocated, At: day.Add(-time.Minute), Source: "the reports of all runs"}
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
			if problems := s.Preflight(day, allocated(0), 0); len(problems) > 0 {
				t.Errorf("%s, %v: %q", template, s.Data, problems)
			}
			if cost, ok := s.Cost(s.WorkHours + s.CleanupHours); !ok || cost != 12 {
				t.Errorf("%s, %v: the cost is %v, %v", template, s.Data, cost, ok)
			}
		}
	}
	for name, c := range map[string]struct {
		change func(*Spec, *Spend)
		want   string
	}{
		"no allowance":       {func(s *Spec, _ *Spend) { s.Allowance = nil }, "volume_gb_hour"},
		"zero":               {func(s *Spec, _ *Spend) { s.Allowance.USD = 0 }, "allowance"},
		"negative":           {func(s *Spec, _ *Spend) { s.Allowance.USD = -1 }, "allowance"},
		"NaN":                {func(s *Spec, _ *Spend) { s.Allowance.USD = math.NaN() }, "allowance"},
		"endless":            {func(s *Spec, _ *Spend) { s.Allowance.USD = math.Inf(1) }, "allowance"},
		"above the total":    {func(s *Spec, _ *Spend) { s.Allowance.USD, s.Limit = 500.01, 500 }, "allowance"},
		"above its limit":    {func(s *Spec, _ *Spend) { s.Limit = 11 }, "estimate"},
		"no source":          {func(s *Spec, _ *Spend) { s.Allowance.Source = "" }, "allowance"},
		"secret in source":   {func(s *Spec, _ *Spend) { s.Allowance.Source = "token=abc" }, "secret"},
		"below known price":  {func(s *Spec, _ *Spend) { s.Prices = testSpec(Sidecar).Prices; s.Prices.EndpointHour = usd(5) }, "known prices"},
		"NaN price":          {func(s *Spec, _ *Spend) { s.Prices = testSpec(Sidecar).Prices; s.Prices.EndpointHour = usd(math.NaN()) }, "endpoint_hour"},
		"price without date": {func(s *Spec, _ *Spend) { s.Prices.EndpointHour = usd(0.01) }, "prices: read"},
		"endless work":       {func(s *Spec, _ *Spend) { s.WorkHours = math.Inf(1) }, "max_hours"},
		"no cleanup":         {func(s *Spec, _ *Spend) { s.CleanupHours = 0 }, "cleanup_hours"},
		"endless cleanup":    {func(s *Spec, _ *Spend) { s.CleanupHours = math.Inf(1) }, "cleanup_hours"},
		"no volume":          {func(s *Spec, _ *Spend) { s.Volume = 0 }, "volume"},
		"no data":            {func(s *Spec, _ *Spend) { s.Data = 0 }, "size"},
		"spent unknown":      {func(_ *Spec, m *Spend) { m.USD = nil }, "spent"},
		"spent NaN":          {func(_ *Spec, m *Spend) { m.USD = usd(math.NaN()) }, "spent"},
		"spent no basis":     {func(_ *Spec, m *Spend) { m.Basis = "" }, "spent: basis"},
		"spent other basis":  {func(_ *Spec, m *Spend) { m.Basis = "guess" }, "spent: basis"},
		"spent no source":    {func(_ *Spec, m *Spend) { m.Source = "" }, "spent: source"},
		"spent too old":      {func(_ *Spec, m *Spend) { m.At = day.Add(-25 * time.Hour) }, "spent: older"},
		"all runs":           {func(_ *Spec, m *Spend) { m.USD = usd(488.01) }, "together"},
	} {
		for _, s := range sizes(practical(Standalone)) {
			spend := allocated(0)
			allowance := *s.Allowance
			s.Allowance = &allowance
			c.change(&s, &spend)
			if problems := s.Preflight(day, spend, 0); !has(problems, c.want) {
				t.Errorf("%s, %v: want %q, got %q", name, s.Data, c.want, problems)
			}
		}
	}
	// The total is exact, and an allocation is good for a day.
	last := allocated(488)
	last.At = day.Add(-23 * time.Hour)
	if problems := practical(Sidecar).Preflight(day, last, 0); len(problems) > 0 {
		t.Errorf("exactly the total: %q", problems)
	}
	// The kind of the earlier cost and the kind of the estimate are independent.
	for _, mixed := range []struct {
		Spec
		Spend
	}{{practical(Sidecar), testSpend(1)}, {testSpec(Sidecar), allocated(1)}} {
		if problems := mixed.Spec.Preflight(day, mixed.Spend, 0); len(problems) > 0 {
			t.Errorf("mixed: %q", problems)
		}
	}
}

// TestScaleBudget shows that the scale test gets the same origin of each amount.
func TestScaleBudget(t *testing.T) {
	b := practical(Scale).scale(allocated(3), 0).Budget
	if b.Allowance == nil || *b.Allowance != *practical(Scale).Allowance || *b.Spent != 3 ||
		b.SpentBasis != scale.SpentAllocated || b.SpentSource != "the reports of all runs" {
		t.Errorf("wrong budget %+v", b)
	}
	if b := testSpec(Scale).scale(testSpend(3), 0).Budget; b.Allowance != nil || b.SpentBasis != scale.SpentMeasured {
		t.Errorf("wrong measured budget %+v", b)
	}
	// A sum with an estimate is not a measured cost.
	b = testSpec(Scale).scale(testSpend(3), 4).Budget
	if *b.Spent != 7 || b.SpentBasis != scale.SpentAllocated || !strings.Contains(b.SpentSource, "4.00 USD") {
		t.Errorf("wrong mixed budget %+v", b)
	}
}

func startWith(t *testing.T, folder Folder, c *clock, spec Spec, spend Spend) (*rig, error) {
	t.Helper()
	s, err := folder.Start(spec, spend, false)
	if err != nil {
		return nil, err
	}
	r := &rig{s, t, c, folder}
	r.ok(s.RecordImage(ImageCheck{At: c.Now(), Digest: spec.Digest(), Private: true, Source: "test"}))
	return r, nil
}

func startPractical(t *testing.T, spent float64) *rig {
	t.Helper()
	c := &clock{now: day}
	r, err := startWith(t, Folder{Dir: t.TempDir(), Now: c.Now}, c, practical(Sidecar), allocated(spent))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) next(spend Spend) error {
	r.t.Helper()
	spend.At = r.clock.Now()
	problems, err := r.folder.Preflight(practical(Sidecar), spend)
	r.ok(err)
	if len(problems) > 0 {
		return &refusal{strings.Join(problems, "\n")}
	}
	return nil
}

type refusal struct{ text string }

func (r *refusal) Error() string { return r.text }

// TestInherited shows that a new run cannot forget what the earlier ones took.
func TestInherited(t *testing.T) {
	r := startPractical(t, 10)
	// The first run is still open, and it counts in both kinds.
	r.refused(r.next(allocated(21.99)), "22.00 USD")
	r.ok(r.next(allocated(22)))
	r.refused(r.next(testSpend(480)), "together")
	r.ok(r.Close())
	r.refused(r.next(allocated(21.99)), "22.00 USD")

	second, err := startWith(t, r.folder, r.clock, practical(Sidecar), func() Spend {
		s := allocated(22)
		s.At = r.clock.Now()
		return s
	}())
	r.ok(err)
	// Somebody starts a different run in the meantime.
	r.ok(second.allocate(40))
	second.ok(second.Close())
	r.refused(r.next(allocated(51.99)), "52.00 USD")
	r.ok(r.next(allocated(52)))
	// An allocation never expires, because no bill replaces it.
	r.clock.Add(30 * 24 * time.Hour)
	r.refused(r.next(allocated(51.99)), "52.00 USD")
	r.ok(r.next(testSpend(3))) // The bill has all runs now.
}

// TestMeasuredNeverFalls shows that a bill of one month does not hide older runs.
func TestMeasuredNeverFalls(t *testing.T) {
	r := start(t, Sidecar)
	r.ok(r.spend(7))
	r.ok(r.Close())
	r.clock.Add(billingDelay)
	r.refused(r.next(testSpend(6)), "7.00 USD")
	r.ok(r.next(testSpend(7)))
}

// TestBillIsInherited shows that a high bill also counts for the next allocation.
func TestBillIsInherited(t *testing.T) {
	r := startPractical(t, 10)
	r.ok(r.spend(100))
	r.refused(r.next(allocated(99.99)), "100.00 USD")
	r.ok(r.next(allocated(100)))
}

// TestLateCleanupCosts shows that resources after the reserved time take more
// from the total.
func TestLateCleanupCosts(t *testing.T) {
	r := startPractical(t, 0)
	name := r.app()
	r.clock.Add(12 * time.Hour) // The plan was 6 hours.
	r.refused(r.next(allocated(23.99)), "USD")
	r.ok(r.list(App, "", true, Resource{ID: "a1", Name: name}))
	r.ok(r.list(Volume, "a1", true, Resource{ID: "v1", Name: name + "-data"}))
	_, err := r.BeginDelete(Volume, "v1")
	r.ok(err)
	r.ok(r.list(Volume, "a1", true))
	_, err = r.BeginDelete(App, "a1")
	r.ok(err)
	r.ok(r.list(App, "", true))
	r.clock.Add(settle)
	r.empty()
	r.ok(r.Close())
	r.clock.Add(100 * time.Hour) // After the end, nothing grows.
	r.refused(r.next(allocated(24)), "USD")
	r.ok(r.next(allocated(25)))
}

func (r *rig) allocate(usd float64) error {
	return r.RecordSpend(Spend{USD: &usd, Basis: scale.SpentAllocated, At: r.clock.Now(), Source: "test"})
}

// TestPracticalRun shows that a run without a bill keeps all limits.
func TestPracticalRun(t *testing.T) {
	begin := func(r *rig) error {
		r.t.Helper()
		r.ok(r.RecordImage(ImageCheck{At: r.clock.Now(), Digest: testSpec(Sidecar).Digest(), Private: true, Source: "test"}))
		r.empty()
		name, err := r.Plan(App, "db")
		r.ok(err)
		_, err = r.Begin(App, name)
		return err
	}
	for name, c := range map[string]struct {
		change func(*rig)
		want   string // Empty if the creation is good.
	}{
		"no bill for hours":         {func(r *rig) { r.clock.Add(3 * time.Hour) }, ""},
		"pause without a bill":      {func(r *rig) { r.ok(r.Pause("look")); r.clock.Add(time.Hour) }, "paused"},
		"other run":                 {func(r *rig) { r.ok(r.allocate(488)) }, ""},
		"large other run":           {func(r *rig) { r.ok(r.allocate(488.01)) }, "all runs"},
		"small bill":                {func(r *rig) { r.ok(r.spend(2)) }, ""},
		"large bill":                {func(r *rig) { r.ok(r.spend(495)) }, "all runs"},
		"allocation after the bill": {func(r *rig) { r.ok(r.spend(495)); r.ok(r.allocate(20)) }, "all runs"},
		"old bill":                  {func(r *rig) { r.ok(r.spend(2)); r.clock.Add(2 * time.Hour) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := startPractical(t, 10)
			c.change(r)
			if c.want == "paused" {
				r.ok(r.RecordImage(ImageCheck{At: r.clock.Now(), Digest: testSpec(Sidecar).Digest(), Private: true, Source: "test"}))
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
	r := startPractical(t, 10)
	r.refused(r.allocate(9), "less")
	r.ok(r.spend(2)) // A bill is a different kind, so it can be smaller.
	r.refused(r.spend(1), "less")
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
	name, err := r.Plan(App, "db")
	r.ok(err)
	r.ok(r.spend(4)) // 3 USD directly after the start, and 12 USD for the rest
	_, err = r.Begin(App, name)
	r.refused(err, "its limit")
}

// TestOldBill shows that an old bill does not prove that a run is cheap.
func TestOldBill(t *testing.T) {
	r := start(t, Sidecar)
	r.ok(r.allocate(TotalLimit - r.run().Estimate + 0.01))
	r.clock.Add(3 * time.Hour) // The rest of the time costs less than the estimate.
	r.ok(r.RecordImage(ImageCheck{At: r.clock.Now(), Digest: testSpec(Sidecar).Digest(), Private: true, Source: "test"}))
	r.empty()
	name, err := r.Plan(App, "db")
	r.ok(err)
	_, err = r.Begin(App, name)
	r.refused(err, "all runs")
}

// TestPracticalEvidence shows that an allocation is never a measured cost.
func TestPracticalEvidence(t *testing.T) {
	run := func(r *rig) *Evidence { return r.finish(nil) }
	e := run(startPractical(t, 10))
	if e.Verdict != VerdictComplete || e.Cost.Measured != nil || e.Cost.Allocated != 12 ||
		e.Cost.Basis != scale.BasisAllowance || e.Cost.Source != "twice a similar app" {
		t.Errorf("%s: %q, %+v", e.Verdict, e.Missing, e.Cost)
	}
	text, err := json.Marshal(e)
	if err != nil || !strings.Contains(string(text), `"measured_usd":null`) || !strings.Contains(string(text), `"basis":"allocated"`) {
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
