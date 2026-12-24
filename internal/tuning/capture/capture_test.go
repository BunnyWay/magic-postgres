package capture

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/tuning"
)

func snapshot(changes ...Setting) Snapshot {
	s := Snapshot{Settings: []Setting{
		{Name: "fsync", Value: "on"}, {Name: "full_page_writes", Value: "on"}, {Name: "synchronous_commit", Value: "on"},
		{Name: "data_checksums", Value: "on"}, {Name: "wal_segment_size", Value: "1048576", Unit: "B"},
		{Name: "shared_buffers", Value: "32768", Unit: "8kB"}, {Name: "max_connections", Value: "40"},
	}}
	for _, c := range changes {
		i := slices.IndexFunc(s.Settings, func(x Setting) bool { return x.Name == c.Name })
		if c.Value == "" {
			s.Settings = slices.Delete(s.Settings, i, i+1)
		} else {
			s.Settings[i] = c
		}
	}
	return s
}

func TestUnsafe(t *testing.T) {
	if got := snapshot().Unsafe(); len(got) != 0 {
		t.Errorf("got %v", got)
	}
	for _, name := range []string{"fsync", "full_page_writes", "synchronous_commit", "data_checksums"} {
		for _, value := range []string{"off", ""} {
			if got := snapshot(Setting{Name: name, Value: value}).Unsafe(); !slices.Equal(got, []string{name}) {
				t.Errorf("%s = %q: got %v", name, value, got)
			}
		}
	}
}

func TestDifferences(t *testing.T) {
	p := tuning.Profile{Settings: []tuning.Setting{{Name: "shared_buffers", Value: 256 << 20, Bytes: true}, {Name: "max_connections", Value: 40}}}
	if got := snapshot().Differences(p); len(got) != 0 {
		t.Errorf("got %v", got)
	}
	got := snapshot(Setting{Name: "shared_buffers", Value: "128", Unit: "MB", Source: "configuration file"}, Setting{Name: "max_connections"}).Differences(p)
	want := []Difference{
		{Name: "shared_buffers", Recommended: "256MB", Effective: "128MB", Source: "configuration file"},
		{Name: "max_connections", Recommended: "40", Effective: "unknown"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v", got)
	}
	// An unknown unit is never equal.
	if got := snapshot(Setting{Name: "shared_buffers", Value: "268435456", Unit: "pages"}).Differences(p); len(got) != 1 {
		t.Errorf("got %+v", got)
	}
}

func TestEvidence(t *testing.T) {
	s := snapshot()
	s.Limits = tuning.Limits{Memory: 2 << 30, CPU: 1000}
	e, err := NewEvidence(s, tuning.Input{Volume: 100 << 30})
	if err != nil {
		t.Fatal(err)
	}
	// The quota and the segment come from the observation.
	if e.Profile.Name != "1GB" || e.Profile.MemoryFrom != tuning.Quota {
		t.Errorf("got %+v", e.Profile)
	}
	if !slices.ContainsFunc(e.Profile.Settings, func(s tuning.Setting) bool { return s.Name == "max_wal_size" }) {
		t.Error("the segment size of the database has no effect")
	}
	text, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"timings":"not measured"`, `"unsafe":[]`} {
		if !strings.Contains(string(text), want) {
			t.Errorf("no %s in %s", want, text)
		}
	}
	if _, err := NewEvidence(s, tuning.Input{Memory: -1}); err == nil {
		t.Error("a negative budget has no error")
	}
}

// The evidence can leave the computer. Commands and connection texts can have
// a secret, so only names from a fixed list are in it.
func TestNamesHaveNoSecrets(t *testing.T) {
	for _, name := range names {
		for _, part := range []string{"command", "conninfo", "password", "key", "library", "libraries"} {
			if strings.Contains(name, part) {
				t.Errorf("%s can have a secret", name)
			}
		}
	}
	p, err := tuning.Resolve(tuning.Input{Memory: 4 << 30, CPU: 4000, Volume: 100 << 30, Segment: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range p.Settings {
		if !slices.Contains(names, s.Name) {
			t.Errorf("the evidence does not have %s", s.Name)
		}
	}
}
