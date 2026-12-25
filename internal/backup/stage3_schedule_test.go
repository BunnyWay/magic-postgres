package backup

import (
	"testing"
	"time"
)

var now = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

// past makes a backup that started some time ago. "bad" has damaged data.
func past(label string, age time.Duration, bad bool) Backup {
	b := Backup{Label: label, Start: now.Add(-age), Stop: now.Add(-age + time.Hour)}
	if bad {
		b.Problem = damagedData
	}
	return b
}

const (
	f1, f2 = "20261201-000000F", "20261208-000000F"
	i1, i2 = f1 + "_20261202-000000I", f2 + "_20261209-000000I"
)

func TestNext(t *testing.T) {
	lost := past(f2, time.Hour, false)
	lost.Problem = "data files are missing"
	usable := func(b ...Backup) Repository { return Repository{State: Usable, Backups: b} }
	for name, c := range map[string]struct {
		in  Facts
		job Job
		at  time.Duration // From now. Only for Wait.
	}{
		"first backup":                        {Facts{Repository: Repository{State: Empty}}, Full, 0},
		"nothing is complete":                 {Facts{Repository: Repository{State: Incomplete}}, Full, 0},
		"full, a few hours old":               {Facts{Repository: usable(past(f1, 5*time.Hour, false))}, Wait, 19 * time.Hour},
		"full, one day old":                   {Facts{Repository: usable(past(f1, day, false))}, Incremental, 0},
		"small one of today":                  {Facts{Repository: usable(past(f1, 3*day, false), past(i1, 2*time.Hour, false))}, Wait, 22 * time.Hour},
		"small one is old":                    {Facts{Repository: usable(past(f1, 3*day, false), past(i1, 2*day, false))}, Incremental, 0},
		"full is a week old":                  {Facts{Repository: usable(past(f1, 7*day, false), past(i1, day, false))}, Full, 0},
		"week ends before the next small one": {Facts{Repository: usable(past(f1, 7*day-time.Hour, false), past(i1, time.Hour, false))}, Wait, time.Hour},
		"missed for a month":                  {Facts{Repository: usable(past(f1, 30*day, false))}, Full, 0},
		"new full counts":                     {Facts{Repository: usable(past(f1, 9*day, false), past(f2, 2*day, false), past(i2, time.Hour, false))}, Wait, 23 * time.Hour},
		"after a gap":                         {Facts{Repository: usable(past(f1, time.Hour, false)), NeedsFull: true}, Full, 0},

		// A small backup on a damaged one is also damaged.
		"newest is damaged": {Facts{Repository: usable(past(f1, 3*day, false), past(i1, time.Hour, true))}, Full, 0},
		"no full is good":   {Facts{Repository: Repository{State: Incomplete, Backups: []Backup{past(f1, 2*day, true)}}}, Full, 0},
		// Damaged data gives a damaged backup each time. Do not copy without end.
		"new full is damaged":    {Facts{Repository: usable(past(f1, 8*day, false), past(f2, time.Hour, true))}, Wait, 23 * time.Hour},
		"new full, damaged, gap": {Facts{Repository: usable(past(f1, 8*day, false), past(f2, time.Hour, true)), NeedsFull: true}, Wait, 23 * time.Hour},

		// Files that S3 lost do not come back, and a new copy has them.
		"new full lost its files": {Facts{Repository: usable(past(f1, 8*day, false), lost)}, Full, 0},

		"unknown":     {Facts{NeedsFull: true}, Wait, -1},
		"foreign":     {Facts{Repository: Repository{State: Foreign}, NeedsFull: true}, Wait, -1},
		"other major": {Facts{Repository: Repository{State: OtherMajor}, NeedsFull: true}, Wait, -1},
		// The tool refuses a backup that is older than the newest one.
		"clock went back": {Facts{Repository: usable(past(f1, -2*time.Hour, false)), NeedsFull: true}, Wait, 2 * time.Hour},

		"just failed":          {Facts{Repository: Repository{State: Empty}, Failures: 1, LastFailure: now.Add(-20 * time.Second)}, Wait, 40 * time.Second},
		"failed, time is over": {Facts{Repository: Repository{State: Empty}, Failures: 1, LastFailure: now.Add(-time.Minute)}, Full, 0},
		"failed often":         {Facts{Repository: Repository{State: Empty}, Failures: 1000, LastFailure: now}, Wait, time.Hour},
		"failed in the future": {Facts{Repository: Repository{State: Empty}, Failures: 1, LastFailure: now.Add(day)}, Full, 0},
	} {
		c.in.Now = now
		got := Next(c.in)
		if got.Job != c.job || got.Reason == "" {
			t.Errorf("%s: %+v, want %v", name, got, c.job)
			continue
		}
		want := now.Add(c.at)
		if c.at < 0 {
			want = time.Time{}
		}
		if !got.At.Equal(want) {
			t.Errorf("%s: at %v, want %v", name, got.At, want)
		}
	}
}
