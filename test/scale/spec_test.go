package scale

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
)

func TestBytes(t *testing.T) {
	for text, want := range map[string]Bytes{
		"128MiB": 128 << 20, "80GB": 80e9, "1 GiB": 1 << 30, "10MB": 10e6, "7": 7, "1.5GB": 1.5e9,
	} {
		var got Bytes
		if err := got.UnmarshalText([]byte(text)); err != nil || got != want {
			t.Errorf("%s: got %d, %v", text, got, err)
		}
	}
	for _, text := range []string{"", "GB", "-1GB", "80 gigs", "NaNGB", "1e30GB", "InfGB"} {
		var got Bytes
		if err := got.UnmarshalText([]byte(text)); err == nil {
			t.Errorf("%q gives %d, and no error", text, got)
		}
	}
}

// TestDefaultIsSmall shows that nobody starts a large run by accident.
func TestDefaultIsSmall(t *testing.T) {
	s := DefaultSpec()
	if s.Size > 256<<20 {
		t.Errorf("the default size is %v", s.Size)
	}
	if problems := s.Preflight(); len(problems) > 0 {
		t.Errorf("the default is refused: %q", problems)
	}
}

func TestLayout(t *testing.T) {
	s := DefaultSpec()
	if n := s.Layout().Chunks; n < 2 {
		t.Errorf("the default has %d chunks, too few to test a resume", n)
	}
	s.Size = 80e9
	l := s.Layout()
	if size := float64(l.Size()); math.Abs(size-80e9) > 80e9*0.01 {
		t.Errorf("80 GB gives %v", l.Size())
	}
	if l.Seed != s.Seed || l.Version != LayoutVersion {
		t.Errorf("layout %+v", l)
	}
}

// TestCheckSize shows that the measured size must be near the target.
func TestCheckSize(t *testing.T) {
	for _, c := range []struct {
		target, measured Bytes
		good             bool
	}{
		{80e9, 80e9, true}, {80e9, 78e9, true}, {80e9, 82e9, true},
		{80e9, 77e9, false}, {80e9, 83e9, false}, {80e9, 0, false}, {80e9, 120e9, false},
		{128 << 20, 142e6, true}, {128 << 20, 108e6, false}, {128 << 20, 160e6, false},
	} {
		if err := (Spec{Size: c.target}).CheckSize(c.measured); (err == nil) != c.good {
			t.Errorf("%v for the target %v: %v", c.measured, c.target, err)
		}
	}
	// Each target accepts the size that its own layout gives.
	for size := Bytes(baseSize + chunkSize); size < 5e9; size += 7_000_001 {
		s := Spec{Size: size}
		if err := s.CheckSize(s.Layout().Size()); err != nil {
			t.Fatal(err)
		}
	}
}

const testImage = "registry.example/magic-postgres:19.0-v2.rc1@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func price(p float64) *float64 { return &p }

// large returns a complete specification of a large run.
func large() Spec {
	return Spec{
		Size: 80e9, Seed: "a", AllowLarge: true, Disposable: true,
		Region: "DE", Runtime: "magic-containers", Image: testImage,
		SourceVolume: 120e9, RestoreVolume: 120e9, VolumeSpeed: 10e6, MaxHours: 24,
		Budget: &Budget{Currency: "USD", Limit: 50, Spent: price(0), VolumeGBHour: price(0.0002),
			StorageGBHour: price(0.0001), ComputeHour: price(0.1), TransferGB: price(0.01)},
	}
}

// small returns a complete specification of a small run on the platform.
func small() Spec {
	s := large()
	s.Size, s.AllowLarge, s.SourceVolume, s.RestoreVolume = 128<<20, false, 1e9, 1e9
	return s
}

// TestPreflight changes one part of a complete run. A small run on the platform
// has the same rules as a large one.
func TestPreflight(t *testing.T) {
	t.Run("large", func(t *testing.T) { testPreflight(t, large) })
	t.Run("small", func(t *testing.T) { testPreflight(t, small) })
	s := large()
	s.AllowLarge = false
	if problems := s.Preflight(); len(problems) != 1 || !strings.Contains(problems[0], "allow_large") {
		t.Errorf("a large run without confirmation: %q", problems)
	}
	// A local run needs a time limit too.
	s = DefaultSpec()
	s.MaxHours = 0
	if problems := s.Preflight(); len(problems) != 1 {
		t.Errorf("a local run without a time limit: %q", problems)
	}
}

