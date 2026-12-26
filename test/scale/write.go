package scale

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// WriteOptions describe the load of the application.
type WriteOptions struct {
	Workers int
	// Rate is the number of orders per second, for all workers together. A slow
	// database gets fewer.
	Rate int
}

// These parts of an order follow from its number, so a check can repeat them.
const (
	orderAccount = "(n % 1000)::int"
	orderAmount  = "(n * 7919 % 1000)::int + 1"
	orderContent = "repeat(md5(n::text), 6)"
)

// These queries write one order, and compare all orders with their accounts.
const (
	addOrder = `
					with o as (insert into magic_scale.orders
						select n, ` + orderAccount + `, ` + orderAmount + `, ` + orderContent + ` from (values ($1::bigint)) v (n)
						returning account, amount)
					update magic_scale.accounts set total = total + amount, orders = orders + 1 from o where id = account`
	orderIsCorrect = `(account, amount, content) = (` + orderAccount + `, ` + orderAmount + `, ` + orderContent + `)`
	wrongAccounts  = `select count(*) from magic_scale.accounts a
			full join (select account, sum(amount) as total, count(*) as orders from magic_scale.orders group by account) o on account = id
			where a.id is null or (a.total, a.orders) is distinct from (coalesce(o.total, 0), coalesce(o.orders, 0))`
)

// maxRate is the highest rate that the clock of Write can give.
const maxRate = 10_000

// Write adds orders until the context ends, and records each one in the
// journal. An order is one transaction: a new row, and a change of its account.
// Write continues the numbers of the journal, and connects again after errors.
// It fails if the database confirmed no order, because then it proves nothing.
func Write(ctx context.Context, dsn, journal string, o WriteOptions) error {
	if o.Workers < 1 || o.Rate < 1 || o.Rate > maxRate {
		return fmt.Errorf("the writes need at least 1 worker, and 1 to %d orders per second", maxRate)
	}
	f, err := openJournal(journal)
	if err != nil {
		return err
	}
	return errors.Join(write(ctx, dsn, f, f.last, o), f.Close())
}

func write(ctx context.Context, dsn string, f *journalFile, after int64, o WriteOptions) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var last, confirmed atomic.Int64
	last.Store(after)
	tick := time.NewTicker(time.Second / time.Duration(o.Rate))
	defer tick.Stop()
	var group sync.WaitGroup
	var mu sync.Mutex
	var broken error
	for range o.Workers {
		group.Go(func() {
			s := &session{dsn: dsn}
			defer s.close()
			// An order goes to Postgres only if the journal has it. So a broken
			// journal ends all writes.
			record := func(l line) bool {
				err := f.write(l)
				if err != nil {
					mu.Lock()
					broken = err
					mu.Unlock()
					stop(err)
				}
				return err == nil
			}
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
				// An order without a connection was never sent, so it gets no
				// number.
				if err := s.try(ctx, func(*pgx.Conn) error { return nil }); err != nil {
					continue
				}
				n, sent := last.Add(1), time.Now()
				if !record(line{Type: Intent, N: n, At: sent}) {
					return
				}
				// Not the context of the caller: a cancelled write has an unknown
				// result.
				writing, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				_, err := s.conn.Exec(writing, addOrder, n)
				cancel()
				// Each error is an unknown result, because Postgres can commit and
				// then lose the connection. The time cannot go back.
				answer := line{Type: Unknown, N: n, At: sent.Add(time.Since(sent))}
				if err == nil {
					answer.Type = Confirmed
				} else {
					s.close()
				}
				if !record(answer) {
					return
				}
				if err == nil {
					confirmed.Add(1)
				}
			}
		})
	}
	group.Wait()
	if broken != nil {
		return broken
	}
	if confirmed.Load() == 0 {
		return ErrNoneConfirmed
	}
	return nil
}

