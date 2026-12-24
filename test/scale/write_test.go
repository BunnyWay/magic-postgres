package scale

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWrite writes from several connections, breaks them, and compares the
// journal with the database.
func TestWrite(t *testing.T) {
	d := database(t)
	m := load(t, d.DSN(), Layout{Version: LayoutVersion, Seed: "magic", Chunks: 1}, 1)
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	c := connect(t, d.DSN())

	write := func(during func()) Journal {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		done := make(chan error)
		go func() { done <- Write(ctx, d.DSN(), path, WriteOptions{Workers: 4, Rate: 100}) }()
		time.Sleep(time.Second)
		during()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		j, err := ReadJournal(path)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	first := write(func() {})
	if n := len(first.Orders); n < 120 || n > 220 {
		t.Errorf("%d orders in 2 seconds, at 100 per second", n)
	}
	// The second run continues the numbers, also when its connections break.
	second := write(func() {
		if _, err := c.Exec(t.Context(), `select pg_terminate_backend(pid) from pg_stat_activity
			where backend_type = 'client backend' and pid <> pg_backend_pid()`); err != nil {
			t.Error(err)
		}
	})
	if len(second.Orders) < len(first.Orders)+100 {
		t.Errorf("%d orders, then %d", len(first.Orders), len(second.Orders))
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