func testPreflight(t *testing.T, complete func() Spec) {
	if problems := complete().Preflight(); len(problems) > 0 {
		t.Fatalf("a complete run is refused: %q", problems)
	}
	digest := func(text string) func(*Spec) { return func(s *Spec) { s.Image = "example@sha256:" + text } }
	for name, c := range map[string]struct {
		want   string
		change func(*Spec)
	}{
		"not disposable":      {"disposable", func(s *Spec) { s.Disposable = false }},
		"no region":           {"region", func(s *Spec) { s.Region = "" }},
		"empty region":        {"region", func(s *Spec) { s.Region = " " }},
		"local region":        {"region", func(s *Spec) { s.Region = "local" }},
		"no runtime":          {"runtime", func(s *Spec) { s.Runtime = "" }},
		"no seed":             {"seed", func(s *Spec) { s.Seed = "" }},
		"small source volume": {"source_volume", func(s *Spec) { s.SourceVolume = s.Size }},
		"no restore volume":   {"restore_volume", func(s *Spec) { s.RestoreVolume = 0 }},
		"huge volume":         {"source_volume", func(s *Spec) { s.SourceVolume = math.MaxInt64 }},
		"no speed":            {"volume_speed", func(s *Spec) { s.VolumeSpeed = 0 }},
		"small":               {"size: smaller than", func(s *Spec) { s.Size = 1000 }},
		"negative size":       {"size: smaller than", func(s *Spec) { s.Size = math.MinInt64 }},
		"huge":                {"size: larger than", func(s *Spec) { s.Size = math.MaxInt64 }},

		"short time":    {"max_hours", func(s *Spec) { s.MaxHours = s.Estimate().Hours / 2 }},
		"no time limit": {"max_hours: not set", func(s *Spec) { s.MaxHours = 0 }},
		"NaN hours":     {"max_hours", func(s *Spec) { s.MaxHours = math.NaN() }},
		"endless":       {"max_hours", func(s *Spec) { s.MaxHours = math.Inf(1) }},
		"a year":        {"max_hours", func(s *Spec) { s.MaxHours = 8760 }},

		"no image":            {"image", func(s *Spec) { s.Image = "" }},
		"moving tag":          {"image", func(s *Spec) { s.Image = "example:latest" }},
		"placeholder digest":  {"image", digest("<digest>")},
		"placeholder name":    {"image", func(s *Spec) { s.Image = strings.Replace(testImage, "registry.example/magic-postgres", "<name>", 1) }},
		"short digest":        {"image", digest("0123")},
		"63 digits":           {"image", digest(testImage[len(testImage)-63:])},
		"65 digits":           {"image", digest(testImage[len(testImage)-64:] + "0")},
		"not hexadecimal":     {"image", digest(strings.Repeat("0123456g", 8))},
		"capital letters":     {"image", digest(strings.Repeat("0123456F", 8))},
		"only zeros":          {"image", digest(strings.Repeat("0", 64))},
		"line after digest":   {"image", func(s *Spec) { s.Image = testImage + "\n" }},
		"digest without name": {"image", func(s *Spec) { s.Image = strings.TrimPrefix(testImage, "registry.example/magic-postgres:19.0-v2.rc1") }},

		"no budget":         {"budget: not set", func(s *Spec) { s.Budget = nil }},
		"small budget":      {"budget: the estimate", func(s *Spec) { s.Budget.Limit = 0.01 }},
		"no limit":          {"budget: limit", func(s *Spec) { s.Budget.Limit = 0 }},
		"NaN limit":         {"budget: limit", func(s *Spec) { s.Budget.Limit = math.NaN() }},
		"endless limit":     {"budget: limit", func(s *Spec) { s.Budget.Limit = math.Inf(1) }},
		"above the cap":     {"budget: limit", func(s *Spec) { s.Budget.Limit = 500.01 }},
		"other currency":    {"budget: currency", func(s *Spec) { s.Budget.Currency = "EUR" }},
		"spent not set":     {"budget: spent", func(s *Spec) { s.Budget.Spent = nil }},
		"spent is negative": {"budget: spent", func(s *Spec) { *s.Budget.Spent = -1 }},
		"cap used up":       {"budget: all runs", func(s *Spec) { *s.Budget.Spent = 499 }},
		"basis alone":       {"budget: spent_source", func(s *Spec) { s.Budget.SpentBasis = SpentMeasured }},
		"source alone":      {"budget: spent_basis", func(s *Spec) { s.Budget.SpentSource = "invoice" }},
		"no price":          {"budget: storage_gb_hour", func(s *Spec) { s.Budget.StorageGBHour = nil }},
		"negative price":    {"budget: transfer_gb", func(s *Spec) { *s.Budget.TransferGB = -1 }},
		"NaN price":         {"budget: compute_hour", func(s *Spec) { *s.Budget.ComputeHour = math.NaN() }},
		"endless price":     {"budget: compute_hour", func(s *Spec) { *s.Budget.ComputeHour = math.Inf(1) }},
		"overflow":          {"budget: volume_gb_hour", func(s *Spec) { *s.Budget.VolumeGBHour = math.MaxFloat64 }},
		"zero price":        {"budget: transfer_gb", func(s *Spec) { *s.Budget.TransferGB = 0 }},
		"zero, empty reason": {"budget: transfer_gb", func(s *Spec) {
			*s.Budget.TransferGB = 0
			s.Budget.Free = map[string]string{"transfer_gb": "  "}
		}},
		"reason for a real price": {"budget: free", func(s *Spec) { s.Budget.Free = map[string]string{"transfer_gb": "inside the region"} }},
		"reason for a wrong name": {"budget: free", func(s *Spec) { s.Budget.Free = map[string]string{"transfer": "inside the region"} }},
	} {
		s := complete()
		c.change(&s)
		problems := s.Preflight()
		if len(problems) != 1 || !strings.Contains(problems[0], c.want) {
			t.Errorf("%s: got %q, want %q", name, problems, c.want)
		}
	}
	s := complete()
	*s.Budget.TransferGB = 0
	s.Budget.Free = map[string]string{"transfer_gb": "Storage and app are in the same region."}
	if problems := s.Preflight(); len(problems) > 0 {
		t.Errorf("a zero price with a reason is refused: %q", problems)
	}
}

