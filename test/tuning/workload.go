// Package tuning compares limits for the change files (max_wal_size) with the
// same load on disposable databases. It measures, and changes no product part.
package tuning

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Workload is the work of one run. The same values always give the same rows
// and the same updates, so only the settings differ between two runs.
type Workload struct {
	// Rows of about 450 bytes, with one index in a random order.
	Rows int `json:"rows"`
	// Updates of one row each, at Rate for each second, from Clients sessions.
	Updates int `json:"updates"`
	Rate    int `json:"rate"`
	Clients int `json:"clients"`
	// Progress gets the number of confirmed updates and the row after each one.
	// It must be outside of the database, because a kill also ends this program.
	Progress io.Writer `json:"-"`
}

// Check refuses a workload that cannot run.
func (w Workload) Check() error {
	if w.Rows < chunk || w.Rows%chunk != 0 || w.Updates < 1 || w.Rate < 1 || w.Clients < 1 {
		return fmt.Errorf("the rows must be a multiple of %d, and all other numbers at least 1", chunk)
	}
	return nil
}

// chunk is the number of rows in one transaction of the load.
const chunk = 5000

// Phase is what one part of the load did.
type Phase struct {
	Name    string  `json:"name"`
	Seconds float64 `json:"seconds"`
	// The latency counts from the planned start, so a stall counts for all
	// updates that wait behind it. The load has none.
	P50, P95, P99, Max float64 `json:",omitzero"`

	WALBytes  int64 `json:"wal_bytes"`
	FullPages int64 `json:"full_pages"`
	// Timed and Requested are checkpoints that started.
	Timed     int64 `json:"timed"`
	Requested int64 `json:"requested"`
	Buffers   int64 `json:"checkpoint_buffers"`
	// PeakWAL is the most that pg_wal had, from samples.
	PeakWAL int64 `json:"peak_wal_bytes"`
	// PeakQueue is the most change files that waited for the archive. PeakAge is
	// the longest time that one of them waited, in seconds.
	PeakQueue int64   `json:"peak_queue"`
	PeakAge   float64 `json:"peak_age_seconds,omitzero"`
}

type counters struct{ wal, pages, timed, requested, buffers int64 }

func count(ctx context.Context, c *pgx.Conn) (n counters, err error) {
	// The checkpointer and the sessions report with a delay.
	if _, err = c.Exec(ctx, "select pg_stat_force_next_flush()"); err != nil {
		return n, err
	}
	time.Sleep(1200 * time.Millisecond)
	return n, c.QueryRow(ctx, `select (pg_current_wal_insert_lsn() - '0/0')::bigint, w.wal_fpi, c.num_timed, c.num_requested, c.buffers_written
		from pg_stat_wal w, pg_stat_checkpointer c`).Scan(&n.wal, &n.pages, &n.timed, &n.requested, &n.buffers)
}

const walState = `select (select coalesce(sum(size), 0)::bigint from pg_ls_waldir()),
	count(*), coalesce(extract(epoch from clock_timestamp() - min(modification)), 0)::float8
	from pg_ls_archive_statusdir() where name like '%.ready'`

