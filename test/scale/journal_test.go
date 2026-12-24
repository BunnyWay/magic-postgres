package scale

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestLosses uses ten orders, 10 seconds apart. Order n is confirmed at n*10 s.
func TestLosses(t *testing.T) {
	zero := time.Unix(1000, 0)
	at := func(seconds int) time.Time { return zero.Add(time.Duration(seconds) * time.Second) }
	except := func(missing ...int64) map[int64]bool {
		found := map[int64]bool{}
		for n := int64(1); n <= 10; n++ {
			found[n] = true
		}
		for _, n := range missing {
			delete(found, n)
		}
		return found
	}
	extra := except()
	extra[11] = true

	for name, c := range map[string]struct {
		found       map[int64]bool
		lost        time.Time
		unconfirmed int64
		window      time.Duration
		missing     int
		want        string
	}{
		"all orders":                     {found: except()},
		"missing without a loss":         {found: except(10), missing: 1, want: "without a volume loss"},
		"missing without an answer":      {found: except(5), unconfirmed: 5},
		"unknown order":                  {found: extra, want: "did not send"},
		"newest orders lost":             {found: except(9, 10), lost: at(101), window: 11 * time.Second, missing: 2},
		"nothing lost":                   {found: except(), lost: at(101)},
		"too many orders lost":           {found: except(4, 5, 6, 7, 8, 9, 10), lost: at(101), window: 61 * time.Second, missing: 7},
		"order in the middle lost":       {found: except(8), lost: at(101), window: 21 * time.Second, missing: 1, want: "in the middle"},
		"orders after the loss stay":     {found: except(5), lost: at(55), window: 5 * time.Second, missing: 1},
		"order lost after the loss":      {found: except(5, 8), lost: at(55), window: 5 * time.Second, missing: 2, want: "without a volume loss"},
		"parallel orders are not a hole": {found: except(8), lost: at(85), window: 5 * time.Second, missing: 1},
	} {
		j := Journal{Lost: c.lost}
		for n := int64(1); n <= 10; n++ {
			o := Order{N: n, Sent: at(int(n)*10 - 1), Confirmed: at(int(n) * 10)}
			if n == c.unconfirmed {
				o.Confirmed = time.Time{}
			}
			j.Orders = append(j.Orders, o)
		}
		r := j.Compare(c.found, time.Time{})
		got := strings.Join(r.Problems, "\n")
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
		if r.Window != c.window || r.Missing != c.missing {
			t.Errorf("%s: window %v and %d missing, want %v and %d", name, r.Window, r.Missing, c.window, c.missing)
		}
	}
}

func add(t *testing.T, path string, lines ...line) {
	t.Helper()
	f, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if err := f.write(l); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestJournalFile shows that a second process continues the record, also after
// a crash in the middle of a line.
func TestJournalFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	at := time.Now().Add(-time.Hour).UTC()
	add(t, path, line{Intent, 1, at}, line{Confirmed, 1, at.Add(time.Second)}, line{Intent, 2, at}, line{Unknown, 2, at}, line{Intent, 3, at})
	torn := func(text string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(text)
		f.Close()
		j, err := ReadJournal(path)
		if err != nil || len(j.Orders) != 3 || !j.Lost.IsZero() {
			t.Fatalf("with a partial tail: %+v, %v", j, err)
		}
	}
	torn(`{"type":"confirmed","n":3,"at":"2026-`)
	add(t, path, line{Intent, 4, at})
	if j, err := ReadJournal(path); err != nil || len(j.Orders) != 4 {
		t.Fatalf("after a partial tail: %+v, %v", j, err)
	}
	add(t, path, line{Confirmed, 4, at.Add(time.Minute)})

	if err := MarkLost(path, time.Now().Add(time.Hour)); err == nil {
		t.Error("a loss in the future is accepted")
	}
	if err := MarkLost(path, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := MarkLost(path, at); err == nil {
		t.Error("a second loss is accepted")
	}
	j, err := ReadJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Orders) != 4 || !j.Orders[0].Confirmed.Equal(at.Add(time.Second)) || !j.Lost.Equal(at.Add(time.Minute)) {
		t.Errorf("%+v", j)
	}
	// Order 2 failed, and order 3 has no answer. Both have an unknown result.
	if !j.Orders[1].Confirmed.IsZero() || !j.Orders[2].Confirmed.IsZero() {
		t.Errorf("an unknown result is confirmed: %+v", j)
	}
}

