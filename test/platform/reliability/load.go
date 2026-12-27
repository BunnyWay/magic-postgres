package reliability

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

const (
	// loadPause gives up to 50 orders each second on one connection.
	loadPause = 20 * time.Millisecond
	loadBatch = 200
	// loadChunks are the bulk rows, with 33 MB each. The volume has 1 GB.
	loadChunks  = 4
	loadWaiting = 64
	// lookPause and lookLimit keep the looks close together, also when a stop cuts one.
	lookPause = 2 * time.Second
	lookLimit = 10 * time.Second
	// lookScript reads its own time first. So a file that it does not see is newer, or in S3.
	lookScript = query + `"select 'at=' || extract(epoch from clock_timestamp())" ` +
		`-c "select 'oldest=' || coalesce(extract(epoch from min(modification))::text, 'none') from pg_ls_archive_statusdir() where name like '%.ready'" ` +
		`-c "select 'uploaded=' || coalesce(extract(epoch from last_archived_time)::text, 'none') from pg_stat_archiver"`
	// writerScript finds the session of BatchScript. Its last statement is always one of these.
	writerScript = query + `"select 'writer=' || coalesce(string_agg(pid::text, '_'), 'none') from pg_stat_activity ` +
		`where backend_type = 'client backend' and pid <> pg_backend_pid() ` +
		`and (query like 'execute next_order%' or query like 'select ''confirmed''%' or query like 'do %pg_sleep%')"`
	countScript = query + `"select 'orders=' || count(*) || e'\\nnewest=' || coalesce(max(n), 0) from magic_scale.orders where n > %d"`
	// besideScript counts the orders between the first and the last bulk transaction. The
	// transaction numbers show it, and no clock is necessary. They do not show that an order
	// commits while one bulk transaction is open.
	besideScript = query + `"select 'beside=' || count(*) from magic_scale.orders where xmin::text::bigint between ` +
		`(select min(xmin::text::bigint) from magic_scale.chunks where chunk > 0) and (select max(xmin::text::bigint) from magic_scale.chunks)"`
)

// Load writes orders and bulk rows into the app of a different package, and finds each lost
// one. It uses the writer of the soak, and the checks of the package scale.
type Load struct {
	s      *soaking
	layout scale.Layout
	sums   scale.Manifest
	// app is a copy for the looks, because a restart can change the pod during a look.
	app atomic.Pointer[Resource]
}

// NewLoad has the journal of the orders in the folder dir, in the form of this package.
func (d *Driver) NewLoad(dir string, book *Ledger) *Load {
	d.open(dir, book)
	l := &Load{s: &soaking{Driver: d}, layout: scale.Layout{Version: scale.LayoutVersion, Seed: book.Run, Chunks: loadChunks}}
	l.Follow(*book.App)
	return l
}

// Follow gives the looks the newest state of the app.
func (l *Load) Follow(app Resource) { l.app.Store(&app) }

// look is the archive at one moment, in seconds of the clock of the database.
type look struct {
	at float64
	// oldest is when the oldest waiting change file was complete, or at.
	oldest float64
	// uploaded is when the last file was in S3. 0 is never.
	uploaded float64
}

func (l *Load) look(ctx context.Context) (x look, err error) {
	d, book := *l.s.Driver, *l.s.Book
	book.App = l.app.Load()
	d.open(d.dir, &book)
	ctx, cancel := context.WithTimeout(ctx, lookLimit)
	defer cancel()
	got, err := d.ask(ctx, database, "archive", lookScript)
	if err != nil {
		return x, err
	}
	number := func(name string, none float64) (n float64) {
		if got[name] == "none" {
			return none
		}
		n, bad := strconv.ParseFloat(got[name], 64)
		err = errors.Join(err, bad)
		return n
	}
	x.at = number("at", 0)
	x.oldest, x.uploaded = min(number("oldest", x.at), x.at), number("uploaded", 0)
	if err != nil || x.at == 0 {
		return x, platform.Plain("the look at the archive does not have the known form")
	}
	return x, nil
}