// VerifyWrites compares the orders in the database with the journal. Each
// account must fit its orders, so half of a transaction is a problem too. The
// backup is the end of the last backup before the loss, or zero.
func VerifyWrites(ctx context.Context, dsn string, j Journal, backup time.Time) (l Loss, _ error) {
	s := &session{dsn: dsn}
	defer s.close()
	found := map[int64]bool{}
	var wrong, accounts int
	if err := s.do(ctx, func(c *pgx.Conn) error {
		clear(found)
		wrong = 0
		rows, err := c.Query(ctx, `select n, `+orderIsCorrect+` from magic_scale.orders`)
		if err != nil {
			return err
		}
		var n int64
		var correct bool
		if _, err := pgx.ForEachRow(rows, []any{&n, &correct}, func() error {
			found[n] = true
			if !correct {
				wrong++
			}
			return nil
		}); err != nil {
			return err
		}
		return c.QueryRow(ctx, wrongAccounts).Scan(&accounts)
	}); err != nil {
		return l, err
	}
	return j.compareAll(found, wrong, accounts, backup), nil
}

func (j Journal) compareAll(found map[int64]bool, wrong, accounts int, backup time.Time) Loss {
	l := j.Compare(found, backup)
	if wrong > 0 {
		l.Problems = append(l.Problems, fmt.Sprintf("%d orders have the wrong content", wrong))
	}
	if accounts > 0 {
		l.Problems = append(l.Problems, fmt.Sprintf("%d accounts do not fit their orders", accounts))
	}
	return l
}

// ErrNoneConfirmed means that the database confirmed no order, so the writes prove nothing.
var ErrNoneConfirmed = errors.New("the database confirmed no order")

// WriteEach sends some orders one after the other, and records each one in the
// journal, like Write. It is for a database that has no address: send writes the
// order in a different way, and returns nil only after the answer of Postgres. An
// error is an unknown result, and the next order still goes out.
func WriteEach(ctx context.Context, journal string, count int, send func(context.Context, int64) error) error {
	f, err := openJournal(journal)
	if err != nil {
		return err
	}
	confirmed := 0
	for n := f.last + 1; n <= f.last+int64(count) && ctx.Err() == nil; n++ {
		sent := time.Now()
		if err = f.write(line{Type: Intent, N: n, At: sent}); err != nil {
			break
		}
		failed := send(ctx, n)
		answer := line{Type: Unknown, N: n, At: sent.Add(time.Since(sent))}
		if failed == nil {
			answer.Type = Confirmed
			confirmed++
		}
		if err = f.write(answer); err != nil {
			break
		}
	}
	if err = errors.Join(err, f.Close(), ctx.Err()); err == nil && confirmed == 0 {
		err = ErrNoneConfirmed
	}
	return err
}

// Batches records orders like WriteEach, but one command writes many of them. It is
// for a channel that needs seconds for each command.
type Batches struct{ f *journalFile }

// OpenBatches continues the numbers of the journal.
func OpenBatches(journal string) (*Batches, error) {
	f, err := openJournal(journal)
	if err != nil {
		return nil, err
	}
	return &Batches{f}, nil
}

// Close ends the writes.
func (b *Batches) Close() error { return b.f.Close() }

// Write puts the intents of count orders on the disk, and then calls send one time.
// send returns the orders that Postgres confirmed. All others are unknown. A number
// never goes out a second time. An error means that the journal is broken.
func (b *Batches) Write(count int, send func(first, last int64) map[int64]bool) (confirmed int, err error) {
	first, last := b.f.last+1, b.f.last+int64(count)
	sent := time.Now()
	add := func(kind func(int64) lineType) error {
		at, number := sent.Add(time.Since(sent)), int64(0) // The time cannot go back.
		for n := first; n <= last; n++ {
			if number, err = b.f.add(line{Type: kind(n), N: n, At: at}); err != nil {
				return err
			}
		}
		return b.f.flush(number)
	}
	if err := add(func(int64) lineType { return Intent }); err != nil {
		return 0, err
	}
	b.f.last = last
	good := send(first, last)
	return confirmed, add(func(n int64) lineType {
		if !good[n] {
			return Unknown
		}
		confirmed++
		return Confirmed
	})
}