// TestJournalRefusals shows that a damaged record never passes as a good one.
func TestJournalRefusals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	const (
		sent = `{"type":"intent","n":1,"at":"2026-12-24T10:00:00Z"}` + "\n"
		ack  = `{"type":"confirmed","n":1,"at":"2026-12-24T10:00:01Z"}` + "\n"
		lost = `{"type":"lost","at":"2026-12-24T10:00:02Z"}` + "\n"
	)
	for name, text := range map[string]string{
		"damaged line":         sent + `{"type":"conf` + "\n" + lost,
		"damaged last line":    sent + `{"type":"conf` + "\n",
		"empty line":           sent + "\n" + ack,
		"empty object":         sent + "{}\n",
		"two values":           strings.TrimSpace(sent) + ack,
		"unknown type":         `{"type":"sent","n":1,"at":"2026-12-24T10:00:00Z"}` + "\n",
		"unknown field":        `{"type":"intent","n":1,"at":"2026-12-24T10:00:00Z","x":1}` + "\n",
		"no number":            `{"type":"intent","at":"2026-12-24T10:00:00Z"}` + "\n",
		"negative number":      `{"type":"intent","n":-1,"at":"2026-12-24T10:00:00Z"}` + "\n",
		"no time":              `{"type":"intent","n":1}` + "\n",
		"repeated intent":      sent + sent,
		"answer without order": ack,
		"two answers":          sent + ack + ack,
		"answer after unknown": sent + strings.Replace(ack, "confirmed", "unknown", 1) + ack,
		"answer before order":  strings.Replace(sent, "10:00:00", "11:00:00", 1) + ack,
		"two losses":           lost + lost,
		"loss with a number":   strings.Replace(lost, `"at"`, `"n":1,"at"`, 1),
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if j, err := ReadJournal(path); err == nil {
			t.Errorf("%s: accepted as %+v", name, j)
		}
		if err := MarkLost(path, time.Now()); err == nil {
			t.Errorf("%s: MarkLost continues it", name)
		}
	}
	if err := os.WriteFile(path, []byte(sent+ack+lost), 0o600); err != nil {
		t.Fatal(err)
	}
	if j, err := ReadJournal(path); err != nil || len(j.Orders) != 1 || j.Orders[0].Confirmed.IsZero() || j.Lost.IsZero() {
		t.Errorf("a good journal: %+v, %v", j, err)
	}
}

// TestOneWriter shows that two writers cannot use the same order numbers, and
// that the loss can go into the journal of a running writer.
func TestOneWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	f, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openJournal(path); err == nil {
		t.Error("a second writer is accepted")
	}
	if _, err := HoldWrites(path); err == nil {
		t.Error("the hold ignores the writer")
	}
	if err := MarkLost(path, time.Now()); err != nil {
		t.Error(err)
	}
	if err := f.write(line{Intent, 1, time.Now()}); err != nil {
		t.Error(err)
	}
	f.err = errors.New("the disk was full")
	if err := f.write(line{Intent, 2, time.Now()}); err == nil {
		t.Error("the journal continues after a failed write")
	}
	f.Close()
	f.err = nil
	if err := f.write(line{Intent, 3, time.Now()}); err == nil {
		t.Error("a failed write gives no error")
	}
	release, err := HoldWrites(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openJournal(path); err == nil {
		t.Error("a writer starts during the hold")
	}
	if err := release(); err != nil {
		t.Error(err)
	}
	again, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
	if j, err := ReadJournal(path); err != nil || len(j.Orders) != 1 || j.Lost.IsZero() {
		t.Errorf("%+v, %v", j, err)
	}
}

// TestFailedSync shows that a failed sync fails each line that is not on the
// disk yet. Linux reports the failure only once, so the next sync succeeds
// although the line of the other worker is lost.
func TestFailedSync(t *testing.T) {
	f, err := openJournal(filepath.Join(t.TempDir(), "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	written := func() int64 {
		info, err := f.f.Stat()
		if err != nil {
			t.Error(err)
		}
		return info.Size()
	}
	started := make(chan struct{})
	var calls atomic.Int32
	f.sync = func() error {
		if calls.Add(1) > 1 {
			return nil
		}
		before := written()
		close(started)
		// The second line is in the file before this sync fails.
		for deadline := time.Now().Add(5 * time.Second); written() == before; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Error("no second line")
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		return syscall.EIO
	}
	first := make(chan error, 1)
	go func() { first <- f.write(line{Intent, 1, time.Now()}) }()
	<-started
	if err := f.write(line{Intent, 2, time.Now()}); !errors.Is(err, syscall.EIO) {
		t.Errorf("the line of the other worker: %v", err)
	}
	if err := <-first; !errors.Is(err, syscall.EIO) {
		t.Errorf("the line with the failed sync: %v", err)
	}
	if err := f.write(line{Intent, 3, time.Now()}); !errors.Is(err, syscall.EIO) {
		t.Errorf("a line after the failure: %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("%d syncs, also after the failure", n)
	}
}

// TestCombinedSync shows that one sync serves all lines that wait for it.
func TestCombinedSync(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	f, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	f.sync = func() error {
		calls.Add(1)
		time.Sleep(20 * time.Millisecond)
		return f.f.Sync()
	}
	const n = 40
	var group sync.WaitGroup
	for i := range n {
		group.Go(func() {
			if err := f.write(line{Intent, int64(i + 1), time.Now()}); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got < 1 || got > n/2 {
		t.Errorf("%d syncs for %d lines", got, n)
	}
	if j, err := ReadJournal(path); err != nil || len(j.Orders) != n {
		t.Errorf("%d lines, %v", len(j.Orders), err)
	}
}