// allowed returns the same run without prices.
func allowed(s Spec) Spec {
	s.Budget = &Budget{Currency: "USD", Limit: 50, Spent: price(460), SpentBasis: SpentAllocated, SpentSource: "the estimates of runs 1 to 3",
		Allowance: &Allowance{USD: 40, Source: "twice the cost of a similar app"}}
	return s
}

// TestAllowance shows that an allowance replaces missing prices, and no other
// check. The sum of all runs is exactly at the limit.
func TestAllowance(t *testing.T) {
	if TotalLimit != 500 {
		t.Errorf("all runs together can cost %d USD", TotalLimit)
	}
	for size, complete := range map[string]func() Spec{"large": large, "small": small} {
		s := allowed(complete())
		if problems := s.Preflight(); len(problems) > 0 {
			t.Fatalf("%s: refused: %q", size, problems)
		}
		if e := s.Estimate(); e.Cost == nil || *e.Cost != 40 || e.Basis != BasisAllowance || e.Checked {
			t.Errorf("%s: %+v", size, e)
		}
		for name, c := range map[string]struct {
			want   string
			change func(*Spec)
		}{
			"no allowance":          {"budget: volume_gb_hour", func(s *Spec) { s.Budget.Allowance = nil }},
			"zero":                  {"budget: allowance", func(s *Spec) { s.Budget.Allowance.USD = 0 }},
			"negative":              {"budget: allowance", func(s *Spec) { s.Budget.Allowance.USD = -1 }},
			"NaN":                   {"budget: allowance", func(s *Spec) { s.Budget.Allowance.USD = math.NaN() }},
			"endless":               {"budget: allowance", func(s *Spec) { s.Budget.Allowance.USD = math.Inf(1) }},
			"above the cap":         {"budget: allowance", func(s *Spec) { s.Budget.Allowance.USD = 500.01 }},
			"above the limit":       {"budget: the estimate", func(s *Spec) { s.Budget.Limit = 39.99 }},
			"no source":             {"budget: allowance: source", func(s *Spec) { s.Budget.Allowance.Source = "" }},
			"source with a control": {"budget: allowance: source", func(s *Spec) { s.Budget.Allowance.Source = "a\nb" }},
			"below the prices":      {"budget: allowance", func(s *Spec) { s.Budget.ComputeHour = price(1) }}, // 2 for 26 hours
			"placeholder price":     {"budget: compute_hour is zero", func(s *Spec) { s.Budget.ComputeHour = price(0) }},
			"negative price":        {"budget: compute_hour", func(s *Spec) { s.Budget.ComputeHour = price(-1) }},
			"no limit":              {"budget: limit", func(s *Spec) { s.Budget.Limit = 0 }},
			"cap used up":           {"budget: all runs", func(s *Spec) { *s.Budget.Spent = 460.01 }},
			"spent not set":         {"budget: spent is not", func(s *Spec) { s.Budget.Spent = nil }},
			"no basis":              {"budget: spent_basis", func(s *Spec) { s.Budget.SpentBasis = "" }},
			"unknown basis":         {"budget: spent_basis", func(s *Spec) { s.Budget.SpentBasis = "guess" }},
			"spent without source":  {"budget: spent_source", func(s *Spec) { s.Budget.SpentSource = " " }},
			"zero without source":   {"budget: spent_source", func(s *Spec) { *s.Budget.Spent, s.Budget.SpentSource = 0, "" }},
			"no time limit":         {"max_hours", func(s *Spec) { s.MaxHours = 0 }},
			"not disposable":        {"disposable", func(s *Spec) { s.Disposable = false }},
			"moving tag":            {"image", func(s *Spec) { s.Image = "example:latest" }},
			"small volume":          {"source_volume", func(s *Spec) { s.SourceVolume = s.Size }},
		} {
			s := allowed(complete())
			c.change(&s)
			problems := s.Preflight()
			if name == "no allowance" { // Then all prices are necessary.
				if len(problems) == 4 && strings.Contains(problems[0], c.want) {
					continue
				}
			} else if len(problems) == 1 && strings.Contains(problems[0], c.want) {
				continue
			}
			t.Errorf("%s, %s: got %q, want %q", size, name, problems, c.want)
		}
		// The whole run has the allowance, also if some prices are known.
		s.Budget.ComputeHour = price(0.1)
		if problems := s.Preflight(); len(problems) > 0 || *s.Estimate().Cost != 40 {
			t.Errorf("%s: with one price: %q", size, problems)
		}
	}
	if e := large().Estimate(); e.Basis != BasisPrices {
		t.Errorf("with all prices: %+v", e)
	}
}

