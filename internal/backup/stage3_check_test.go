package backup

import "testing"

func TestNextCheck(t *testing.T) {
	const gb = int64(1) << 30
	for name, c := range map[string]struct {
		in   Checks
		want Check
	}{
		"never checked":             {Checks{}, CheckList},
		"checked today":             {Checks{LastList: now.Add(-day / 2)}, CheckNone},
		"checked yesterday":         {Checks{LastList: now.Add(-day)}, CheckList},
		"time is in the future":     {Checks{LastList: now.Add(day)}, CheckList},
		"never read, not asked for": {Checks{LastList: now, Stored: 1}, CheckNone},
		"asked for, no limit":       {Checks{LastList: now, Stored: 1, ReadEvery: 30 * day}, CheckNone},
		"asked for, size not known": {Checks{LastList: now, ReadEvery: 30 * day, ReadLimit: gb}, CheckNone},
		"asked for, too large":      {Checks{LastList: now, Stored: gb + 1, ReadEvery: 30 * day, ReadLimit: gb}, CheckNone},
		"asked for, small":          {Checks{LastList: now, Stored: gb, ReadEvery: 30 * day, ReadLimit: gb}, CheckRead},
		"asked for, done":           {Checks{LastList: now, LastRead: now.Add(-day), Stored: gb, ReadEvery: 30 * day, ReadLimit: gb}, CheckNone},
		"the list comes first":      {Checks{Stored: gb, ReadEvery: 30 * day, ReadLimit: gb}, CheckList},
	} {
		c.in.Now = now
		if got := NextCheck(c.in); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