// longest is an upper limit for the time between a complete change file and its upload. A
// file that a look does not see any more was in S3 at the last upload, or before it. So no
// upload between two looks is missing, also if a restart is between them.
func longest(looks []look) (delay float64) {
	for i, x := range looks {
		delay = max(delay, x.at-x.oldest)
		if i == 0 {
			continue
		}
		switch last := looks[i-1]; {
		case x.uploaded < last.uploaded: // A crash deletes the statistics.
			delay = max(delay, x.at-last.oldest)
		case x.uploaded > last.at:
			delay = max(delay, x.uploaded-last.oldest)
		}
	}
	return delay
}

// Watch looks at the archive during the work, and until all changes of the work are in S3.
// Its facts have the longest delay.
func (l *Load) Watch(ctx context.Context, work func() error) (map[string]string, error) {
	var looks []look
	sure := func() error {
		return l.s.Until(ctx, l.s.Time.Ready, "look at the archive", func() (bool, error) {
			x, err := l.look(ctx)
			if err == nil {
				looks = append(looks, x)
			}
			return true, err
		})
	}
	if err := sure(); err != nil {
		return nil, err
	}
	if err := func() error {
		stop, done := make(chan struct{}), make(chan struct{})
		defer func() { close(stop); <-done }()
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				case <-time.After(min(lookPause, l.s.Time.Poll)):
				}
				if x, err := l.look(ctx); err == nil {
					looks = append(looks, x)
				}
			}
		}()
		if err := work(); err != nil {
			return err
		}
		wal, err := l.s.endFile(ctx)
		if err == nil {
			_, err = l.s.arrives(ctx, wal)
		}
		return err
	}(); err != nil {
		return nil, err
	}
	if err := sure(); err != nil {
		return nil, err
	}
	return map[string]string{"archive_seconds": strconv.FormatFloat(longest(looks), 'f', 1, 64), "samples": strconv.Itoa(len(looks))}, nil
}

// Write makes the tables. Then one session writes bulk rows, and a second one writes orders.
func (l *Load) Write(ctx context.Context) (map[string]string, error) {
	text, err := scale.LoadScript(l.layout, 0, 1, loadWaiting)
	if err != nil {
		return nil, fatal{Err: err}
	}
	confirmed := 0
	facts, err := l.Watch(ctx, func() error {
		// The first bulk rows come with the tables, so the looks begin before them.
		if err := l.s.Until(ctx, l.s.Time.Ready, "tables", func() (bool, error) {
			_, err := l.s.sql(ctx, l.s.Time.Change, "tables", "set client_min_messages = error;\ndrop schema if exists magic_scale cascade;\n"+text)
			return true, err
		}); err != nil {
			return err
		}
		var bulk, broken error
		loaded := make(chan struct{})
		var writer sync.WaitGroup
		writer.Go(func() {
			defer close(loaded)
			bulk = l.bulk(ctx)
		})
		for working := true; working && broken == nil; {
			var n int
			n, broken = l.Orders(ctx, loadBatch)
			confirmed += n
			select {
			case <-loaded:
				working = false
			default:
			}
		}
		writer.Wait()
		return errors.Join(bulk, broken)
	})
	if err != nil {
		return nil, err
	}
	var got map[string]string
	if err := l.s.Until(ctx, l.s.Time.Ready, "orders beside the bulk rows", func() (bool, error) {
		got, err = l.s.ask(ctx, database, "orders beside the bulk rows", besideScript)
		return true, err
	}); err != nil {
		return nil, err
	}
	if n, err := strconv.Atoi(got["beside"]); err != nil || n == 0 || confirmed == 0 {
		return nil, stop("the database confirmed no order between the first and the last bulk transaction, so this case is not proven")
	}
	facts["orders_beside_bulk"], facts["orders_confirmed"], facts["bulk_bytes"] = got["beside"], strconv.Itoa(confirmed), strconv.FormatInt(int64(l.sums.Data), 10)
	return facts, nil
}

// bulk writes all other chunks, and keeps the sums of all rows.
func (l *Load) bulk(ctx context.Context) error {
	text, err := scale.LoadScript(l.layout, 1, l.layout.Chunks, loadWaiting)
	if err != nil {
		return fatal{Err: err}
	}
	out, err := l.s.sql(ctx, l.s.Time.Change, "bulk rows", text)
	if err != nil {
		return err
	}
	scan, err := scale.ParseScan(out)
	if err == nil {
		l.sums, err = scan.Manifest(l.s.Book.Run, l.layout)
	}
	return err
}

