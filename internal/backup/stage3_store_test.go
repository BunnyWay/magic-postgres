package backup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func testStore(t *testing.T) Store {
	return Store{Path: filepath.Join(private(t), "journal.json"), SystemID: testSystemID, SegmentSize: mb}
}

func (s Store) mustRead(t *testing.T) *Journal {
	t.Helper()
	j, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	return j
}

var (
	good    = Output{}
	refused = Output{Exit: 82, Stderr: []byte("ERROR: [082]: unable to push WAL file")}
)

func TestAnswerToPostgres(t *testing.T) {
	const file = "000000010000000000000006"
	for name, c := range map[string]struct {
		push Push
		want Answer
		text string
	}{
		"stored":              {Push{File: file, Result: good, From: at(1, 6), To: at(1, 8)}, Stored, "1:5 1:6 []"},
		"failed":              {Push{File: file, Result: refused}, TryAgain, "1:5 1:5 []"},
		"failed, volume full": {Push{File: file, Result: refused, From: at(1, 6), To: at(1, 6)}, Dropped, "1:5 1:6 [dropped 1:6-1:6]"},
		// One record holds the complete queue.
		"failed, long queue": {Push{File: file, Result: refused, From: at(1, 6), To: at(1, 90)}, Dropped, "1:5 1:90 [dropped 1:6-1:90]"},
		"queue with a hole":  {Push{File: "000000010000000000000008", Result: refused, From: at(1, 8), To: at(1, 9)}, Dropped, "1:5 1:9 [not seen 1:6-1:7, dropped 1:8-1:9]"},
		// Postgres can ask again for a file that arrived.
		"arrived before":         {Push{File: "000000010000000000000005", Result: refused, From: at(1, 5), To: at(1, 7)}, Dropped, "1:5 1:7 [dropped 1:6-1:7]"},
		"queue is not this file": {Push{File: file, Result: refused, From: at(1, 7), To: at(1, 9)}, TryAgain, "1:5 1:5 []"},
		"queue on two timelines": {Push{File: file, Result: refused, From: at(1, 6), To: at(2, 9)}, TryAgain, "1:5 1:5 []"},
		"tool did not start":     {Push{File: file, Result: Output{Exit: -1}, From: at(1, 6), To: at(1, 6)}, Dropped, "1:5 1:6 [dropped 1:6-1:6]"},
		"tool drops the file":    {Push{File: file, Result: Output{Stderr: []byte("WARN: dropped WAL file '" + file + "' because archive queue exceeded 1GB")}}, TryAgain, "1:5 1:5 []"},
		"same, in the output":    {Push{File: file, Result: Output{Stdout: []byte("P00   WARN: dropped WAL file '" + file + "'")}}, TryAgain, "1:5 1:5 []"},
		"error, but exit 0":      {Push{File: file, Result: Output{Stderr: []byte("ERROR: [082]")}}, TryAgain, "1:5 1:5 []"},

		"backup label": {Push{File: file + ".00000028.backup", Result: good}, Stored, "1:5 1:5 []"},
		// Postgres sends the files in order, so this file must not hold the others.
		// No restore needs it.
		"backup label, failed":  {Push{File: file + ".00000028.backup", Result: refused}, TryAgain, "1:5 1:5 []"},
		"backup label, full":    {Push{File: "000000010000000000000005.00000028.backup", Result: refused, From: at(1, 6), To: at(1, 9)}, Dropped, "1:5 1:9 [dropped 1:6-1:9]"},
		"part of a file, full":  {Push{File: file + ".partial", Result: refused, From: at(1, 6), To: at(1, 9)}, TryAgain, "1:5 1:5 []"},
		"part of a file":        {Push{File: file + ".partial", Result: good}, Stored, "1:5 1:5 []"},
		"history":               {Push{File: "00000002.history", Result: good, History: []byte("1\t0/600028\tx\n")}, Stored, "1:5 1:5 []"},
		"history, not readable": {Push{File: "00000002.history", Result: good}, Stored, "1:5 1:5 []"},
		// Without this file, no restore can follow the new timeline.
		"history, queue full": {Push{File: "00000002.history", Result: refused, From: at(1, 6), To: at(1, 9)}, TryAgain, "1:5 1:5 []"},
		"wrong file size":     {Push{File: "000000010000000000001388", Result: good}, TryAgain, "1:5 1:5 []"},
	} {
		s := testStore(t)
		if a, err := s.Record(Push{File: "000000010000000000000005", Result: good, At: now}); a != Stored || err != nil {
			t.Fatal(a, err)
		}
		c.push.At = now
		got, err := s.Record(c.push)
		if got != c.want || (err != nil) != (name == "wrong file size" || strings.HasPrefix(name, "queue is") || strings.HasPrefix(name, "queue on")) {
			t.Errorf("%s: %v, %v, want %v", name, got, err, c.want)
		}
		if text := s.mustRead(t).text(); text != c.text {
			t.Errorf("%s: %s, want %s", name, text, c.text)
		}
	}
	if TryAgain.Acknowledge() || !Stored.Acknowledge() || !Dropped.Acknowledge() || Answer(99).Acknowledge() {
		t.Error("wrong answer to Postgres")
	}
}

