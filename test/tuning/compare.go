package tuning

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/tuning"
	"github.com/BunnyWay/magic-postgres/internal/tuning/capture"
)

// Candidate is one limit to compare. All other settings stay the same.
type Candidate struct {
	Name string
	// Max is max_wal_size in bytes. min_wal_size is a quarter of it. Zero keeps
	// the values of initdb.
	Max int64
}

// Candidates are the present value, the careful start, and the limit of the
// profiles.
var Candidates = []Candidate{{"64MB", 0}, {"256MB", 256 << 20}, {"1GB", 1 << 30}}

func (c Candidate) args() []string {
	if c.Max == 0 {
		return nil
	}
	return tuning.InitArgs([]tuning.Setting{{Name: "max_wal_size", Value: c.Max, Bytes: true}, {Name: "min_wal_size", Value: c.Max / 4, Bytes: true}})
}

// Run is one database from its creation to its clean stop.
type Run struct {
	Candidate string            `json:"candidate"`
	Round     int               `json:"round"`
	Settings  map[string]string `json:"settings"`
	Load      Phase             `json:"load"`
	Update    Phase             `json:"update"`
	// Hints are from the start until the kill.
	Hints    int      `json:"hints"`
	Recovery Recovery `json:"recovery"`
	// Outage are updates of other rows while the archive fails.
	Outage Phase `json:"outage"`
	// Drain is the time until no change file waits, after the outage.
	Drain float64 `json:"drain_seconds"`
	// Settled is the size of pg_wal after the outage and two checkpoints.
	Settled int64   `json:"settled_wal_bytes"`
	Stop    float64 `json:"stop_seconds"`
	// The others are only from a run on the platform. Wait is the time from the
	// kill to the first query, with the time until the platform starts the
	// container. Free is the smallest free space of the volume in the outage.
	Wait float64 `json:"kill_to_query_seconds,omitzero"`
	Free int64   `json:"free_bytes,omitzero"`
	// GuardQueue is how much waited when the image gave up changes, and GuardFree
	// is the free space then.
	GuardQueue int64 `json:"guard_queue_bytes,omitzero"`
	GuardFree  int64 `json:"guard_free_bytes,omitzero"`
	// Busy is the load of the computer (one minute) at the start, after the
	// updates, and at the end. Compare times only if it is similar.
	Busy []string `json:"busy"`
}

// Report is everything about one comparison.
type Report struct {
	Started  time.Time `json:"started"`
	Machine  Machine   `json:"machine"`
	Workload Workload  `json:"workload"`
	Runs     []Run     `json:"runs"`
}

// order changes the first candidate in each round, so that a slow change of the
// computer does not always hit the same one.
func order(round int) []Candidate {
	n := round % len(Candidates)
	return append(slices.Clone(Candidates[n:]), Candidates[:n]...)
}

// Compare runs all candidates, one after the other. After each run, it calls
// save, so an interruption loses only one run.
func Compare(ctx context.Context, m Machine, w Workload, rounds int, save func(Report) error, log io.Writer) (Report, error) {
	r := Report{Started: time.Now().UTC(), Machine: m, Workload: w}
	if err := w.Check(); err != nil {
		return r, err
	}
	for round := range rounds {
		for _, c := range order(round) {
			begin := time.Now()
			run, err := one(ctx, m, w, c)
			if err != nil {
				return r, fmt.Errorf("round %d, %s: %w", round+1, c.Name, err)
			}
			run.Round = round + 1
			r.Runs = append(r.Runs, run)
			if err := save(r); err != nil {
				return r, err
			}
			fmt.Fprintf(log, "round %d, %s: %.0f seconds\n", round+1, c.Name, time.Since(begin).Seconds())
		}
	}
	return r, nil
}

