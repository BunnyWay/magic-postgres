package capture

import (
	"slices"
	"strings"
	"testing"
)

func snapshot(changes ...Setting) Snapshot {
	s := Snapshot{Settings: []Setting{
		{Name: "fsync", Value: "on"}, {Name: "full_page_writes", Value: "on"}, {Name: "synchronous_commit", Value: "on"},
		{Name: "data_checksums", Value: "on"},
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
}
