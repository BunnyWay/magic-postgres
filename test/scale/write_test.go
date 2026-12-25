package scale

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// confirmedAfter counts the confirmed orders that were sent after a moment.
func confirmedAfter(j Journal, moment time.Time) (n int) {
	for _, o := range j.Orders {
		if !o.Confirmed.IsZero() && o.Sent.After(moment) {
			n++
		}
	}
	return n
}

// TestWriteRate shows that the rate is for all workers together, and that a
// fast database gets all of it. The clock of the test stands still while
// Postgres or the disk works, so the speed of the computer has no effect.
func TestWriteRate(t *testing.T) {
	d := database(t)
	load(t, d.DSN(), Layout{Version: LayoutVersion, Seed: "magic", Chunks: 1}, 1)
	path, dsn := filepath.Join(t.TempDir(), "journal.jsonl"), d.DSN()
	before := 0
	for _, workers := range []int{1, 4} {
		synctest.Test(t, func(t *testing.T) {
			// The end is between two orders.
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second+5*time.Millisecond)
			defer cancel()
			if err := Write(ctx, dsn, path, WriteOptions{Workers: workers, Rate: 100}); err != nil {
				t.Fatal(err)
			}
		})
		j, err := ReadJournal(path)
		if err != nil {
			t.Fatal(err)
		}
		if sent, confirmed := len(j.Orders)-before, confirmedAfter(j, time.Time{})-before; sent != 200 || confirmed != 200 {
			t.Errorf("%d workers: %d orders and %d confirmed in 2 seconds, at 100 per second", workers, sent, confirmed)
		}
		before = len(j.Orders)
	}
}