func one(ctx context.Context, m Machine, w Workload, c Candidate) (r Run, err error) {
	r.Candidate = c.Name
	busy := func() {
		text, _ := os.ReadFile("/proc/loadavg")
		first, _, _ := strings.Cut(string(text), " ")
		r.Busy = append(r.Busy, first)
	}
	busy()
	s, err := start(ctx, m, c.args())
	defer func() { err = errors.Join(err, s.remove()) }()
	if err != nil {
		return r, err
	}
	dsn, err := s.ready(ctx)
	if err != nil {
		return r, err
	}
	if r.Settings, err = inspect(ctx, dsn, c); err != nil {
		return r, err
	}
	if r.Load, err = w.Load(ctx, dsn); err != nil {
		return r, err
	}
	if r.Update, err = w.Update(ctx, dsn, "update", 0); err != nil {
		return r, err
	}
	busy()
	log, err := s.logs(ctx)
	if err != nil {
		return r, err
	}
	r.Hints = countLines(strings.Split(log, "\n")).Hints
	if r.Recovery, dsn, err = s.crash(ctx); err != nil {
		return r, err
	}
	if err = w.Verify(ctx, dsn, w.Updates); err != nil {
		return r, fmt.Errorf("after the kill: %w", err)
	}
	if err = s.outage(ctx, true); err != nil {
		return r, err
	}
	if r.Outage, err = w.Update(ctx, dsn, "outage", 1); err != nil {
		return r, err
	}
	if err = s.outage(ctx, false); err != nil {
		return r, err
	}
	if r.Drain, r.Settled, err = Drain(ctx, dsn); err != nil {
		return r, err
	}
	// The stop must write changed buffers, as in real use.
	if _, err = w.Update(ctx, dsn, "before the stop", 2); err != nil {
		return r, err
	}
	if err = w.Verify(ctx, dsn, 3*w.Updates); err != nil {
		return r, fmt.Errorf("before the stop: %w", err)
	}
	r.Stop, err = s.stop(ctx)
	busy()
	return r, err
}

// inspect proves that the candidate is in effect, and that no setting that
// protects the data is off.
func inspect(ctx context.Context, dsn string, c Candidate) (map[string]string, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	s, err := capture.Capture(ctx, conn)
	if err != nil {
		return nil, err
	}
	if unsafe := s.Unsafe(); len(unsafe) > 0 {
		return nil, fmt.Errorf("these settings are not on: %v", unsafe)
	}
	settings := map[string]string{}
	for _, name := range []string{"max_wal_size", "min_wal_size", "wal_segment_size", "checkpoint_timeout", "checkpoint_warning",
		"checkpoint_completion_target", "shared_buffers", "fsync", "full_page_writes", "synchronous_commit", "data_checksums", "server_version"} {
		var value string
		if err := conn.QueryRow(ctx, "select current_setting($1)", name).Scan(&value); err != nil {
			return nil, err
		}
		settings[name] = value
	}
	if settings["max_wal_size"] != c.Name || settings["wal_segment_size"] != "1MB" {
		return nil, fmt.Errorf("max_wal_size is %s, want %s", settings["max_wal_size"], c.Name)
	}
	return settings, nil
}

// Drain waits until the archive has all change files.
func Drain(ctx context.Context, dsn string) (seconds float64, settled int64, err error) {
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return 0, 0, err
	}
	defer c.Close(context.WithoutCancel(ctx))
	begin := time.Now()
	for i := 0; ; i++ {
		// After failures, the archive waits for one minute. A new change file
		// wakes it. Not in each look: S3 can need longer for a file.
		if i%20 == 0 {
			if _, err = c.Exec(ctx, "select pg_logical_emit_message(false, 'tuning', ''), pg_switch_wal()"); err != nil {
				return 0, 0, err
			}
		}
		var size, queue int64
		if err = c.QueryRow(ctx, walState).Scan(&size, &queue, nil); err != nil {
			return 0, 0, err
		}
		// The newest file can still wait.
		if queue <= 1 {
			break
		}
		if time.Since(begin) > 10*time.Minute {
			return 0, 0, fmt.Errorf("%d change files still wait", queue)
		}
		time.Sleep(500 * time.Millisecond)
	}
	seconds = time.Since(begin).Seconds()
	for range 2 {
		if _, err = c.Exec(ctx, "checkpoint"); err != nil {
			return 0, 0, err
		}
	}
	return seconds, settled, c.QueryRow(ctx, walState).Scan(&settled, nil, nil)
}