// More writes one batch that the database must confirm at least partly. All of it is in S3
// at the end.
func (l *Load) More(ctx context.Context) (map[string]string, error) {
	n := 0
	facts, err := l.Watch(ctx, func() (err error) {
		if n, err = l.Orders(ctx, loadBatch); err == nil && n == 0 {
			err = platform.Plain("the database confirmed no order")
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	facts["orders"] = strconv.Itoa(n)
	return facts, nil
}

// Orders writes one batch. An order without an answer is unknown, and never an error.
func (l *Load) Orders(ctx context.Context, count int) (confirmed int, err error) {
	record, err := scale.OpenBatches(filepath.Join(l.s.dir, ordersFile))
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, record.Close()) }()
	return record.Write(count, func(first, last int64) map[int64]bool {
		out, err := l.s.sql(ctx, l.s.Time.Change, fmt.Sprintf("orders %d to %d", first, last), scale.BatchScript(first, last, loadPause))
		if err != nil {
			l.s.Log("# " + err.Error())
		}
		good := map[int64]bool{}
		for _, m := range confirmedLine.FindAllStringSubmatch(out, -1) {
			if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && n >= first && n <= last {
				good[n] = true
			}
		}
		return good
	})
}

// Last is the highest number that the journal has. The next batch begins after it.
func (l *Load) Last() (last int64, err error) {
	journal, err := scale.ReadJournal(filepath.Join(l.s.dir, ordersFile))
	for _, o := range journal.Orders {
		last = max(last, o.N)
	}
	return last, err
}

// Count is how many orders with a higher number than last are in the database, also unknown
// ones, and the highest number of them.
func (l *Load) Count(ctx context.Context, last int64) (count int, newest int64, err error) {
	got, err := l.s.ask(ctx, database, "number of orders", fmt.Sprintf(countScript, last))
	if err != nil {
		return 0, 0, err
	}
	count, err = strconv.Atoi(got["orders"])
	newest, bad := strconv.ParseInt(got["newest"], 10, 64)
	return count, newest, errors.Join(err, bad)
}

// Writer is the process of Postgres that writes a batch now, or "none".
func (l *Load) Writer(ctx context.Context) (string, error) {
	got, err := l.s.ask(ctx, database, "process of the writer", writerScript)
	if err == nil && strings.Contains(got["writer"], "_") {
		err = platform.Plain("more than one writer")
	}
	return got["writer"], err
}

// Compare reads all rows in the app of the ledger. No confirmed order and no bulk row can be
// missing or different.
func (l *Load) Compare(ctx context.Context, book *Ledger) (map[string]string, error) {
	l.s.Book = book
	journal, err := scale.ReadJournal(filepath.Join(l.s.dir, ordersFile))
	if err != nil {
		return nil, err
	}
	text, err := scale.CheckScript(l.layout)
	if err != nil {
		return nil, err
	}
	var scan scale.Scan
	if err := l.s.Until(ctx, l.s.Time.Ready, "complete list of the rows", func() (bool, error) {
		out, err := l.s.sql(ctx, l.s.Time.Change, "check of the rows", text)
		if err == nil {
			scan, err = scale.ParseScan(out)
		}
		return true, err
	}); err != nil {
		return nil, err
	}
	loss := scan.Orders(journal, time.Time{})
	rows, err := scan.Result(l.sums, nil)
	if err != nil {
		return nil, err
	}
	if problems := append(loss.Problems, rows.Problems...); len(problems) > 0 {
		return nil, stop("ROWS ARE LOST OR CHANGED: " + strings.Join(problems, "; "))
	}
	if loss.Confirmed == 0 {
		return nil, stop("the database confirmed no order")
	}
	count, _, err := l.Count(ctx, 0)
	return map[string]string{"orders_confirmed": strconv.Itoa(loss.Confirmed), "orders_unknown": strconv.Itoa(loss.Uncertain),
		"orders_missing": strconv.Itoa(loss.Missing), "orders_in_database": strconv.Itoa(count)}, err
}
