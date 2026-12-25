package tuning

import (
	"slices"
	"strings"
	"testing"
)

const (
	mb = int64(1) << 20
	gb = int64(1) << 30
)

func resolve(t *testing.T, in Input) Profile {
	t.Helper()
	p, err := Resolve(in)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func value(p Profile, name string) int64 {
	for _, s := range p.Settings {
		if s.Name == name {
			return s.Value
		}
	}
	return -1
}

func TestBudget(t *testing.T) {
	for name, c := range map[string]struct {
		in          Input
		want        string
		memory, cpu Source
	}{
		"nothing is known":       {Input{}, "512MB", Fallback, Fallback},
		"explicit 512 MB":        {Input{Memory: 512 * mb, CPU: 1000}, "512MB", Explicit, Explicit},
		"explicit 1 GB":          {Input{Memory: gb}, "1GB", Explicit, Fallback},
		"explicit 2 GB":          {Input{Memory: 2 * gb}, "2GB", Explicit, Fallback},
		"explicit 4 GB":          {Input{Memory: 4 * gb}, "4GB", Explicit, Fallback},
		"between two profiles":   {Input{Memory: 4*gb - 1}, "2GB", Explicit, Fallback},
		"more than the largest":  {Input{Memory: 32 * gb}, "4GB", Explicit, Fallback},
		"less than the smallest": {Input{Memory: 100 * mb}, "512MB", Explicit, Fallback},
		// The quota can include the app, so the database gets half of it.
		"quota 1 GB":                {Input{Quota: Limits{gb, 1000}}, "512MB", Quota, Quota},
		"quota 2 GB":                {Input{Quota: Limits{2 * gb, 1000}}, "1GB", Quota, Quota},
		"quota of the platform":     {Input{Quota: Limits{32 * gb, 8000}}, "4GB", Quota, Quota},
		"explicit inside the quota": {Input{Memory: gb, CPU: 1000, Quota: Limits{gb, 2000}}, "1GB", Explicit, Explicit},
		"explicit above the quota":  {Input{Memory: 4 * gb, CPU: 4000, Quota: Limits{2 * gb, 1000}}, "1GB", Quota, Quota},
	} {
		t.Run(name, func(t *testing.T) {
			p := resolve(t, c.in)
			if p.Name != c.want || p.MemoryFrom != c.memory || p.CPUFrom != c.cpu {
				t.Errorf("got %s, %s, %s", p.Name, p.MemoryFrom, p.CPUFrom)
			}
		})
	}
	if p := resolve(t, Input{Memory: 100 * mb}); !p.TooSmall {
		t.Error("100 MB is not marked as too small")
	}
	if p := resolve(t, Input{Memory: 512 * mb}); p.TooSmall {
		t.Error("512 MB is marked as too small")
	}
	for _, in := range []Input{{Memory: -1}, {CPU: -1}, {Volume: -1}, {Segment: -1}, {Quota: Limits{Memory: -1}}} {
		if _, err := Resolve(in); err == nil {
			t.Errorf("%+v has no error", in)
		}
	}
}

func TestWorkers(t *testing.T) {
	for _, c := range []struct{ memory, cpu, want int64 }{
		{4 * gb, 0, 0}, {4 * gb, 1000, 0}, {4 * gb, 1999, 0}, {4 * gb, 2000, 1}, {4 * gb, 4000, 2}, {4 * gb, 64000, 2},
		{2 * gb, 64000, 1}, {gb, 64000, 0}, {512 * mb, 64000, 0},
	} {
		p := resolve(t, Input{Memory: c.memory, CPU: c.cpu})
		for _, name := range []string{"max_parallel_workers", "max_parallel_workers_per_gather", "max_parallel_maintenance_workers"} {
			if got := value(p, name); got != c.want {
				t.Errorf("%d bytes, %d/1000 CPU: %s is %d, want %d", c.memory, c.cpu, name, got, c.want)
			}
		}
	}
}

// The numbers are assumptions, and not measurements. They keep the profiles
// away from the limit, and prove nothing about a real load.
func TestMemoryFits(t *testing.T) {
	const process = 5 * mb // of each connection, without its work memory
	for _, memory := range []int64{512 * mb, gb, 2 * gb, 4 * gb} {
		p := resolve(t, Input{Memory: memory, CPU: 64000})
		// Hash tables can use hash_mem_multiplier (2) times the work memory.
		each := process + 2*value(p, "work_mem")
		sum := value(p, "shared_buffers") + value(p, "wal_buffers") +
			(value(p, "max_connections")+value(p, "max_parallel_workers"))*each +
			value(p, "maintenance_work_mem") + value(p, "autovacuum_max_workers")*value(p, "autovacuum_work_mem")
		if limit := memory * 3 / 4; sum > limit {
			t.Errorf("%s: %d MB, more than %d MB", p.Name, sum/mb, limit/mb)
		}
	}
}

func TestLimitsOfAllProfiles(t *testing.T) {
	for _, memory := range []int64{0, 512 * mb, gb, 2 * gb, 4 * gb, 32 * gb} {
		p := resolve(t, Input{Memory: memory, CPU: 64000, Volume: 100 * gb, Segment: mb})
		// A clean stop writes the changed buffers. The volume writes 10 MB/s, and
		// the platform waits 30 seconds.
		if v := value(p, "shared_buffers"); v <= 0 || v/10_000_000 >= 30 {
			t.Errorf("%s: shared_buffers %d", p.Name, v)
		}
		// Without a profile, Postgres uses 100. So a restore without a profile
		// always has enough.
		if v := value(p, "max_connections"); v < 10 || v > 100 {
			t.Errorf("%s: max_connections %d", p.Name, v)
		}
		if v := value(p, "max_wal_size"); v <= 0 || v > gb {
			t.Errorf("%s: max_wal_size %d", p.Name, v)
		}
		if v := value(p, "io_max_workers"); v < 2 || v > 4 {
			t.Errorf("%s: io_max_workers %d", p.Name, v)
		}
	}
}

// The profile has a fixed list of names. All others are not its decision.
func TestOnlyKnownNames(t *testing.T) {
	want := []string{
		"autovacuum_max_workers", "autovacuum_work_mem", "effective_cache_size", "io_max_workers", "maintenance_work_mem",
		"max_connections", "max_parallel_maintenance_workers", "max_parallel_workers", "max_parallel_workers_per_gather",
		"max_wal_size", "min_wal_size", "shared_buffers", "wal_buffers", "work_mem",
	}
	var got []string
	for _, s := range resolve(t, Input{Memory: 4 * gb, CPU: 8000, Volume: 100 * gb, Segment: mb}).Settings {
		got = append(got, s.Name)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestChangeFiles(t *testing.T) {
	for name, c := range map[string]struct{ volume, segment, high, low int64 }{
		"unknown volume":   {0, mb, -1, -1},
		"unknown segment":  {100 * gb, 0, -1, -1},
		"large volume":     {100 * gb, mb, gb, 256 * mb},
		"4 GB":             {4 * gb, mb, 256 * mb, 64 * mb},
		"small volume":     {gb, mb, -1, -1},
		"official segment": {100 * gb, 16 * mb, gb, 256 * mb},
		// Postgres does not start if min_wal_size is below two segments.
		"large segment": {4 * gb, 64 * mb, -1, -1},
	} {
		t.Run(name, func(t *testing.T) {
			p := resolve(t, Input{Volume: c.volume, Segment: c.segment})
			if high, low := value(p, "max_wal_size"), value(p, "min_wal_size"); high != c.high || low != c.low {
				t.Errorf("got %d and %d", high, low)
			}
		})
	}
}

// One setting of the administrator can depend on others. So the profile leaves
// the complete group.
func TestAdministratorWins(t *testing.T) {
	full := Input{Memory: 4 * gb, CPU: 8000, Volume: 100 * gb, Segment: mb}
	all := resolve(t, full)
	for theirs, gone := range map[string][]string{
		"shared_buffers":                 {"shared_buffers", "effective_cache_size"},
		"Shared-Buffers":                 {"shared_buffers", "effective_cache_size"},
		"superuser_reserved_connections": {"max_connections"},
		"hash_mem_multiplier":            {"work_mem"},
		"maintenance_work_mem":           {"maintenance_work_mem", "autovacuum_work_mem"},
		"autovacuum_worker_slots":        {"autovacuum_max_workers"},
		"max_worker_processes":           {"max_parallel_workers", "max_parallel_workers_per_gather", "max_parallel_maintenance_workers"},
		"io_min_workers":                 {"io_max_workers"},
		"min_wal_size":                   {"min_wal_size", "max_wal_size"},
		"log_statement":                  nil,
	} {
		in := full
		in.Assigned = []string{theirs}
		p := resolve(t, in)
		for _, s := range all.Settings {
			if got, want := value(p, s.Name) == -1, slices.Contains(gone, s.Name); got != want {
				t.Errorf("%s of the administrator: %s is gone: %t, want %t", theirs, s.Name, got, want)
			}
		}
		if len(p.Left) != len(gone) {
			t.Errorf("%s: left %v, want %v", theirs, p.Left, gone)
		}
	}
}

func TestRender(t *testing.T) {
	got := resolve(t, Input{Memory: gb, CPU: 1000}).Render()
	for _, line := range []string{"shared_buffers = 256MB", "work_mem = 2MB", "max_connections = 40", "maintenance_work_mem = 64MB",
		"autovacuum_work_mem = 32MB", "wal_buffers = 8MB", "max_parallel_workers_per_gather = 0"} {
		if !strings.Contains(got, "\n"+line+"\n") {
			t.Errorf("no line %q in:\n%s", line, got)
		}
	}
	head, _, _ := strings.Cut(got, "\n")
	if !strings.HasPrefix(head, "# ") || !strings.Contains(head, "1GB") || !strings.Contains(head, "not measured") {
		t.Errorf("the first line is %q", head)
	}
	if again := resolve(t, Input{Memory: gb, CPU: 1000}).Render(); again != got {
		t.Error("the text changes")
	}
	// A profile that the administrator replaced completely is a comment.
	for _, line := range strings.Split(strings.TrimSpace((Profile{Name: "1GB"}).Render()), "\n") {
		if !strings.HasPrefix(line, "#") {
			t.Errorf("line %q", line)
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