// Summary writes the median of each number, and its smallest and largest value.
func (r Report) Summary() string {
	type row struct {
		name string
		of   func(Run) float64
	}
	rows := []row{
		{"Load: seconds", func(x Run) float64 { return x.Load.Seconds }},
		{"Load: change files, MB", func(x Run) float64 { return float64(x.Load.WALBytes) / (1 << 20) }},
		{"Load: complete pages in them", func(x Run) float64 { return float64(x.Load.FullPages) }},
		{"Load: requested checkpoints", func(x Run) float64 { return float64(x.Load.Requested) }},
		{"Load: most in `pg_wal`, MB", func(x Run) float64 { return float64(x.Load.PeakWAL) / (1 << 20) }},
		{"Updates: change files, MB", func(x Run) float64 { return float64(x.Update.WALBytes) / (1 << 20) }},
		{"Updates: requested checkpoints", func(x Run) float64 { return float64(x.Update.Requested) }},
		{"Updates: p50, ms", func(x Run) float64 { return x.Update.P50 }},
		{"Updates: p95, ms", func(x Run) float64 { return x.Update.P95 }},
		{"Updates: p99, ms", func(x Run) float64 { return x.Update.P99 }},
		{"Updates: longest, ms", func(x Run) float64 { return x.Update.Max }},
		{"Timed checkpoints, load and updates", func(x Run) float64 { return float64(x.Load.Timed + x.Update.Timed) }},
		{"Hints in the log", func(x Run) float64 { return float64(x.Hints) }},
		{"Kill: replayed, MB", func(x Run) float64 { return float64(x.Recovery.Bytes) / (1 << 20) }},
		{"Kill: replay, seconds", func(x Run) float64 { return x.Recovery.Replay }},
		{"Kill: until the first query, seconds", func(x Run) float64 { return x.Recovery.Seconds }},
		{"Outage: change files, MB", func(x Run) float64 { return float64(x.Outage.WALBytes) / (1 << 20) }},
		{"Outage: most files that wait", func(x Run) float64 { return float64(x.Outage.PeakQueue) }},
		{"Outage: most in `pg_wal`, MB", func(x Run) float64 { return float64(x.Outage.PeakWAL) / (1 << 20) }},
		{"Outage: `pg_wal` after it, MB", func(x Run) float64 { return float64(x.Settled) / (1 << 20) }},
		{"Clean stop, seconds", func(x Run) float64 { return x.Stop }},
	}
	if slices.ContainsFunc(r.Runs, func(x Run) bool { return x.Free > 0 }) {
		rows = append(rows, []row{
			{"Load: longest wait for the archive, seconds", func(x Run) float64 { return x.Load.PeakAge }},
			{"Updates: longest wait for the archive, seconds", func(x Run) float64 { return x.Update.PeakAge }},
			{"Outage: until the archive has all files, seconds", func(x Run) float64 { return x.Drain }},
			{"Outage: smallest free space, MB", func(x Run) float64 { return float64(x.Free) / (1 << 20) }},
			{"Kill: with the wait for the platform, seconds", func(x Run) float64 { return x.Wait }},
			{"Almost full volume: waiting files at the gap, MB", func(x Run) float64 { return float64(x.GuardQueue) / (1 << 20) }},
			{"Almost full volume: free space at the gap, MB", func(x Run) float64 { return float64(x.GuardFree) / (1 << 20) }},
		}...)
	}
	var names []string
	for _, x := range r.Runs {
		if !slices.Contains(names, x.Candidate) {
			names = append(names, x.Candidate)
		}
	}
	var b strings.Builder
	b.WriteString("| Median (smallest to largest) | " + strings.Join(names, " | ") + " |\n|---|" + strings.Repeat("---|", len(names)) + "\n")
	for _, row := range rows {
		fmt.Fprintf(&b, "| %s |", row.name)
		for _, name := range names {
			var all []float64
			for _, x := range r.Runs {
				if x.Candidate == name {
					all = append(all, row.of(x))
				}
			}
			b.WriteString(" " + spread(all) + " |")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func spread(all []float64) string {
	if len(all) == 0 {
		return "no run"
	}
	slices.SortFunc(all, cmp.Compare)
	middle := all[len(all)/2]
	if len(all)%2 == 0 {
		middle = (all[len(all)/2-1] + middle) / 2
	}
	if all[0] == all[len(all)-1] {
		return number(middle)
	}
	return fmt.Sprintf("%s (%s to %s)", number(middle), number(all[0]), number(all[len(all)-1]))
}

func number(n float64) string {
	if n >= 100 || n == float64(int64(n)) {
		return fmt.Sprintf("%.0f", n)
	}
	return fmt.Sprintf("%.1f", n)
}
