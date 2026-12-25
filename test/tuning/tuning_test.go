package tuning

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const line = `2026-12-25 09:00:%02d.500 UTC [41] HINT:  Consider increasing the configuration parameter \"max_wal_size\".`

func answer(count int) string {
	var lines []string
	for i := range count {
		lines = append(lines, `{"text": "`+fmt.Sprintf(line, i*3)+`", "secret": "hunter2"}`)
	}
	return `{"items": [` + strings.Join(lines, ",") + `]}`
}

func TestCountAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		want Hints
	}{
		"below the limit": {answer(5), Hints{Matches: 5, Hints: 5, Limit: 20, Seconds: 12, PerMinute: 20}},
		"at the limit":    {answer(20), Hints{Matches: 20, Hints: 20, Limit: 20, Capped: true, Seconds: 57, PerMinute: 20}},
		"no match":        {`{"items": []}`, Hints{Limit: 20}},
		"one text, two lines": {`["` + fmt.Sprintf(line, 0) + `\n` + fmt.Sprintf(line, 30) + `"]`,
			Hints{Matches: 2, Hints: 2, Limit: 20, Seconds: 30, PerMinute: 2}},
		"not a hint":     {`[{"message": "parameter \"max_wal_size\" changed"}]`, Hints{Matches: 1, Limit: 20}},
		"without a time": {`["Consider increasing the configuration parameter \"max_wal_size\"."]`, Hints{Matches: 1, Hints: 1, Limit: 20}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := CountAnswer(strings.NewReader(c.text), 20)
			if err != nil || got != c.want {
				t.Errorf("got %+v, %v, want %+v", got, err, c.want)
			}
		})
	}
}

// An answer that is not understood must not look like zero hints, and must not
// show its content.
func TestCountAnswerHidesTheInput(t *testing.T) {
	for _, text := range []string{"", "null", `"hunter2"`, "hunter2", `{"a": "hunter2"`, `[] hunter2`} {
		if _, err := CountAnswer(strings.NewReader(text), 20); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestReplay(t *testing.T) {
	const log = `LOG:  redo starts at 0/100
LOG:  redo done at 0/200 system usage: CPU: user: 0.00 s, system: 0.00 s, elapsed: 9.00 s
LOG:  redo starts at 0/FFFFFF00
LOG:  redo done at 1/100 system usage: CPU: user: 1.00 s, system: 0.20 s, elapsed: 2.50 s
`
	seconds, size, err := replay(log)
	if err != nil || seconds != 2.5 || size != 512 {
		t.Errorf("got %v, %v, %v", seconds, size, err)
	}
	if _, _, err := replay("LOG:  redo is not required"); err == nil {
		t.Error("a log without a repair has no error")
	}
}

func TestOrder(t *testing.T) {
	first := map[string]bool{}
	for round := range len(Candidates) {
		all := order(round)
		first[all[0].Name] = true
		for _, c := range Candidates {
			if !slices.Contains(all, c) {
				t.Errorf("round %d does not have %s", round, c.Name)
			}
		}
	}
	if len(first) != len(Candidates) {
		t.Errorf("only %v start a round", first)
	}
}

func TestWorkload(t *testing.T) {
	w := Workload{Rows: 900_000, Updates: 2000, Rate: 50, Clients: 8}
	if err := w.Check(); err != nil {
		t.Error(err)
	}
	seen := map[int]bool{}
	for i := range 3 * w.Updates {
		n := w.row(i)
		if n < 0 || n >= w.Rows {
			t.Fatalf("row %d", n)
		}
		seen[n] = true
	}
	if len(seen) != 3*w.Updates {
		t.Errorf("%d different rows for %d updates", len(seen), 3*w.Updates)
	}
	for _, w := range []Workload{{}, {Rows: 7, Updates: 1, Rate: 1, Clients: 1}, {Rows: chunk, Rate: 1, Clients: 1}} {
		if w.Check() == nil {
			t.Errorf("%+v has no error", w)
		}
	}
}

func TestSpread(t *testing.T) {
	for want, all := range map[string][]float64{"no run": nil, "2": {2, 2, 2}, "2 (1 to 9)": {9, 1, 2}, "1.5 (1 to 2)": {2, 1}, "151 (150 to 152)": {150.4, 151.2, 152}} {
		if got := spread(all); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
