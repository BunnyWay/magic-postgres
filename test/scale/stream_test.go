package scale

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestStream(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	s, err := NewStream(path)
	if err != nil {
		t.Fatal(err)
	}
	zero := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return zero.Add(time.Duration(ms) * time.Millisecond) }
	for _, l := range []struct {
		text string
		at   int
		ok   bool
	}{
		{"confirmed=1 2026-12-25T10:00:00.000Z", 1, false}, // Nobody sent it.
		{"sent=2", 1, false},
		{"sent=1", 10, true},
		{"sent=2", 11, false}, // The answer for order 1 is missing.
		{"confirmed=1 2026-12-25T10:00:00.050Z", 100, true},
		{"confirmed=1 2026-12-25T10:00:00.050Z", 101, false},
		{"sent=2", 100, true}, // It arrived together with the answer.
		{"confirmed=2", 101, false},
		{"confirmed=2 2026-12-25T10:00:00.100Z", 450, true},
		{"sent=3", 460, true},
		{"psql: hunter2", 470, false},
	} {
		if err := s.Line(l.text, at(l.at)); (err == nil) != l.ok || err != nil && !errors.Is(err, ErrOtherLine) {
			t.Errorf("%q: %v", l.text, err)
		}
	}
	if s.Delay() != 300*time.Millisecond {
		t.Error(s.Delay())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := MarkLost(path, at(1000)); err != nil {
		t.Fatal(err)
	}
	j, err := ReadJournal(path)
	if err != nil || len(j.Orders) != 3 || !j.Orders[2].Confirmed.IsZero() || !j.Orders[1].Sent.After(j.Orders[0].Confirmed) {
		t.Fatalf("%+v %v", j, err)
	}
	// Order 1 is a hole, because order 2 survived. Order 3 has no answer.
	l := j.Compare(map[int64]bool{2: true}, time.Time{})
	if l.Missing != 1 || l.Uncertain != 1 || len(l.Problems) != 1 {
		t.Errorf("%+v", l)
	}
	if l := j.Compare(map[int64]bool{1: true, 3: true}, time.Time{}); l.Missing != 1 || l.Window != 550*time.Millisecond {
		t.Errorf("%+v", l)
	}
	if _, err := NewStream(path); err == nil {
		t.Error("a stream continues an old journal")
	}
}
