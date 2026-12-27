// Package tuning recommends Postgres settings for a CPU and memory budget.
//
// The image uses only the limits for the change files of a new database: Fresh and
// InitArgs. No part of it uses the profiles. Their values are careful assumptions, and
// not measurements. See README.md for the rules of the integration.
package tuning

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Source tells where a part of the budget comes from.
type Source string

const (
	// Explicit is an amount that a person selected for the database.
	Explicit Source = "explicit"
	// Quota is a limit of the cgroup.
	Quota Source = "quota"
	// Fallback means that nobody knows the amount.
	Fallback Source = "fallback"
)

// Input is everything that a recommendation depends on. Zero means unknown.
// The number of CPUs of the host is not a part of it, on purpose.
type Input struct {
	// Memory (bytes) and CPU (1/1000) are the explicit budget of the database.
	Memory, CPU int64
	// Quota is the result of Detect.
	Quota Limits
	// Volume is the size of the volume in bytes.
	Volume int64
	// Segment is the size of the change files of this database. Nobody can
	// change it, so it is only an input.
	Segment int64
	// Assigned are the names that the administrator set. See Assigned.
	Assigned []string
}

// Setting is one recommended option of Postgres.
type Setting struct {
	Name  string
	Value int64
	// Bytes tells that Value is an amount of memory or storage.
	Bytes bool
}

// Text writes the value for postgresql.conf.
func (s Setting) Text() string {
	if !s.Bytes || s.Value < 0 {
		return strconv.FormatInt(s.Value, 10)
	}
	for _, unit := range []struct {
		name string
		size int64
	}{{"GB", 1 << 30}, {"MB", 1 << 20}, {"kB", 1 << 10}} {
		if s.Value >= unit.size && s.Value%unit.size == 0 {
			return strconv.FormatInt(s.Value/unit.size, 10) + unit.name
		}
	}
	return strconv.FormatInt(s.Value, 10) + "B"
}

// Left is a setting without a recommendation, because the administrator set
// Because.
type Left struct{ Name, Because string }

// Profile is a recommendation.
type Profile struct {
	// Name is the memory that the profile is for, for example "1GB".
	Name string
	// Memory and CPU are the budget. They are zero if nobody knows them.
	Memory, CPU         int64
	MemoryFrom, CPUFrom Source
	// TooSmall means that the budget is below the smallest profile, so the
	// database can run out of memory.
	TooSmall bool
	Settings []Setting
	Left     []Left
}

const (
	// quotaShare is the part of a memory quota for the database: one half. The
	// quota can be for the complete pod, with the app.
	quotaShare = 2
	// largestWAL is the most that the change files should use on the volume.
	largestWAL = 1 << 30
	// volumeShare is the part of the volume for the change files.
	volumeShare = 16
	// smallestWAL is the smallest useful limit. Below it, the present value of
	// the database stays.
	smallestWAL = 128 << 20
)

// size is one row of the table of profiles.
type size struct {
	name                                         string
	memory                                       int64
	buffers, walBuffers, cache                   int64
	work, maintenance, vacuum                    int64
	connections, vacuums, parallelLimit, readers int64
}

const m = 1 << 20

// sizes start with the largest. The values are assumptions. Most of the row
// for 1 GB comes from the research, and the others are derived from it. shared_buffers stays at 256 MB, because a clean
// stop writes it with 10 MB/s, and the platform waits 30 seconds.
var sizes = []size{
	{name: "4GB", memory: 4096 * m, buffers: 256 * m, walBuffers: 8 * m, cache: 2048 * m,
		work: 8 * m, maintenance: 256 * m, vacuum: 128 * m, connections: 100, vacuums: 3, parallelLimit: 2, readers: 4},
	{name: "2GB", memory: 2048 * m, buffers: 256 * m, walBuffers: 8 * m, cache: 1024 * m,
		work: 4 * m, maintenance: 128 * m, vacuum: 64 * m, connections: 60, vacuums: 3, parallelLimit: 1, readers: 4},
	{name: "1GB", memory: 1024 * m, buffers: 256 * m, walBuffers: 8 * m, cache: 512 * m,
		work: 2 * m, maintenance: 64 * m, vacuum: 32 * m, connections: 40, vacuums: 2, readers: 2},
	{name: "512MB", memory: 512 * m, buffers: 128 * m, walBuffers: 4 * m, cache: 256 * m,
		work: 2 * m, maintenance: 32 * m, vacuum: 16 * m, connections: 20, vacuums: 2, readers: 2},
}