// TestLocalOnly shows that only a small run on this computer can miss the
// budget, and that a budget is never ignored.
func TestLocalOnly(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Spec)
		want   []string // empty if the run is good
	}{
		"local":               {func(*Spec) {}, nil},
		"platform":            {func(s *Spec) { s.Runtime, s.Region = "magic-containers", "DE" }, []string{"budget: not set", "image", "source_volume", "restore_volume", "disposable"}},
		"platform, no region": {func(s *Spec) { s.Runtime = "magic-containers" }, []string{"budget: not set", "region"}},
		"other region":        {func(s *Spec) { s.Region = "DE" }, []string{"budget: not set", "image"}},
		"unknown runtime":     {func(s *Spec) { s.Runtime = "Docker" }, []string{"budget: not set", "image"}},
		"large":               {func(s *Spec) { s.Size, s.AllowLarge, s.MaxHours = 80e9, true, 24 }, []string{"budget: not set", "image"}},
		"empty budget":        {func(s *Spec) { s.Budget = &Budget{} }, []string{"budget: currency", "budget: volume_gb_hour", "budget: limit", "budget: spent"}},
	} {
		s := DefaultSpec()
		c.change(&s)
		got := s.Preflight()
		if c.want == nil && len(got) > 0 {
			t.Errorf("%s: refused: %q", name, got)
		}
		for _, want := range c.want {
			if !strings.Contains(strings.Join(got, "\n"), want) {
				t.Errorf("%s: got %q, want %q", name, got, want)
			}
		}
	}
}

// TestPreflightReportsAll shows that the operator sees all problems at once.
func TestPreflightReportsAll(t *testing.T) {
	if problems := (Spec{Size: 80e9}).Preflight(); len(problems) < 9 {
		t.Errorf("only %d problems: %q", len(problems), problems)
	}
}

