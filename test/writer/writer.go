// Package writer adds numbered rows during a test, and records outside the
// database which rows Postgres confirmed. After the test, it finds each
// confirmed row that is missing.
package writer

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxLoss is the promise: a volume loss costs the writes of 1 minute at most.
const MaxLoss = time.Minute

// Table is where the rows go.
const Table = "magic_writer"

// pause limits the writer to about 200 rows per second.
const pause = 5 * time.Millisecond

// Writer writes from one connection, one row at a time.
type Writer struct {
	stop context.CancelFunc
	done chan struct{}

	mu        sync.Mutex
	dsn       string
	started   []time.Time // started[n-1] is when row n was sent
	confirmed []time.Time // confirmed[n-1] is zero if row n got no answer
	losses    []time.Time
	longest   time.Duration
}

// Start creates the table and starts to write. The writer connects again after
// each error, until Stop.
func Start(ctx context.Context, dsn string) (*Writer, error) {
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, "create table "+Table+" (n bigint primary key, content text not null)"); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	w := &Writer{stop: stop, done: make(chan struct{}), dsn: dsn}
	go w.run(ctx)
	return w, nil
}

// MoveTo sends the next rows to a different address, for example after a
// restore.
func (w *Writer) MoveTo(dsn string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dsn = dsn
}

// VolumeLost records that the volume is gone. Call it directly after the
// database stopped, and before a new database starts.
func (w *Writer) VolumeLost() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.losses = append(w.losses, time.Now())
}

// Stop ends the writer. The last row has its answer when Stop returns.
func (w *Writer) Stop() {
	w.stop()
	<-w.done
}

// Confirmed returns the number of rows that Postgres confirmed.
func (w *Writer) Confirmed() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, t := range w.confirmed {
		if !t.IsZero() {
			n++
		}
	}
	return n
}

// Longest returns the longest time that one confirmed write took.
func (w *Writer) Longest() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.longest
}

func (w *Writer) run(ctx context.Context) {
	defer close(w.done)
	var c *pgx.Conn
	var connected string
	drop := func() {
		if c != nil {
			closing, cancel := context.WithTimeout(context.Background(), time.Second)
			c.Close(closing)
			cancel()
			c = nil
		}
	}
	defer drop()
	for ctx.Err() == nil {
		w.mu.Lock()
		dsn := w.dsn
		w.mu.Unlock()
		if c != nil && dsn != connected {
			drop()
		}
		if c == nil {
			connecting, cancel := context.WithTimeout(ctx, 5*time.Second)
			new, err := pgx.Connect(connecting, dsn)
			cancel()
			if err != nil {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			c, connected = new, dsn
		}

		w.mu.Lock()
		start := time.Now()
		w.started = append(w.started, start)
		w.confirmed = append(w.confirmed, time.Time{})
		n := int64(len(w.started))
		w.mu.Unlock()

		// Not the context of Stop: a cancelled write has an unknown result.
		writing, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err := c.Exec(writing, "insert into "+Table+" values ($1, $2)", n, content(n))
		cancel()
		if err != nil {
			// The row can exist or not. It keeps its number, and the next row
			// gets a new one.
			drop()
			continue
		}
		w.mu.Lock()
		now := time.Now()
		w.confirmed[n-1] = now
		w.longest = max(w.longest, now.Sub(start))
		w.mu.Unlock()
		time.Sleep(pause)
	}
}

func content(n int64) string {
	sum := md5.Sum(fmt.Append(nil, "row ", n))
	return hex.EncodeToString(sum[:])
}

// Verify compares the database with the record. It returns one line for each
// kind of problem. Call Stop first.
func (w *Writer) Verify(ctx context.Context, c *pgx.Conn) ([]string, error) {
	rows, err := c.Query(ctx, "select n, content from "+Table)
	if err != nil {
		return nil, err
	}
	found := map[int64]string{}
	var n int64
	var text string
	if _, err := pgx.ForEachRow(rows, []any{&n, &text}, func() error {
		found[n] = text
		return nil
	}); err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return compare(w.started, w.confirmed, w.losses, found), nil
}

// compare finds the rows that break the promise:
//
//   - Without a volume loss, no confirmed row is missing.
//   - A volume loss costs only rows from the last minute before it.
//   - It costs only the newest rows. No older row is missing in the middle.
//   - Each row has the correct content, and the writer sent it.
func compare(started, confirmed, losses []time.Time, found map[int64]string) (problems []string) {
	kinds := map[string][]int64{}
	add := func(kind string, n int64) { kinds[kind] = append(kinds[kind], n) }

	// newest[i] is the newest row that survived loss i.
	newest := make([]int64, len(losses))
	for n := int64(1); n <= int64(len(started)); n++ {
		if _, ok := found[n]; !ok {
			continue
		}
		for i, loss := range losses {
			if started[n-1].Before(loss) {
				newest[i] = n
			}
		}
	}
	for n := int64(1); n <= int64(len(started)); n++ {
		text, ok := found[n]
		at := confirmed[n-1]
		switch {
		case ok && text != content(n):
			add("have the wrong content", n)
		case ok || at.IsZero():
			// Correct, or never confirmed.
		default:
			loss := -1
			for i, t := range losses {
				if at.Before(t) {
					loss = i
					break
				}
			}
			switch {
			case loss < 0:
				add("were confirmed, but are missing without a volume loss", n)
			case losses[loss].Sub(at) > MaxLoss:
				add(fmt.Sprintf("are missing, and are older than %v before the volume loss", MaxLoss), n)
			case n < newest[loss]:
				add("are missing in the middle: newer rows survived", n)
			}
		}
	}
	for n := range found {
		if n < 1 || n > int64(len(started)) {
			add("exist, but the writer did not send them", n)
		}
	}
	for kind, numbers := range kinds {
		first := numbers[0]
		for _, n := range numbers {
			first = min(first, n)
		}
		problems = append(problems, fmt.Sprintf("%d rows %s. The first is row %d.", len(numbers), kind, first))
	}
	return problems
}
