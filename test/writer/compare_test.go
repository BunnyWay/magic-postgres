package writer

import (
	"strings"
	"testing"
	"time"
)

// TestCompare uses ten rows, 10 seconds apart. Row n is confirmed at n*10 s.
func TestCompare(t *testing.T) {
	zero := time.Unix(1000, 0)
	at := func(seconds int) time.Time { return zero.Add(time.Duration(seconds) * time.Second) }
	except := func(missing ...int64) map[int64]string {
		found := map[int64]string{}
		for n := int64(1); n <= 10; n++ {
			found[n] = content(n)
		}
		for _, n := range missing {
			delete(found, n)
		}
		return found
	}
	wrong := except()
	wrong[4] = "other"
	extra := except()
	extra[11] = content(11)

	for name, c := range map[string]struct {
		found       map[int64]string
		losses      []time.Time
		unconfirmed int
		want        string
	}{
		"all rows":                         {found: except()},
		"missing row":                      {found: except(10), want: "missing without a volume loss"},
		"missing row without an answer":    {found: except(5), unconfirmed: 5},
		"existing row without an answer":   {found: except(), unconfirmed: 5},
		"wrong content":                    {found: wrong, want: "wrong content"},
		"unknown row":                      {found: extra, want: "did not send"},
		"newest rows lost":                 {found: except(9, 10), losses: []time.Time{at(101)}},
		"too many rows lost":               {found: except(4, 5, 6, 7, 8, 9, 10), losses: []time.Time{at(101)}, want: "older than 1m0s"},
		"row in the middle lost":           {found: except(8), losses: []time.Time{at(101)}, want: "in the middle"},
		"rows after the restore stay":      {found: except(4, 5), losses: []time.Time{at(55)}},
		"row lost after the restore":       {found: except(4, 5, 8), losses: []time.Time{at(55)}, want: "without a volume loss"},
		"two losses":                       {found: except(4, 5, 9, 10), losses: []time.Time{at(55), at(101)}},
		"middle row lost before the first": {found: except(4, 9, 10), losses: []time.Time{at(55), at(101)}, want: "in the middle"},
	} {
		var started, confirmed []time.Time
		for n := 1; n <= 10; n++ {
			started = append(started, at(n*10-1))
			confirmed = append(confirmed, at(n*10))
			if n == c.unconfirmed {
				confirmed[n-1] = time.Time{}
			}
		}
		got := strings.Join(compare(started, confirmed, c.losses, c.found), "\n")
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}
