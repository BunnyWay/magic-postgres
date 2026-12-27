package plan

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

var day = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func usd(v float64) *float64 { return &v }

// testSpec has invented prices.
func testSpec(template Template) Spec {
	return Spec{
		Profile: "magic-test", CLIVersion: platform.HelpVersion, Template: template, Disposable: true,
		Region: "DE", StorageRegion: "DE", StorageTier: "ssd",
		Image: platform.PublicRepository + ":19.0-v2.rc1@sha256:" + strings.Repeat("0123456789abcdef", 4),
		Data:  1e9, Volume: 5e9, VolumeSpeed: 10e6, Seed: "magic",
		WorkHours: 4, CleanupHours: 2,
		Limit: 20,
		Prices: Prices{
			Read: day.Add(-time.Hour), Source: "invented for a test",
			VolumeGBHour: usd(0.001), StorageGBHour: usd(0.0001), ComputeHour: usd(0.1), TransferGB: usd(0.01), EndpointHour: usd(0.01),
		},
	}
}

func testSpend(v float64) *Spend {
	return &Spend{USD: &v, At: day.Add(-time.Minute), Source: "invented for a test"}
}

func TestPreflight(t *testing.T) {
	for _, template := range []Template{Sidecar, Standalone, Scale} {
		if problems := testSpec(template).Preflight(day, testSpend(1)); len(problems) > 0 {
			t.Errorf("%s: %q", template, problems)
		}
	}
	for name, c := range map[string]struct {
		change func(*Spec)
		want   string
	}{
		"no profile":        {func(s *Spec) { s.Profile = "" }, "profile"},
		"option as profile": {func(s *Spec) { s.Profile = "--api-key=x" }, "profile"},
		"shell in profile":  {func(s *Spec) { s.Profile = "a;reboot" }, "profile"},
		"line break":        {func(s *Spec) { s.Profile = "a\n" }, "profile"},
		"other CLI":         {func(s *Spec) { s.CLIVersion = "0.25.0" }, "cli_version"},
		"template":          {func(s *Spec) { s.Template = "x" }, "template"},
		"not disposable":    {func(s *Spec) { s.Disposable = false }, "disposable"},
		"region":            {func(s *Spec) { s.Region = "" }, "region"},
		"local region":      {func(s *Spec) { s.Region = "local" }, "region"},
		"option as region":  {func(s *Spec) { s.Region = "--force" }, "region"},
		"storage region":    {func(s *Spec) { s.StorageRegion = "" }, "storage_region"},
		"tier":              {func(s *Spec) { s.StorageTier = "" }, "storage_tier"},
		"tag":               {func(s *Spec) { s.Image = platform.PublicRepository + ":latest" }, "image"},
		"no tag":            {func(s *Spec) { s.Image = strings.Replace(s.Image, ":19.0-v2.rc1@", "@", 1) }, "image"},
		"other repository": {func(s *Spec) {
			s.Image = strings.Replace(s.Image, platform.PublicRepository, platform.PublicRepository+"-other", 1)
		}, "image"},
		"other registry": {func(s *Spec) {
			s.Image = strings.Replace(s.Image, platform.PublicRepository, "ghcr.io/"+platform.PublicRepository, 1)
		}, "image"},
		"placeholder":       {func(s *Spec) { s.Image = platform.PublicRepository + ":19.0-v2.rc1@sha256:" + strings.Repeat("0", 64) }, "image"},
		"large volume":      {func(s *Spec) { s.Volume = 101e9 }, "volume: "},
		"part of a GB":      {func(s *Spec) { s.Volume = 5.5e9 }, "volume: "},
		"large":             {func(s *Spec) { s.Data, s.Volume = 2e9, 5e9 }, "allow_large"},
		"small volume":      {func(s *Spec) { s.Volume = 1e9 }, "volume"},
		"no time limit":     {func(s *Spec) { s.WorkHours = 0 }, "max_hours"},
		"no reserve":        {func(s *Spec) { s.CleanupHours = 0 }, "cleanup_hours"},
		"NaN reserve":       {func(s *Spec) { s.CleanupHours = math.NaN() }, "cleanup_hours"},
		"no limit":          {func(s *Spec) { s.Limit = 0 }, "limit_usd"},
		"large limit":       {func(s *Spec) { s.Limit = 1000.01 }, "limit_usd"},
		"NaN limit":         {func(s *Spec) { s.Limit = math.NaN() }, "limit_usd"},
		"low limit":         {func(s *Spec) { s.Limit = 1 }, "estimate"},
		"no price":          {func(s *Spec) { s.Prices.VolumeGBHour = nil }, "volume_gb_hour"},
		"zero price":        {func(s *Spec) { s.Prices.ComputeHour = usd(0) }, "compute_hour"},
		"no endpoint price": {func(s *Spec) { s.Prices.EndpointHour = nil }, "endpoint_hour"},
		"zero endpoint":     {func(s *Spec) { s.Prices.EndpointHour = usd(0) }, "endpoint_hour"},
		"NaN endpoint":      {func(s *Spec) { s.Prices.EndpointHour = usd(math.NaN()) }, "endpoint_hour"},
		"old prices":        {func(s *Spec) { s.Prices.Read = day.Add(-25 * time.Hour) }, "prices"},
		"prices of later":   {func(s *Spec) { s.Prices.Read = day.Add(time.Hour) }, "prices"},
		"no price source":   {func(s *Spec) { s.Prices.Source = "" }, "prices"},
	} {
		s := testSpec(Standalone)
		c.change(&s)
		if problems := s.Preflight(day, testSpend(1)); !strings.Contains(strings.Join(problems, "\n"), c.want) {
			t.Errorf("%s: want %q, got %q", name, c.want, problems)
		}
	}

	free := testSpec(Sidecar)
	free.Prices.EndpointHour, free.Prices.Free = usd(0), map[string]string{"endpoint_hour": "no public endpoint"}
	if problems := free.Preflight(day, testSpend(1)); len(problems) > 0 {
		t.Errorf("free endpoint: %q", problems)
	}
}

