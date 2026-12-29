package tuning

import (
	"slices"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/backup"
)

const (
	mb = int64(1) << 20
	gb = int64(1) << 30
)

func TestFresh(t *testing.T) {
	for name, c := range map[string]struct {
		volume, segment int64
		assigned        []string
		want            []string
	}{
		"unknown volume":  {0, mb, nil, nil},
		"negative volume": {-gb, mb, nil, nil},
		"unknown segment": {100 * gb, 0, nil, nil},
		"below 4 GB":      {4*gb - 1, mb, nil, nil},
		"4 GB":            {4 * gb, mb, nil, []string{"--set=max_wal_size=128MB", "--set=min_wal_size=32MB"}},
		"8 GB":            {8 * gb, mb, nil, []string{"--set=max_wal_size=128MB", "--set=min_wal_size=32MB"}},
		"100 GB":          {100 * gb, mb, nil, []string{"--set=max_wal_size=128MB", "--set=min_wal_size=32MB"}},
		"large segment":   {100 * gb, 64 * mb, nil, nil},
		"their maximum":   {100 * gb, mb, []string{"Max-WAL-Size"}, nil},
		"their minimum":   {100 * gb, mb, []string{"min_wal_size"}, nil},
		"their other":     {100 * gb, mb, []string{"checkpoint_timeout"}, []string{"--set=max_wal_size=128MB", "--set=min_wal_size=32MB"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := InitArgs(Fresh(c.volume, c.segment, c.assigned)); !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// The guard for an S3 outage protects free space. The change files must not use
// this space so far that the guard gives up changes without an outage.
func TestFreshKeepsTheReserve(t *testing.T) {
	for volume := 4 * gb; volume <= 100*gb; volume += gb / 2 {
		// The largest limit that a comparison can permit, not only the present one.
		settings := fresh(volume, mb, gb, nil)
		if len(settings) == 0 {
			t.Fatalf("%d GB: no recommendation", volume/gb)
		}
		high := settings[0].Value
		// Find the free space where the guard starts.
		floor := int64(0)
		for (backup.Space{Total: volume, Free: floor}).Low() {
			floor += mb
		}
		if high > floor/2 {
			t.Errorf("volume of %d MB: %d MB of change files, and a reserve of %d MB", volume/mb, high/mb, floor/mb)
		}
	}
}

func TestText(t *testing.T) {
	for value, want := range map[int64]string{gb: "1GB", 1536 * mb: "1536MB", 64 << 10: "64kB", 100: "100B"} {
		if got := (Setting{Value: value, Bytes: true}).Text(); got != want {
			t.Errorf("%d is %s, want %s", value, got, want)
		}
	}
	// Postgres uses -1 for "not set".
	if got := (Setting{Value: -1, Bytes: true}).Text(); got != "-1" {
		t.Errorf("not set is %s", got)
	}
	if got := (Setting{Value: gb}).Text(); got != "1073741824" {
		t.Errorf("a number is %s", got)
	}
}