// TestNoAnswerWithoutRecord is the most important rule: Postgres deletes a
// file after a good answer.
func TestNoAnswerWithoutRecord(t *testing.T) {
	for _, name := range []string{"stored", "dropped"} {
		s := testStore(t)
		// A folder in the place of the file: nobody can replace it.
		if err := os.MkdirAll(filepath.Join(s.Path, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		p := Push{File: "000000010000000000000006", At: now}
		if name == "dropped" {
			p.Result, p.From, p.To = refused, at(1, 6), at(1, 6)
		}
		if a, err := s.Record(p); err == nil || a.Acknowledge() {
			t.Errorf("%s: %v, %v", name, a, err)
		}
	}
}

func TestJournalSurvivesRestart(t *testing.T) {
	s := testStore(t)
	for _, p := range []Push{
		{File: "000000010000000000000005"}, {File: "000000010000000000000006", Result: refused, From: at(1, 6), To: at(1, 6)},
		{File: "00000002.history", History: []byte("1\t0/700000\tx\n")}, {File: "000000020000000000000007"},
	} {
		p.At = now
		if _, err := s.Record(p); err != nil {
			t.Fatal(err)
		}
	}
	j := s.mustRead(t)
	if got, want := j.text(), "1:5 2:7 [dropped 1:6-1:6]"; got != want || j.SystemID != testSystemID || j.Restarted != "" || !j.LastArrival.Equal(now) {
		t.Errorf("%+v, %s, want %s", j, got, want)
	}
	if got := names(t, filepath.Dir(s.Path)); len(got) != 1 {
		t.Errorf("files: %v", got)
	}
}

func TestJournalStartsAgainWithoutProof(t *testing.T) {
	base := testStore(t)
	if _, err := base.Record(Push{File: "000000010000000000000005", At: now}); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(base.Path)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		content string
		change  func(*Store)
	}{
		"different database":  {string(content), func(s *Store) { s.SystemID++ }},
		"different file size": {string(content), func(s *Store) { s.SegmentSize = 16 * mb }},
		"cut":                 {string(content[:len(content)/2]), nil},
		"empty":               {"", nil},
		"null":                {"null", nil},
		"endless branches":    {strings.Replace(string(content), "{", `{"Branches":[{"Timeline":1,"Parent":1,"Number":9}],`, 1), nil},
		"wrong gap":           {strings.Replace(string(content), "{", `{"Gaps":[{"From":"000000010000000000000009","To":"000000010000000000000006"}],`, 1), nil},
		"no last file":        {strings.Replace(string(content), `"Last"`, `"Other"`, 1), nil},
	} {
		s := testStore(t)
		if err := os.WriteFile(s.Path, []byte(c.content), 0o600); err != nil {
			t.Fatal(err)
		}
		if c.change != nil {
			c.change(&s)
		}
		j := s.mustRead(t)
		if j.Restarted == "" || j.First != (Segment{}) || !j.NeedsFull([]Backup{fullAt(at(1, 5))}) {
			t.Errorf("%s: %+v", name, j)
		}
		// The reason stays visible after the next file.
		if _, err := s.Record(Push{File: "000000010000000000000008", At: now}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if s.mustRead(t).Restarted == "" {
			t.Errorf("%s: the reason is gone", name)
		}
	}
	if j := testStore(t).mustRead(t); j.Restarted != "" || !j.NeedsFull(nil) {
		t.Errorf("no journal: %+v", j)
	}
	wrong := base
	wrong.SystemID = 0
	if _, err := wrong.Read(); err == nil {
		t.Error("a journal without a database is accepted")
	}
}

func TestStoreVerify(t *testing.T) {
	s := testStore(t)
	for _, f := range []string{"000000010000000000000005", "000000010000000000000006"} {
		if _, err := s.Record(Push{File: f, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	before := s.mustRead(t)
	if _, err := s.Record(Push{File: "000000010000000000000007", At: now}); err != nil {
		t.Fatal(err)
	}
	// File 7 arrived after the list, so it is not lost.
	if err := s.Verify(map[Segment]bool{at(1, 5): true}, before.First, before.Last, now); err != nil {
		t.Fatal(err)
	}
	if got, want := s.mustRead(t).text(), "1:5 1:7 [lost 1:6-1:6]"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

func TestStoreWithTwoWriters(t *testing.T) {
	s := testStore(t)
	if _, err := s.Record(Push{File: at(1, 1).String(), At: now}); err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	for n := uint64(2); n <= 40; n++ {
		wait.Go(func() {
			if _, err := s.Record(Push{File: at(1, n).String(), At: now}); err != nil {
				t.Error(err)
			}
		})
	}
	wait.Wait()
	if got, want := s.mustRead(t).text(), "1:1 1:40 []"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// TestOutageIsRecorded keeps the first failure and the return of S3. Only an
// upload that worked proves the return.
func TestOutageIsRecorded(t *testing.T) {
	s := testStore(t)
	push := func(n uint64, result Output, when time.Time) {
		t.Helper()
		if _, err := s.Record(Push{File: at(1, n).String(), Result: result, At: when}); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(since, until time.Time) {
		t.Helper()
		if o := s.mustRead(t).Outage; !o.Since.Equal(since) || !o.Until.Equal(until) {
			t.Errorf("%+v, want %v to %v", o, since, until)
		}
	}
	never, minute := time.Time{}, time.Minute
	push(5, good, now)
	expect(never, never)
	push(6, refused, now.Add(minute))
	push(6, refused, now.Add(2*minute))
	expect(now.Add(minute), never)
	push(6, good, now.Add(3*minute))
	push(7, good, now.Add(4*minute))
	expect(now.Add(minute), now.Add(3*minute))
	push(8, refused, now.Add(5*minute))
	expect(now.Add(5*minute), never)
}

// TestReserve gives its space back when the volume has none.
func TestReserve(t *testing.T) {
	s := testStore(t)
	if err := s.reserve(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(s.reservePath())
	if err != nil || info.Size() != reserveSize {
		t.Fatalf("%v, %v", info, err)
	}
	tries := 0
	full := func() error {
		tries++
		if _, err := os.Stat(s.reservePath()); err == nil {
			return &os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}
		}
		return nil
	}
	if err := s.withReserve(full); err != nil || tries != 2 {
		t.Errorf("%v after %d tries", err, tries)
	}
	// Without a reserve, there is nothing to give.
	tries = 0
	if err := s.withReserve(func() error { tries++; return syscall.ENOSPC }); !errors.Is(err, syscall.ENOSPC) || tries != 1 {
		t.Errorf("%v after %d tries", err, tries)
	}
	// A different problem does not need space.
	if err := s.reserve(); err != nil {
		t.Fatal(err)
	}
	if err := s.withReserve(func() error { return syscall.EACCES }); !errors.Is(err, syscall.EACCES) {
		t.Error(err)
	}
	if _, err := os.Stat(s.reservePath()); err != nil {
		t.Error("the reserve is gone without a reason")
	}
}
