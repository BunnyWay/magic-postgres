// Package capture records which settings a running Postgres really uses.
//
// It is a tool for tests and benchmarks, and not a part of the product. It
// needs an administrator, and changes nothing.
package capture

import (
	"context"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/tuning"
)

// Setting is one row of pg_settings.
type Setting struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Unit  string `json:"unit,omitempty"`
	// Source and File tell who set the value.
	Source string `json:"source"`
	File   string `json:"file,omitempty"`
	// Pending means that the value waits for a restart.
	Pending bool `json:"pending_restart,omitempty"`
}

// Snapshot is what a running Postgres reports.
type Snapshot struct {
	Taken   time.Time `json:"taken"`
	Version string    `json:"version"`
	// Kernel is /proc/version. It can show the sandbox, but proves nothing.
	Kernel string `json:"kernel"`
	// Limits come from the cgroup that Postgres sees.
	Limits        tuning.Limits `json:"limits"`
	LimitsProblem string        `json:"limits_problem,omitempty"`
	// SharedMemory is the mount of /dev/shm.
	SharedMemory string    `json:"shared_memory"`
	Settings     []Setting `json:"settings"`
	// Missing are names that this Postgres does not have.
	Missing []string `json:"missing"`
}

// Difference is a recommendation that the database does not use.
type Difference struct {
	Name        string `json:"name"`
	Recommended string `json:"recommended"`
	Effective   string `json:"effective"`
	Source      string `json:"source"`
}

// Evidence compares a snapshot with a profile.
type Evidence struct {
	Snapshot    Snapshot       `json:"snapshot"`
	Profile     tuning.Profile `json:"profile"`
	Differences []Difference   `json:"differences"`
	Unsafe      []string       `json:"unsafe"`
	// Timings is always "not measured": this tool measures no speed.
	Timings string `json:"timings"`
}

// names are all settings in a snapshot. Never add one that can have a secret.
var names = []string{
	"autovacuum_max_parallel_workers", "autovacuum_max_workers", "autovacuum_work_mem", "autovacuum_worker_slots",
	"checkpoint_completion_target", "checkpoint_timeout", "data_checksums", "dynamic_shared_memory_type",
	"effective_cache_size", "effective_io_concurrency", "fsync", "full_page_writes", "hash_mem_multiplier", "huge_pages",
	"io_combine_limit", "io_max_concurrency", "io_max_workers", "io_method", "io_min_workers", "archive_mode", "archive_timeout",
	"jit", "maintenance_io_concurrency", "maintenance_work_mem", "max_connections", "max_parallel_maintenance_workers",
	"max_parallel_workers", "max_parallel_workers_per_gather", "max_wal_size", "max_worker_processes", "min_wal_size",
	"reserved_connections", "shared_buffers", "superuser_reserved_connections", "synchronous_commit", "temp_file_limit",
	"wal_buffers", "wal_compression", "wal_level", "wal_segment_size", "wal_sync_method", "work_mem",
}

// Capture reads the settings of a connection. A user or a database can have
// its own values, so connect as the app does. The user must be an
// administrator, because others cannot read the files of the cgroup.
func Capture(ctx context.Context, c *pgx.Conn) (Snapshot, error) {
	s := Snapshot{Taken: time.Now().UTC(), Missing: []string{}}
	if err := c.QueryRow(ctx, "select version()").Scan(&s.Version); err != nil {
		return s, err
	}
	rows, err := c.Query(ctx, `select name, setting, coalesce(unit, ''), source, coalesce(sourcefile, ''), pending_restart
		from pg_catalog.pg_settings where name = any($1) order by name`, names)
	if err != nil {
		return s, err
	}
	s.Settings, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Setting])
	if err != nil {
		return s, err
	}
	for _, name := range names {
		if _, ok := s.find(name); !ok {
			s.Missing = append(s.Missing, name)
		}
	}

	read := func(path string) ([]byte, error) {
		var text *string
		if err := c.QueryRow(ctx, "select pg_catalog.pg_read_file($1::text, true)", path).Scan(&text); err != nil {
			return nil, err
		}
		if text == nil {
			return nil, &fs.PathError{Op: "read", Path: path, Err: fs.ErrNotExist}
		}
		return []byte(*text), nil
	}
	if s.Limits, err = tuning.Detect(read); err != nil {
		s.LimitsProblem = err.Error()
	}
	if kernel, err := read("/proc/version"); err == nil {
		s.Kernel = strings.TrimSpace(string(kernel))
	}
	if mounts, err := read("/proc/self/mountinfo"); err == nil {
		s.SharedMemory = sharedMemory(string(mounts))
	}
	return s, ctx.Err()
}

func sharedMemory(mounts string) string {
	for line := range strings.Lines(mounts) {
		if fields := strings.Fields(line); len(fields) > 4 && fields[4] == "/dev/shm" {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func (s Snapshot) find(name string) (Setting, bool) {
	i := slices.IndexFunc(s.Settings, func(x Setting) bool { return x.Name == name })
	if i < 0 {
		return Setting{}, false
	}
	return s.Settings[i], true
}

// Unsafe lists the settings that protect the data, and that are not on. No
// measurement counts without them.
func (s Snapshot) Unsafe() []string {
	unsafe := []string{}
	for _, name := range []string{"fsync", "full_page_writes", "synchronous_commit", "data_checksums"} {
		if x, _ := s.find(name); x.Value != "on" {
			unsafe = append(unsafe, name)
		}
	}
	return unsafe
}

// Differences lists the recommendations that the database does not use.
func (s Snapshot) Differences(p tuning.Profile) []Difference {
	different := []Difference{}
	for _, want := range p.Settings {
		got, ok := s.find(want.Name)
		n, known := got.amount()
		if known && n == want.Value {
			continue
		}
		d := Difference{Name: want.Name, Recommended: want.Text(), Effective: "unknown", Source: got.Source}
		if known {
			d.Effective = tuning.Setting{Value: n, Bytes: want.Bytes}.Text()
		} else if ok {
			d.Effective = got.Value + got.Unit
		}
		different = append(different, d)
	}
	return different
}

// amount calculates the value without its unit. Postgres has units such as
// "8kB".
func (s Setting) amount() (int64, bool) {
	n, err := strconv.ParseInt(s.Value, 10, 64)
	if err != nil {
		return 0, false
	}
	if s.Unit == "" || n < 0 {
		return n, true
	}
	letters := strings.TrimLeft(s.Unit, "0123456789")
	size, ok := map[string]int64{"B": 1, "kB": 1 << 10, "MB": 1 << 20, "GB": 1 << 30}[letters]
	if !ok {
		return 0, false
	}
	if count := strings.TrimSuffix(s.Unit, letters); count != "" {
		pages, err := strconv.ParseInt(count, 10, 64)
		if err != nil {
			return 0, false
		}
		size *= pages
	}
	return n * size, true
}

// NewEvidence compares a snapshot with the profile for a budget. The quota and
// the size of the change files come from the snapshot.
func NewEvidence(s Snapshot, in tuning.Input) (Evidence, error) {
	in.Quota = s.Limits
	if x, ok := s.find("wal_segment_size"); ok {
		in.Segment, _ = x.amount()
	}
	p, err := tuning.Resolve(in)
	if err != nil {
		return Evidence{}, err
	}
	return Evidence{Snapshot: s, Profile: p, Differences: s.Differences(p), Unsafe: s.Unsafe(), Timings: "not measured"}, nil
}