// TestEstimate shows that the cost is the worst case, and not the likely one.
func TestEstimate(t *testing.T) {
	s := large()
	e := s.Estimate()
	// 80 GB at 10 MB/s is 2.2 hours for each pass over the data.
	if e.Hours < 15 || e.Hours > 24 {
		t.Errorf("%.1f hours", e.Hours)
	}
	// The resources exist for 24 hours at least. S3 keeps the copy and more
	// change files than data. The runs send and read all of that.
	least := 24*(240*0.0002+3*80*0.0001+2*0.1) + 6*80*0.01
	if *e.Cost < least || *e.Cost > 2*least {
		t.Errorf("cost %.2f, and the resources alone cost %.2f", *e.Cost, least)
	}
	// S3 alone: 3 times the size at least, for 26 hours.
	only := large()
	*only.Budget.VolumeGBHour, *only.Budget.ComputeHour, *only.Budget.TransferGB = 0, 0, 0
	if cost := *only.Estimate().Cost; cost < 26*3*80*0.0001 {
		t.Errorf("the storage costs only %.2f", cost)
	}
	s.MaxHours *= 2
	if more := *s.Estimate().Cost; more < *e.Cost*1.4 {
		t.Errorf("twice the hours cost %.2f, and not %.2f", more, *e.Cost)
	}
	// An unknown cost is not zero.
	s.Budget.TransferGB = nil
	if e := s.Estimate(); e.Cost != nil || e.Checked || e.Hours == 0 {
		t.Errorf("without a price: %+v", e)
	}
	if e := DefaultSpec().Estimate(); e.Cost != nil || e.Basis != "" || e.Checked || e.Hours == 0 {
		t.Errorf("without a budget: %+v", e)
	}
}

func TestSpecFile(t *testing.T) {
	s := DefaultSpec()
	if err := json.Unmarshal([]byte(`{"size": "80GB", "region": "DE"}`), &s); err != nil {
		t.Fatal(err)
	}
	if s.Size != 80e9 || s.Region != "DE" || s.Seed == "" {
		t.Errorf("%+v", s)
	}
}

// TestReadme shows that nobody can start the example without real values, and
// that the example has all fields.
func TestReadme(t *testing.T) {
	text, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, example, _ := strings.Cut(string(text), "```json\n")
	example, rest, _ := strings.Cut(example, "```")
	var s Spec
	if err := json.Unmarshal([]byte(example), &s); err != nil {
		t.Fatal(err)
	}
	problems := strings.Join(s.Preflight(), "\n")
	for _, want := range []string{"image", "volume_gb_hour", "storage_gb_hour", "compute_hour", "transfer_gb", "spent"} {
		if !strings.Contains(problems, want) {
			t.Errorf("the placeholder for %s passes: %q", want, problems)
		}
	}
	real := large()
	s.Image, s.Budget.Spent = real.Image, real.Budget.Spent
	s.Budget.VolumeGBHour, s.Budget.StorageGBHour = real.Budget.VolumeGBHour, real.Budget.StorageGBHour
	s.Budget.ComputeHour, s.Budget.TransferGB = real.Budget.ComputeHour, real.Budget.TransferGB
	if problems := s.Preflight(); len(problems) > 0 {
		t.Errorf("the example with real values: %q", problems)
	}

	_, example, _ = strings.Cut(rest, "```json\n")
	example, _, _ = strings.Cut(example, "```")
	s.Budget = nil
	d := json.NewDecoder(strings.NewReader("{" + example + "}"))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		t.Fatal(err)
	}
	problems = strings.Join(s.Preflight(), "\n")
	for _, want := range []string{"allowance", "allowance: source", "spent is not set", "spent_source"} {
		if !strings.Contains(problems, want) {
			t.Errorf("the placeholder for %s passes: %q", want, problems)
		}
	}
	s.Budget.Spent, s.Budget.SpentSource = price(0), "no earlier run"
	s.Budget.Allowance = &Allowance{USD: 40, Source: "twice the cost of a similar app"}
	if problems := s.Preflight(); len(problems) > 0 {
		t.Errorf("the example with an allowance: %q", problems)
	}
}