// measure runs one phase, and looks at pg_wal in the meantime.
func measure(ctx context.Context, dsn, name string, work func(context.Context) ([]float64, error)) (p Phase, err error) {
	p.Name = name
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return p, err
	}
	defer c.Close(context.WithoutCancel(ctx))
	before, err := count(ctx, c)
	if err != nil {
		return p, err
	}
	sampling, stop := context.WithCancel(ctx)
	defer stop()
	sampled := make(chan error, 1)
	look := func() error {
		var size, queue int64
		var age float64
		// Not the context of the sampling: its end would close the connection.
		if err := c.QueryRow(ctx, walState).Scan(&size, &queue, &age); err != nil {
			return err
		}
		p.PeakWAL, p.PeakQueue, p.PeakAge = max(p.PeakWAL, size), max(p.PeakQueue, queue), max(p.PeakAge, age)
		return nil
	}
	go func() {
		for {
			if err := look(); err != nil {
				sampled <- err
				return
			}
			select {
			case <-sampling.Done():
				sampled <- nil
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	start := time.Now()
	waits, err := work(ctx)
	p.Seconds = time.Since(start).Seconds()
	stop()
	if err := errors.Join(err, <-sampled); err != nil {
		return p, fmt.Errorf("%s: %w", name, err)
	}
	after, err := count(ctx, c)
	if err != nil {
		return p, err
	}
	p.WALBytes, p.FullPages = after.wal-before.wal, after.pages-before.pages
	p.Timed, p.Requested, p.Buffers = after.timed-before.timed, after.requested-before.requested, after.buffers-before.buffers
	if len(waits) > 0 {
		slices.Sort(waits)
		p.P50, p.P95, p.P99, p.Max = percentile(waits, 50), percentile(waits, 95), percentile(waits, 99), waits[len(waits)-1]
	}
	return p, nil
}

// percentile reads a sorted list.
func percentile(sorted []float64, p float64) float64 {
	return sorted[max(int(math.Ceil(p/100*float64(len(sorted))))-1, 0)]
}

const largestEmpty = 100 << 20

// Empty refuses a server that is not new. It looks at the size of all
// databases, so a connection to the wrong server fails even if its selected
// database is empty.
func Empty(ctx context.Context, c *pgx.Conn) error {
	var size, tables int64
	err := c.QueryRow(ctx, `select (select sum(pg_database_size(oid))::bigint from pg_database),
		(select count(*) from pg_class where relkind in ('r', 'p', 'm') and oid >= 16384
			and not exists (select from pg_depend where classid = 'pg_class'::regclass and objid = pg_class.oid and deptype = 'e'))`).Scan(&size, &tables)
	if err != nil {
		return err
	}
	if size > largestEmpty || tables > 0 {
		return fmt.Errorf("this server is not new: %d MB and %d tables. Use a disposable database", size>>20, tables)
	}
	return nil
}

// Load creates the table and fills it.
func (w Workload) Load(ctx context.Context, dsn string) (Phase, error) {
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return Phase{}, err
	}
	defer c.Close(context.WithoutCancel(ctx))
	if err := Empty(ctx, c); err != nil {
		return Phase{}, err
	}
	if _, err := c.Exec(ctx, `create table tuning_item (id int primary key, key uuid not null, changes int not null, body text not null);
		create index on tuning_item (key)`); err != nil {
		return Phase{}, err
	}
	return measure(ctx, dsn, "load", func(ctx context.Context) ([]float64, error) {
		for first := 0; first < w.Rows; first += chunk {
			if _, err := c.Exec(ctx, `insert into tuning_item select i, md5(i::text)::uuid, 0,
				(select string_agg(md5(i::text || '.' || j), '') from generate_series(1, 12) j) from generate_series($1::int, $2::int) i`,
				first, first+chunk-1); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
}

// row selects the row of an update. The factor is a prime number, so the rows
// are spread over the table, and they are the same in each run.
func (w Workload) row(i int) int { return int(int64(i) * 7919 * 104729 % int64(w.Rows)) }

// Update changes single rows at a fixed rate. It fails if an update fails. Each
// part changes different rows: a second change of the same rows writes much
// less, because they are close together after the first one.
func (w Workload) Update(ctx context.Context, dsn, name string, part int) (Phase, error) {
	sessions := make([]*pgx.Conn, w.Clients)
	for i := range sessions {
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return Phase{}, err
		}
		defer c.Close(context.WithoutCancel(ctx))
		sessions[i] = c
	}
	return measure(ctx, dsn, name, func(ctx context.Context) ([]float64, error) {
		waits, errs := make([]float64, w.Updates), make([]error, w.Clients)
		start := time.Now()
		var all sync.WaitGroup
		var report sync.Mutex // The sessions share one writer.
		var confirmed int
		for n, c := range sessions {
			all.Go(func() {
				for i := n; i < w.Updates; i += w.Clients {
					planned := start.Add(time.Duration(i) * time.Second / time.Duration(w.Rate))
					time.Sleep(time.Until(planned))
					row := w.row(part*w.Updates + i)
					tag, err := c.Exec(ctx, "update tuning_item set changes = changes + 1, body = reverse(body) where id = $1", row)
					if err == nil && tag.RowsAffected() != 1 {
						err = errors.New("an update did not find its row")
					}
					if err != nil {
						errs[n] = err
						return
					}
					if w.Progress != nil {
						report.Lock()
						confirmed++
						fmt.Fprintf(w.Progress, "confirmed %d row %d\n", confirmed, row)
						report.Unlock()
					}
					waits[i] = float64(time.Since(planned).Microseconds()) / 1000
				}
			})
		}
		all.Wait()
		return waits, errors.Join(errs...)
	})
}

// Verify proves that no confirmed row or update is lost.
func (w Workload) Verify(ctx context.Context, dsn string, updates int) error {
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer c.Close(context.WithoutCancel(ctx))
	var rows, changes int
	if err := c.QueryRow(ctx, "select count(*), coalesce(sum(changes), 0) from tuning_item").Scan(&rows, &changes); err != nil {
		return err
	}
	if rows != w.Rows || changes != updates {
		return fmt.Errorf("%d rows and %d updates, want %d and %d", rows, changes, w.Rows, updates)
	}
	return nil
}