// groups are settings that depend on each other. If the administrator set one,
// the profile leaves all of its group.
var groups = [][]string{
	{"shared_buffers", "effective_cache_size"},
	{"work_mem", "hash_mem_multiplier"},
	{"maintenance_work_mem", "autovacuum_work_mem"},
	{"max_connections", "superuser_reserved_connections", "reserved_connections"},
	{"autovacuum_max_workers", "autovacuum_worker_slots"},
	{"max_parallel_workers", "max_parallel_workers_per_gather", "max_parallel_maintenance_workers",
		"max_worker_processes", "autovacuum_max_parallel_workers"},
	{"io_max_workers", "io_min_workers", "io_method"},
	{"max_wal_size", "min_wal_size"},
}

// Resolve recommends settings. Without a known budget, it uses the smallest
// profile, and never the size of the host.
func Resolve(in Input) (Profile, error) {
	for _, amount := range []int64{in.Memory, in.CPU, in.Volume, in.Segment, in.Quota.Memory, in.Quota.CPU} {
		if amount < 0 {
			return Profile{}, errors.New("an amount, a quota, or a size is negative")
		}
	}
	var p Profile
	p.Memory, p.MemoryFrom = budget(in.Memory, in.Quota.Memory, quotaShare)
	// Too much CPU makes a database slow, but does not stop it. So the quota
	// counts completely.
	p.CPU, p.CPUFrom = budget(in.CPU, in.Quota.CPU, 1)

	row := sizes[len(sizes)-1]
	p.TooSmall = p.MemoryFrom != Fallback && p.Memory < row.memory
	for _, s := range sizes {
		if p.Memory >= s.memory {
			row = s
			break
		}
	}
	p.Name = row.name

	theirs := map[string]bool{}
	for _, name := range in.Assigned {
		theirs[normal(name)] = true
	}
	for _, s := range append(row.settings(p.CPU), changeFiles(in.Volume, in.Segment)...) {
		if because := conflict(s.Name, theirs); because != "" {
			p.Left = append(p.Left, Left{s.Name, because})
			continue
		}
		p.Settings = append(p.Settings, s)
	}
	return p, nil
}

// budget selects the explicit amount. A smaller quota wins, because the kernel
// enforces it.
func budget(explicit, quota, share int64) (int64, Source) {
	switch {
	case explicit > 0 && (quota == 0 || explicit <= quota):
		return explicit, Explicit
	case quota > 0:
		return max(quota/share, 1), Quota
	}
	return 0, Fallback
}

func (s size) settings(cpu int64) []Setting {
	// One process less than the CPUs, so that others can work too.
	parallel := min(max(cpu/1000-1, 0), s.parallelLimit)
	return []Setting{
		{"shared_buffers", s.buffers, true},
		{"effective_cache_size", s.cache, true},
		{"wal_buffers", s.walBuffers, true},
		{"work_mem", s.work, true},
		{"maintenance_work_mem", s.maintenance, true},
		{"autovacuum_work_mem", s.vacuum, true},
		{"max_connections", s.connections, false},
		{"autovacuum_max_workers", s.vacuums, false},
		{"max_parallel_workers", parallel, false},
		{"max_parallel_workers_per_gather", parallel, false},
		{"max_parallel_maintenance_workers", parallel, false},
		{"io_max_workers", s.readers, false},
	}
}

// changeFiles limits the space for the change files. It needs the size of the
// volume, because too many of them fill a small one.
func changeFiles(volume, segment int64) []Setting {
	high := min(volume/volumeShare, largestWAL) / smallestWAL * smallestWAL
	low := high / 4
	// Postgres does not start with less than two change files.
	if segment == 0 || high < smallestWAL || low < 2*segment {
		return nil
	}
	return []Setting{{"max_wal_size", high, true}, {"min_wal_size", low, true}}
}

// conflict returns the setting of the administrator that decides about a name.
func conflict(name string, theirs map[string]bool) string {
	if theirs[name] {
		return name
	}
	for _, group := range groups {
		if !slices.Contains(group, name) {
			continue
		}
		for _, other := range group {
			if theirs[other] {
				return other
			}
		}
	}
	return ""
}

// normal writes a name as Postgres reads it.
func normal(name string) string { return strings.ReplaceAll(strings.ToLower(name), "-", "_") }

// Render writes the settings for postgresql.conf. They must come before all
// lines of the administrator, because the last value wins.
func (p Profile) Render() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Profile %s, not measured. Memory: %s. CPU: %s.\n", p.Name, p.MemoryFrom, p.CPUFrom)
	for _, l := range p.Left {
		fmt.Fprintf(&b, "# %s: no value, because the administrator set %s.\n", l.Name, l.Because)
	}
	for _, s := range p.Settings {
		fmt.Fprintf(&b, "%s = %s\n", s.Name, s.Text())
	}
	return b.String()
}
