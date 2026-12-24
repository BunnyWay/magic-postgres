package backup

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// at names a change file with 1 MB: the timeline and the position.
func at(timeline uint32, n uint64) Segment { return segmentAt(timeline, n, mb) }

func fullAt(s Segment) Backup { return Backup{Label: f1, First: s, Last: s, Start: now, Stop: now} }

// play runs steps such as "1:5" (arrived), "drop 1:6", and "history 2 1 0/600028".
func play(t *testing.T, steps ...string) *Journal {
	t.Helper()
	j := &Journal{SegmentSize: mb}
	for i, step := range steps {
		var timeline, parent uint32
		var n uint64
		var lsn string
		var err error
		when := now.Add(time.Duration(i) * time.Second)
		if _, e := fmt.Sscanf(step, "history %d %d %s", &timeline, &parent, &lsn); e == nil {
			err = j.history(fmt.Sprintf("%08X.history", timeline), []byte(fmt.Sprintf("%d\t%s\tno recovery target\n", parent, lsn)))
		} else if _, e := fmt.Sscanf(step, "drop %d:%d", &timeline, &n); e == nil {
			err = j.giveUp(at(timeline, n), at(timeline, n), when)
		} else if _, e := fmt.Sscanf(step, "%d:%d", &timeline, &n); e == nil {
			err = j.arrived(at(timeline, n), when, when)
		} else {
			t.Fatalf("step %q", step)
		}
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	return j
}

func (j *Journal) text() string {
	out := []string{}
	name := func(s Segment) string {
		n, _ := s.number(j.SegmentSize)
		return fmt.Sprintf("%d:%d", s.Timeline, n)
	}
	for _, g := range j.Gaps {
		out = append(out, g.Reason+" "+name(g.From)+"-"+name(g.To))
	}
	return name(j.First) + " " + name(j.Last) + " [" + strings.Join(out, ", ") + "]"
}

func TestArrivals(t *testing.T) {
	for name, c := range map[string]struct {
		steps []string
		want  string
	}{
		"in order":            {[]string{"1:5", "1:6", "1:7"}, "1:5 1:7 []"},
		"again after a crash": {[]string{"1:5", "1:6", "1:6", "1:5"}, "1:5 1:6 []"},
		"over a boundary":     {[]string{"1:4095", "1:4096"}, "1:4095 1:4096 []"},
		"some never came":     {[]string{"1:5", "1:9"}, "1:5 1:9 [not seen 1:6-1:8]"},
		"they come later":     {[]string{"1:5", "1:9", "1:7", "1:6", "1:8"}, "1:5 1:9 []"},
		"one comes later":     {[]string{"1:5", "1:9", "1:7"}, "1:5 1:9 [not seen 1:6-1:6, not seen 1:8-1:8]"},
		"before the start":    {[]string{"1:5", "1:3"}, "1:5 1:5 []"},

		"dropped":                 {[]string{"1:5", "drop 1:6", "drop 1:7", "1:8"}, "1:5 1:8 [dropped 1:6-1:7]"},
		"dropped first":           {[]string{"drop 1:5", "1:6"}, "1:5 1:6 [dropped 1:5-1:5]"},
		"two outages":             {[]string{"1:5", "drop 1:6", "1:7", "drop 1:8", "1:9"}, "1:5 1:9 [dropped 1:6-1:6, dropped 1:8-1:8]"},
		"dropped, then again":     {[]string{"1:5", "drop 1:6", "drop 1:6"}, "1:5 1:6 [dropped 1:6-1:6]"},
		"dropped, but it is safe": {[]string{"1:5", "1:6", "drop 1:6"}, "1:5 1:6 []"},
		"dropped, then it came":   {[]string{"1:5", "drop 1:6", "1:6"}, "1:5 1:6 []"},
		"dropped after a hole":    {[]string{"1:5", "drop 1:8"}, "1:5 1:8 [not seen 1:6-1:7, dropped 1:8-1:8]"},

		// 0/600028 is inside file 6, so file 6 exists again on the new timeline.
		"new timeline":              {[]string{"1:4", "1:5", "history 2 1 0/600028", "2:6", "2:7"}, "1:4 2:7 []"},
		"new timeline at a border":  {[]string{"1:5", "1:6", "history 2 1 0/700000", "2:7"}, "1:5 2:7 []"},
		"old timeline has more":     {[]string{"1:4", "1:5", "1:6", "1:7", "history 2 1 0/600028", "2:6"}, "1:4 2:6 []"},
		"old timeline has less":     {[]string{"1:3", "history 2 1 0/600028", "2:6"}, "1:3 2:6 [not seen 1:4-1:5]"},
		"old one comes later":       {[]string{"1:3", "history 2 1 0/600028", "2:6", "1:4", "1:5"}, "1:3 2:6 []"},
		"wrong old one comes later": {[]string{"1:5", "history 2 1 0/600028", "2:6", "2:8", "1:7"}, "1:5 2:8 [not seen 2:7-2:7]"},
		"gap on both timelines":     {[]string{"1:3", "history 2 1 0/600028", "2:8"}, "1:3 2:8 [not seen 1:4-1:5, not seen 2:6-2:7]"},
		"new timeline starts late":  {[]string{"1:5", "history 2 1 0/600028", "2:8"}, "1:5 2:8 [not seen 2:6-2:7]"},
		"both at one time":          {[]string{"1:4", "1:5", "1:6", "1:7", "1:8", "1:9", "history 2 1 0/600028", "2:8"}, "1:4 2:8 [not seen 2:6-2:7]"},
		"gap after the branch":      {[]string{"1:4", "1:5", "drop 1:6", "drop 1:7", "1:8", "history 2 1 0/600028", "2:6"}, "1:4 2:6 []"},
		"gap over the branch":       {[]string{"1:4", "drop 1:5", "drop 1:6", "1:7", "history 2 1 0/600028", "2:6"}, "1:4 2:6 [dropped 1:5-1:5]"},
		"start is after the branch": {[]string{"1:8", "history 2 1 0/600028", "2:6"}, "2:6 2:6 []"},
		// Without the history, nobody can prove the connection.
		"timeline without history": {[]string{"1:5", "drop 1:6", "2:7", "2:8"}, "2:7 2:8 []"},
		"history of others":        {[]string{"1:5", "history 3 2 0/600028", "3:6"}, "3:6 3:6 []"},
	} {
		if got := play(t, c.steps...).text(); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
	j := play(t, "1:5", "1:6", "1:5", "drop 1:7")
	if !j.LastArrival.Equal(now.Add(time.Second)) {
		t.Errorf("last arrival: %v", j.LastArrival)
	}
	if j.arrived(Segment{1, 0, 5000}, now, now) == nil || (&Journal{}).arrived(at(1, 1), now, now) == nil {
		t.Error("a wrong file size is accepted")
	}
}

func TestNeedsFull(t *testing.T) {
	for name, c := range map[string]struct {
		steps  []string
		backup Backup
		want   bool
	}{
		"complete":                {[]string{"1:5", "1:6", "1:7"}, fullAt(at(1, 6)), false},
		"starts with the journal": {[]string{"1:5", "1:6"}, fullAt(at(1, 5)), false},
		"next file":               {[]string{"1:5"}, fullAt(at(1, 6)), false},
		"backup is older":         {[]string{"1:5"}, fullAt(at(1, 4)), true},
		"nothing arrived":         {nil, fullAt(at(1, 4)), true},
		"gap after the backup":    {[]string{"1:5", "1:6", "drop 1:7", "1:8"}, fullAt(at(1, 6)), true},
		"gap is the first file":   {[]string{"1:5", "drop 1:6", "1:7"}, fullAt(at(1, 6)), true},
		"gap before the backup":   {[]string{"1:5", "drop 1:6", "1:7"}, fullAt(at(1, 7)), false},
		"before the new timeline": {[]string{"1:4", "1:5", "history 2 1 0/600028", "2:6"}, fullAt(at(1, 5)), false},
		"on a branch that ended":  {[]string{"1:4", "1:5", "1:6", "1:7", "history 2 1 0/600028", "2:6", "2:7", "2:8"}, fullAt(at(1, 7)), true},
		"ahead on the old branch": {[]string{"1:5", "history 2 1 0/600028", "2:6"}, fullAt(at(1, 9)), true},
		"damaged":                 {[]string{"1:5"}, Backup{Label: f1, First: at(1, 5), Problem: "x"}, true},
		"only a small backup":     {[]string{"1:5"}, Backup{Label: i1, First: at(1, 5)}, true},
	} {
		if got := play(t, c.steps...).NeedsFull([]Backup{c.backup}); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	if !play(t, "1:5").NeedsFull(nil) {
		t.Error("without a backup, no full one is necessary")
	}
}

func TestVerify(t *testing.T) {
	stored := func(s ...Segment) map[Segment]bool {
		out := map[Segment]bool{}
		for _, x := range s {
			out[x] = true
		}
		return out
	}
	steps := []string{"1:4", "1:5", "history 2 1 0/600028", "2:6", "drop 2:7", "2:8", "2:9"}
	for name, c := range map[string]struct {
		stored   map[Segment]bool
		from, to Segment
		want     string
	}{
		"all are there":       {stored(at(1, 4), at(1, 5), at(2, 6), at(2, 8), at(2, 9)), at(1, 4), at(2, 9), "1:4 2:9 [dropped 2:7-2:7]"},
		"two are gone":        {stored(at(1, 4), at(2, 8), at(2, 9)), at(1, 4), at(2, 9), "1:4 2:9 [dropped 2:7-2:7, lost 1:5-1:5, lost 2:6-2:6]"},
		"wrong timeline":      {stored(at(1, 4), at(1, 5), at(1, 6), at(2, 8), at(2, 9)), at(1, 4), at(2, 9), "1:4 2:9 [dropped 2:7-2:7, lost 2:6-2:6]"},
		"newer than the list": {stored(at(2, 8)), at(2, 8), at(2, 8), "1:4 2:9 [dropped 2:7-2:7]"},
		"old ones expired":    {stored(at(2, 8), at(2, 9)), at(2, 8), at(2, 9), "1:4 2:9 [dropped 2:7-2:7]"},
		"wider than we know":  {stored(at(1, 4), at(1, 5), at(2, 6), at(2, 8), at(2, 9)), at(1, 1), at(2, 99), "1:4 2:9 [dropped 2:7-2:7]"},
		"empty list":          {nil, at(2, 8), at(2, 9), "1:4 2:9 [dropped 2:7-2:7, lost 2:8-2:9]"},
	} {
		j := play(t, steps...)
		if err := j.verify(c.stored, c.from, c.to, now); err != nil {
			t.Fatal(err)
		}
		if got := j.text(); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestHistoryFile(t *testing.T) {
	j := &Journal{SegmentSize: mb}
	if err := j.history("00000003.history", []byte("1\t0/300000\ta\n\n2\t1/600028\tb\n")); err != nil {
		t.Fatal(err)
	}
	// Only the last line is about the parent.
	if want := (Branch{Timeline: 3, Parent: 2, Number: 4096 + 6}); len(j.Branches) != 1 || j.Branches[0] != want {
		t.Errorf("%+v, want %+v", j.Branches, want)
	}
	for _, c := range [][2]string{
		{"00000002.history", ""}, {"00000002.history", "x"}, {"00000002.history", "1\tx\n"}, {"00000002.history", "2\t0/1\n"},
		{"00000002.history", "0\t0/1\n"}, {"x.history", "1\t0/1\n"}, {"00000002", "1\t0/1\n"},
	} {
		if j.history(c[0], []byte(c[1])) == nil {
			t.Errorf("%q: accepted", c)
		}
	}
}

// TestJournalAgainstModel compares the gaps with a simple list, after random
// steps in a random order.
func TestJournalAgainstModel(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for round := range 300 {
		const first, count = 4090, 20
		j := &Journal{SegmentSize: mb}
		if err := j.arrived(at(1, first), now, now); err != nil {
			t.Fatal(err)
		}
		inS3, last := map[uint64]bool{first: true}, uint64(first)
		for range 40 {
			n := first + random.Uint64N(count)
			step := func(s Segment, t time.Time) error { return j.giveUp(s, s, t) }
			if random.IntN(3) > 0 {
				step = func(s Segment, t time.Time) error { return j.arrived(s, t, t) }
				inS3[n] = true
			}
			if err := step(at(1, n), now); err != nil {
				t.Fatal(err)
			}
			last = max(last, n)
		}
		newestGap := uint64(0)
		for n := uint64(first); n <= last; n++ {
			if j.missing(n) == inS3[n] {
				t.Fatalf("round %d: file %d, %s", round, n, j.text())
			}
			if !inS3[n] {
				newestGap = n
			}
		}
		if !j.valid() || j.Last != at(1, last) {
			t.Fatalf("round %d: %s", round, j.text())
		}
		for n := uint64(first); n <= last; n++ {
			if want := n <= newestGap; j.NeedsFull([]Backup{fullAt(at(1, n))}) != want {
				t.Fatalf("round %d: backup at %d, want %v, %s", round, n, want, j.text())
			}
		}
	}
}