// TestWrite writes from several connections, breaks them, and compares the
// journal with the database. A slow computer needs more time for the same
// number of orders. See TestWriteRate for the rate.
func TestWrite(t *testing.T) {
	d := database(t)
	m := load(t, d.DSN(), Layout{Version: LayoutVersion, Seed: "magic", Chunks: 1}, 1)
	path, dsn := filepath.Join(t.TempDir(), "journal.jsonl"), d.DSN()
	c := connect(t, dsn)

	// wait returns when the database confirmed a number of orders that were sent
	// after a moment.
	wait := func(orders int, moment time.Time) {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
			j, err := ReadJournal(path)
			if err != nil {
				t.Fatal(err)
			}
			n := confirmedAfter(j, moment)
			if n >= orders {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d confirmed orders in 1 minute, and %d are necessary", n, orders)
			}
		}
	}
	// write writes while during runs. It returns the complete journal.
	before := 0
	write := func(during func(begin time.Time)) Journal {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		begin, done := time.Now(), make(chan error, 1)
		go func() { done <- Write(ctx, dsn, path, WriteOptions{Workers: 4, Rate: 100}) }()
		// The writer also ends if during fails.
		func() {
			defer cancel()
			during(begin)
		}()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		took := time.Since(begin)
		j, err := ReadJournal(path)
		if err != nil {
			t.Fatal(err)
		}
		// A slow computer gets fewer orders, but none gets more.
		if n := len(j.Orders) - before; n > int(took/(10*time.Millisecond)) {
			t.Errorf("%d orders in %v, at 100 per second", n, took)
		}
		before = len(j.Orders)
		return j
	}
	first := write(func(begin time.Time) { wait(120, begin) })
	// The second run continues the numbers, also when its connections break.
	second := write(func(begin time.Time) {
		wait(50, begin)
		var ended int
		// Postgres waits until each connection is gone, so all later orders need a
		// new one.
		if err := c.QueryRow(t.Context(), `select count(*) filter (where pg_terminate_backend(pid, 30000)) from pg_stat_activity
			where backend_type = 'client backend' and pid <> pg_backend_pid()`).Scan(&ended); err != nil {
			t.Fatal(err)
		}
		if ended == 0 {
			t.Fatal("no connection broke")
		}
		wait(100, time.Now())
	})
	if !slices.Equal(second.Orders[:len(first.Orders)], first.Orders) {
		t.Error("the second run changed the orders of the first run")
	}
	numbers := map[int64]bool{}
	for _, o := range second.Orders {
		if numbers[o.N] {
			t.Errorf("order %d is there twice", o.N)
		}
		numbers[o.N] = true
	}

	check := func(want string) {
		t.Helper()
		l, err := VerifyWrites(t.Context(), d.DSN(), second, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(l.Problems, "\n"); (got == "") != (want == "") || !strings.Contains(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
		if l.Confirmed < 200 || l.Longest <= 0 || l.Uncertain < 1 || l.Confirmed+l.Uncertain != len(second.Orders) {
			t.Errorf("%+v", l)
		}
	}
	check("")
	// The writes do not change the known data.
	if got := problems(t, d.DSN(), m); len(got) != 0 {
		t.Errorf("problems: %q", got)
	}
	for _, step := range []struct{ damage, repair, want string }{
		{"update magic_scale.accounts set total = total + 1 where id = 7",
			"update magic_scale.accounts set total = total - 1 where id = 7", "1 accounts"},
		{"update magic_scale.orders set content = 'x' || content where n = 5",
			"update magic_scale.orders set content = substr(content, 2) where n = 5", "wrong content"},
		{"with o as (delete from magic_scale.orders where n = 9 returning *) update magic_scale.accounts set total = total - amount, orders = orders - 1 from o where id = account",
			"", "missing without a volume loss"},
	} {
		if _, err := c.Exec(t.Context(), step.damage); err != nil {
			t.Fatal(err)
		}
		check(step.want)
		if _, err := c.Exec(t.Context(), step.repair); err != nil {
			t.Fatal(err)
		}
	}
}

// TestWriteFailures shows that the writer reports a run without a result, and
// that it sends nothing that it cannot record.
func TestWriteFailures(t *testing.T) {
	t.Parallel()
	const nobody = "postgres://a:b@127.0.0.1:1/c"
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	options := WriteOptions{Workers: 2, Rate: 50}
	if err := Write(ctx, nobody, filepath.Join(dir, "journal.jsonl"), options); err == nil || !strings.Contains(err.Error(), "confirmed no order") {
		t.Errorf("no confirmed order: %v", err)
	}
	damaged := filepath.Join(dir, "damaged.jsonl")
	if err := os.WriteFile(damaged, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(t.Context(), nobody, damaged, options); err == nil || !strings.Contains(err.Error(), "damaged.jsonl") {
		t.Errorf("a damaged journal: %v", err)
	}
	for _, o := range []WriteOptions{{0, 1}, {1, 0}, {1, 2e9}} {
		if err := Write(t.Context(), nobody, filepath.Join(dir, "options.jsonl"), o); err == nil {
			t.Errorf("%+v: accepted", o)
		}
	}
}

// TestJournalStops breaks the journal of a running writer. The database then
// has no order that the journal does not have.
func TestJournalStops(t *testing.T) {
	d := database(t)
	load(t, d.DSN(), Layout{Version: LayoutVersion, Seed: "magic", Chunks: 1}, 1)
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	f, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	// The file is already closed then, but not the lock of the writer.
	defer f.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	time.AfterFunc(time.Second, func() { f.f.Close() })
	if err := write(ctx, d.DSN(), f, 0, WriteOptions{Workers: 4, Rate: 100}); err == nil || !strings.Contains(err.Error(), "journal") {
		t.Errorf("a broken journal: %v", err)
	}
	if ctx.Err() != nil {
		t.Error("the writer continues without a journal")
	}
	j, err := ReadJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	l, err := VerifyWrites(t.Context(), d.DSN(), j, time.Time{})
	if err != nil || len(l.Problems) > 0 || l.Confirmed == 0 {
		t.Errorf("%+v, %v", l, err)
	}
}