// TestSpendIsMeasured shows that an unknown or old bill refuses at each size, and that
// a high one of earlier rounds does not.
func TestSpendIsMeasured(t *testing.T) {
	old := testSpend(1)
	old.At = day.Add(-2 * time.Hour)
	future := testSpend(1)
	future.At = day.Add(time.Hour)
	unnamed := testSpend(1)
	unnamed.Source = ""
	for name, spend := range map[string]*Spend{
		"empty": {}, "unknown": {At: day, Source: "x"}, "old": old, "future": future, "no source": unnamed,
		"negative": testSpend(-1), "NaN": testSpend(math.NaN()), "infinite": testSpend(math.Inf(1)),
	} {
		for _, s := range sizes(testSpec(Scale)) {
			data := s.Data
			if problems := s.Preflight(day, testSpend(100_000)); len(problems) > 0 {
				t.Fatalf("%v: %q", data, problems)
			}
			if problems := s.Preflight(day, spend); len(problems) == 0 {
				t.Errorf("%s, %v: no problem", name, data)
			}
		}
	}
}

// TestCostIsConservative compares the cost with the estimate of the scale test.
func TestCostIsConservative(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		s := testSpec(Scale)
		s.Data = scale.Bytes(50e6 + random.Float64()*200e9)
		s.Volume = 2 * s.Data
		s.WorkHours = 0.1 + random.Float64()*150
		s.CleanupHours = minCleanupHours + random.Float64()*5
		ours, ok := s.Cost(s.WorkHours + s.CleanupHours)
		theirs := s.scale().Estimate()
		if !ok || theirs.Cost == nil {
			t.Fatal("unknown cost")
		}
		if theirs.Hours <= s.WorkHours && ours < *theirs.Cost {
			t.Fatalf("%+v: ours %f, theirs %f", s, ours, *theirs.Cost)
		}
		if less, _ := s.Cost(s.WorkHours); less > ours {
			t.Fatal("less time costs more")
		}
	}
	s := testSpec(Sidecar)
	s.Prices.TransferGB = nil
	if _, ok := s.Cost(1); ok {
		t.Error("a missing price gives a cost")
	}
}

func TestReadSpec(t *testing.T) {
	for name, text := range map[string]string{
		"unknown field": `{"profile": "x", "command": "rm -rf /"}`,
		"API key":       `{"profile": "x", "api_key": "x"}`,
		"two values":    `{} {}`,
		"no JSON":       `x`,
	} {
		if _, err := ReadSpec(strings.NewReader(text)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// TestExamplesRefuse shows that an example never starts a run by accident.
func TestExamplesRefuse(t *testing.T) {
	for _, template := range []Template{Sidecar, Standalone, Scale} {
		s, err := Example(template)
		if err != nil || s.Template != template {
			t.Fatalf("%s: %q, %v", template, s.Template, err)
		}
		problems := strings.Join(s.Preflight(day, testSpend(1)), "\n")
		for _, want := range []string{"profile", "image", "disposable", "allowance"} {
			if !strings.Contains(problems, want) {
				t.Errorf("%s: the example has no problem with %s:\n%s", template, want, problems)
			}
		}
	}
}

func TestSecretText(t *testing.T) {
	for _, text := range []string{
		"postgres://u:p@host/db", "password=abc", "Password: abc", "ghp_abcdefghijklmnopqrstuvwx", "github_pat_11ABCDEFG",
		"Bearer abc", "AccessKey: abc", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIi", "-----BEGIN PRIVATE KEY-----",
		"0a1b2c3d-1111-2222-3333-0123456789ab0a1b2c3d-1111-2222-3333-0123456789ab", "two\nlines", "\x1b[31mred", "",
	} {
		if err := checkText("source", text); err == nil {
			t.Errorf("%q is accepted", text)
		} else if text != "" && strings.Contains(err.Error(), text) {
			t.Errorf("the error shows %q", text)
		}
	}
	for _, text := range []string{"billing page of the test account", "runner clock"} {
		if err := checkText("source", text); err != nil {
			t.Error(err)
		}
	}
}
