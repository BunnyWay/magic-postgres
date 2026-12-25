package scale

import (
	"math"
	"strings"
	"testing"
)

func full() Spec {
	s := large()
	s.SourceVolume, s.RestoreVolume, s.MaxHours = 100e9, 100e9, FullHours
	s.Full = &Full{LifetimeHours: FullHours + cleanupHours, SignedOff: "a person, today"}
	return s
}

func TestFull(t *testing.T) {
	if problems := full().Preflight(); len(problems) > 0 {
		t.Fatalf("a complete full run is refused: %q", problems)
	}
	for name, c := range map[string]struct {
		want   string
		change func(*Spec)
	}{
		"no opt-in":         {"source_volume: 100.0 GB is too small, use 120.0 GB", func(s *Spec) { s.Full = nil }},
		"no allow_large":    {"allow_large", func(s *Spec) { s.AllowLarge = false }},
		"other runtime":     {"only for magic-containers", func(s *Spec) { s.Runtime = "docker" }},
		"local":             {"only for magic-containers", func(s *Spec) { s.Region, s.Runtime, s.Budget = "local", "docker", nil }},
		"larger data":       {"only for a size", func(s *Spec) { s.Size = 81e9 }},
		"smaller data":      {"only for a size", func(s *Spec) { s.Size = 60e9 }},
		"larger volume":     {"the limit of the platform", func(s *Spec) { s.SourceVolume = 120e9 }},
		"smaller volume":    {"the limit of the platform", func(s *Spec) { s.RestoreVolume = 99e9 }},
		"MiB volume":        {"the limit of the platform", func(s *Spec) { s.RestoreVolume = 100 << 30 }},
		"too long":          {"max_hours: 36 at most", func(s *Spec) { s.MaxHours = 37 }},
		"not a time":        {"max_hours", func(s *Spec) { s.MaxHours = math.NaN() }},
		"no cleanup time":   {"lifetime_hours", func(s *Spec) { s.Full.LifetimeHours = 37 }},
		"long lifetime":     {"lifetime_hours", func(s *Spec) { s.Full.LifetimeHours = 39 }},
		"nobody signed":     {"signed_off", func(s *Spec) { s.Full.SignedOff = "" }},
		"no budget":         {"budget: not set", func(s *Spec) { s.Budget = nil }},
		"all runs together": {"all runs together", func(s *Spec) { s.Budget.Spent = price(499) }},
	} {
		s := full()
		c.change(&s)
		if problems := strings.Join(s.Preflight(), "\n"); !strings.Contains(problems, c.want) {
			t.Errorf("%s: %q", name, problems)
		}
	}
	// The cost is for the complete lifetime.
	s := full()
	s.MaxHours = 20
	short := *s.Estimate().Cost
	s.MaxHours = FullHours
	if long := *s.Estimate().Cost; short != long {
		t.Errorf("the cost is %v and %v", short, long)
	}
}

// TestRoom compares the bounds with the 10 GB run of 2026-12-25.
func TestRoom(t *testing.T) {
	const (
		config, usable = 30e9, 17025499136 + 10806464512
		layout         = baseSize + 298*chunkSize
		growth         = 10806464512 - 32739328 - 723517482
	)
	if fullUsable >= usable/config || fullGrowth*layout <= growth || fullWAL*chunkSize*284 <= 13848347712 || fullWAL*chunkSize*14 <= 700704744 {
		t.Error("a bound is below the measurement")
	}
	r := full().Room()
	t.Logf("%+v", r)
	if r.Source > r.Free || r.Copy > r.Free || r.Free != 92e9 {
		t.Errorf("%+v", r)
	}
	// The rules of the image in internal/backup/space.go.
	const guard, queue = 4 << 30, 1 << 30
	if pause := Bytes(106 * 11.75e6); FullFloor-pause <= guard || FullWaiting<<20 >= queue {
		t.Error("the image could give up changes before the run stops")
	}
}
