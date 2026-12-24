package restore

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const mb = 1 << 20

// at is a moment, some minutes after noon.
func at(minutes float64) time.Time { return noon.Add(time.Duration(minutes * float64(time.Minute))) }

func name(timeline uint32, n uint64) string { return segmentAt(timeline, n, mb).String() }

// files are the change files from..to. File n arrives n minutes after noon.
func files(timeline uint32, from, to uint64) (list []File) {
	for n := from; n <= to; n++ {
		list = append(list, File{Name: name(timeline, n), At: at(float64(n))})
	}
	return list
}

// saved is a backup in the change file n.
func saved(label string, timeline uint32, n uint64) Backup {
	return Backup{Label: label, First: name(timeline, n), Last: name(timeline, n),
		StartLSN: LSN(n*mb + 0x28), StopLSN: LSN(n*mb + 0x128), Stop: at(float64(n)), Good: true}
}

func history(timeline uint32, minutes float64, lines string) History {
	return History{Name: fmt.Sprintf("%08X.history", timeline), Content: []byte(lines), At: at(minutes)}
}

// simple has one timeline, with the change files 1 to 60 and two backups.
func simple() Archive {
	return Archive{State: Usable, SystemID: 7, Major: "19", Files: files(1, 1, 60),
		Backups: []Backup{saved("20261224-120200F", 1, 2), saved("20261224-122000F", 1, 20)}}
}

// returned is a database that went back to minute 30 at minute 60. Its first
// timeline has changes until minute 50 that do not count now.
func returned() Archive {
	a := simple()
	a.Files = append(files(1, 1, 50), files(2, 30, 90)...)
	for i := range a.Files {
		if s, _ := parseSegment(a.Files[i].Name); s.timeline == 2 {
			// The new timeline begins with the number 30, but at minute 60.
			a.Files[i].At = at(60 + float64(s.low-30))
		}
	}
	a.Backups = append(a.Backups, saved("20261224-124000F", 1, 40))
	b := saved("20261224-131000F", 2, 40)
	b.Stop = at(70)
	a.Backups = append(a.Backups, b)
	a.Histories = []History{history(2, 60, "1\t0/01E80000\tbefore 2026-12-24 12:30:00+00\n")}
	return a
}

func without(list []File, names ...string) []File {
	return slices.DeleteFunc(slices.Clone(list), func(f File) bool { return slices.Contains(names, f.Name) })
}

func TestSegment(t *testing.T) {
	s, err := parseSegment("0000000200000001000000FF")
	if n, ok := s.number(mb); err != nil || s.timeline != 2 || !ok || n != 4096+255 || segmentAt(2, n, mb) != s {
		t.Errorf("%+v %d %v", s, n, err)
	}
	if _, ok := (segment{1, 0, 256}).number(16 * mb); ok {
		t.Error("a change file of 16 MB cannot have this name")
	}
	for _, wrong := range []string{"", "000000000000000000000001", "00000001000000000000000g", "00000001000000000000000A.partial"} {
		if _, err := parseSegment(wrong); err == nil {
			t.Errorf("%q: no error", wrong)
		}
	}
	for text, want := range map[string]LSN{"0/00900028": 0x900028, "1/0": 1 << 32, "A/FF": 10<<32 | 255} {
		if got, err := ParseLSN(text); err != nil || got != want {
			t.Errorf("%s: %x %v", text, got, err)
		}
	}
	for _, wrong := range []string{"", "1", "/", "1/", "1/123456789", "x/1", "1/2/3", " 1/2"} {
		if _, err := ParseLSN(wrong); err == nil {
			t.Errorf("%q: no error", wrong)
		}
	}
}

// TestSegmentSize uses the positions that the real tool gave, see
// internal/backup/testdata/backups-info.json.
func TestSegmentSize(t *testing.T) {
	real := Backup{First: "00000001000000000000000A", Last: "00000001000000000000000B", StartLSN: 0xA00028, StopLSN: 0xB00050, Good: true}
	large := Backup{First: "000000010000000200000003", Last: "000000010000000200000003", StartLSN: 2<<32 | 0x3000028, StopLSN: 2<<32 | 0x3000128, Good: true}
	border := real
	border.StopLSN = 0xC00000
	unclear := Backup{First: "000000010000000100000000", Last: "000000010000000100000000", StartLSN: 1<<32 | 0x28, StopLSN: 1<<32 | 0x128, Good: true}
	wrong := real
	wrong.StartLSN = 0xC00028
	for name, c := range map[string]struct {
		backups []Backup
		size    uint64
	}{
		"1 MB": {[]Backup{real}, mb}, "16 MB": {[]Backup{large}, 16 * mb}, "at the border": {[]Backup{border}, mb},
		"unclear": {[]Backup{unclear}, 0}, "a second one helps": {[]Backup{unclear, real}, mb},
		"different": {[]Backup{real, large}, 0}, "wrong": {[]Backup{wrong}, 0}, "nothing": {nil, 0},
	} {
		if got := segmentSize(c.backups); got != c.size {
			t.Errorf("%s: %d, want %d", name, got, c.size)
		}
	}
}

func TestNewest(t *testing.T) {
	gap := simple()
	gap.Files = without(gap.Files, name(1, 40))
	tail := simple()
	tail.Files = without(tail.Files, name(1, 59))
	tail.Files[len(tail.Files)-1].At = at(58.5)
	noTimes := simple()
	noTimes.Files = without(noTimes.Files, name(1, 59))
	noTimes.Files[len(noTimes.Files)-1].At = time.Time{}
	lastDouble := simple()
	lastDouble.Files = append(lastDouble.Files, File{Name: name(1, 60), At: at(60)})
	lastEmpty := simple()
	lastEmpty.Files[59].Empty = true
	later := simple()
	later.Files = files(1, 1, 30)
	later.Backups = append(later.Backups, saved("20261224-124000F", 1, 40))
	later.Backups[2].Good = false
	double := simple()
	double.Files = append(double.Files, File{Name: name(1, 40), At: at(40)})
	old := simple()
	old.Files = without(old.Files, name(1, 10))
	damaged := simple()
	damaged.Backups[1].Good = false
	noFiles := simple()
	noFiles.Files = without(noFiles.Files, name(1, 20))
	noStart := returned()
	noStart.Files = without(noStart.Files, name(2, 30))
	noStart.Backups = noStart.Backups[:2]
	lateOnly := returned()
	lateOnly.Backups = lateOnly.Backups[2:3]
	noHistory := returned()
	noHistory.Histories = nil
	inOld := returned()
	inOld.Files = without(inOld.Files, name(1, 25))
	inOld.Backups = inOld.Backups[:1]

	// All files arrived together, for example after a move to a new zone.
	moved := returned()
	moved.Files = without(moved.Files, name(1, 25))
	moved.Backups = moved.Backups[:1]
	for i := range moved.Files {
		moved.Files[i].At = noon
	}
	mixed := simple()
	slices.Reverse(mixed.Backups)
	// The backup itself needs the file that is missing at the end.
	long := simple()
	long.Files = without(files(1, 1, 22), name(1, 21))
	long.Backups[1].Last, long.Backups[1].StopLSN = name(1, 22), 22*mb+0x128
	// A backup that says that it is older than its timeline.
	early := returned()
	early.Backups = []Backup{saved("20261224-131000F", 2, 20)}

	for title, c := range map[string]struct {
		in     Archive
		backup string
		end    string
		reason Reason
	}{
		"simple":                    {simple(), "20261224-122000F", name(1, 60), ""},
		"after a return":            {returned(), "20261224-131000F", name(2, 90), ""},
		"changes missing":           {gap, "", "", ReasonGap},
		"two files with one name":   {double, "", "", ReasonGap},
		"missing before the backup": {old, "20261224-122000F", name(1, 60), ""},
		// Four uploads run in parallel, so a lost volume can leave this state. The
		// file that is missing can have commits that a client saw.
		"last uploads":           {tail, "", "", ReasonGap},
		"last uploads, no times": {noTimes, "", "", ReasonGap},
		"last file two times":    {lastDouble, "", "", ReasonGap},
		"last file is empty":     {lastEmpty, "", "", ReasonGap},
		// The files of the newest backup are gone, but its name proves changes.
		"backup after the end":   {later, "", "", ReasonGap},
		"newest backup damaged":  {damaged, "20261224-120200F", name(1, 60), ""},
		"backup without changes": {noFiles, "", "", ReasonGap},
		// Postgres then reads the old timeline, and the return is undone.
		"new timeline did not arrive": {noStart, "", "", ReasonTimeline},
		"backup on the wrong side":    {lateOnly, "", "", ReasonTimeline},
		"missing before it, no order": {moved, "", "", ReasonGap},
		"backups in any order":        {mixed, "20261224-122000F", name(1, 60), ""},
		"backup is not complete":      {long, "", "", ReasonGap},
		"backup before its timeline":  {early, "", "", ReasonTimeline},
		"no history file":             {noHistory, "", "", ReasonTimeline},
		"missing before the return":   {inOld, "", "", ReasonGap},
	} {
		p, err := choose(c.in, "19", time.Time{}, at(200))
		if p.Backup != c.backup || p.End != c.end || reasonOf(err) != c.reason {
			t.Errorf("%s: %+v %v", title, p, err)
		}
	}
	p, err := choose(returned(), "19", time.Time{}, at(200))
	if err != nil || p.Timeline != 2 || p.Highest != 2 || p.SystemID != 7 || p.SegmentSize != mb || !p.Target.IsZero() || p.First != name(2, 40) {
		t.Errorf("%+v %v", p, err)
	}
}

func TestMoment(t *testing.T) {
	gap := simple()
	gap.Files = without(gap.Files, name(1, 40))
	noTime := returned()
	noTime.Histories[0].At = time.Time{}
	// The gap is on the way to the timeline, and one time is not known.
	early := returned()
	early.Files = without(early.Files, name(1, 25))
	early.Files[23].At = time.Time{}
	early.Backups = early.Backups[:1]
	// A change file of a timeline that nobody described.
	stranger := returned()
	stranger.Files = append(stranger.Files, File{Name: name(3, 95), At: at(150)})
	// A third timeline that began at minute 100 from the end of the second one.
	third := returned()
	third.Files = append(third.Files, files(3, 90, 95)...)
	third.Histories = append(third.Histories, history(3, 100, "1\t0/01E80000\tx\n2\t0/05A80000\tx\n"))

	disorder := third
	disorder.Histories = slices.Clone(third.Histories)
	disorder.Histories[1].At = at(58)

	for title, c := range map[string]struct {
		in       Archive
		target   float64
		backup   string
		timeline uint32
		reason   Reason
	}{
		"simple":                 {simple(), 30, "20261224-122000F", 1, ""},
		"before the last backup": {simple(), 19, "20261224-120200F", 1, ""},
		"at the end of a backup": {simple(), 20, "20261224-120200F", 1, ""},
		"too old":                {simple(), 1, "", 0, ReasonTooOld},
		"too new":                {simple(), 70, "", 0, ReasonTooNew},
		"near the end":           {simple(), 60.5, "20261224-122000F", 1, ""},
		"in a gap":               {gap, 45, "", 0, ReasonGap},
		"before a gap":           {gap, 38, "20261224-122000F", 1, ""},
		// The state of minute 45 is on the timeline that the return left.
		"left timeline":            {returned(), 45, "20261224-124000F", 1, ""},
		"after the return":         {returned(), 80, "20261224-131000F", 2, ""},
		"after it, before backup":  {returned(), 65, "20261224-122000F", 2, ""},
		"during the restore":       {returned(), 55, "", 0, ReasonTooNew},
		"near the new timeline":    {returned(), 59.5, "", 0, ReasonUnclear},
		"just after":               {returned(), 60.5, "", 0, ReasonUnclear},
		"time of return not known": {noTime, 45, "", 0, ReasonTimeline},
		"gap before the timeline":  {early, 80, "", 0, ReasonGap},
		"unknown timeline":         {stranger, 45, "", 0, ReasonTimeline},
		"timelines in disorder":    {disorder, 80, "", 0, ReasonTimeline},
		"second of three":          {third, 85, "20261224-131000F", 2, ""},
	} {
		p, err := choose(c.in, "19", at(c.target), at(200))
		if p.Backup != c.backup || p.Timeline != c.timeline || reasonOf(err) != c.reason {
			t.Errorf("%s: %+v %v", title, p, err)
		}
		if err == nil && (!p.Target.Equal(at(c.target)) || p.End != "") {
			t.Errorf("%s: %+v", title, p)
		}
	}
	if p, err := choose(third, "19", at(85), at(200)); err != nil || p.Highest != 3 {
		t.Errorf("the highest timeline is %d, %v", p.Highest, err)
	}
	if p, err := choose(simple(), "19", at(30).Add(1500), at(200)); err != nil || !p.Target.Equal(at(30).Add(1000)) {
		t.Errorf("Postgres has microseconds, but the target is %v, %v", p.Target, err)
	}
}

func TestChooseRefuses(t *testing.T) {
	change := func(do func(*Archive)) Archive { a := returned(); do(&a); return a }
	third := func(lines string) Archive {
		return change(func(a *Archive) {
			a.Histories = append(a.Histories, history(3, 100, lines))
			a.Files = append(a.Files, files(3, 90, 95)...)
		})
	}
	for title, c := range map[string]struct {
		in     Archive
		reason Reason
	}{
		"nothing known":     {Archive{}, ReasonUnreadable},
		"new state":         {change(func(a *Archive) { a.State = 99 }), ReasonUnreadable},
		"empty":             {Archive{State: Empty}, ReasonNoBackup},
		"unclear":           {change(func(a *Archive) { a.State = Unclear }), ReasonDamaged},
		"no good backup":    {change(func(a *Archive) { a.Backups = nil }), ReasonDamaged},
		"no system":         {change(func(a *Archive) { a.SystemID = 0 }), ReasonIdentity},
		"other version":     {change(func(a *Archive) { a.Major = "18" }), ReasonVersion},
		"no version":        {change(func(a *Archive) { a.Major = "" }), ReasonVersion},
		"wrong file name":   {change(func(a *Archive) { a.Files[3].Name = "x" }), ReasonTimeline},
		"wrong history":     {change(func(a *Archive) { a.Histories[0].Content = []byte("text") }), ReasonTimeline},
		"empty history":     {change(func(a *Archive) { a.Histories[0].Content = nil }), ReasonTimeline},
		"wrong name":        {change(func(a *Archive) { a.Histories[0].Name = "2.history" }), ReasonTimeline},
		"history of 1":      {change(func(a *Archive) { a.Histories[0].Name = "00000001.history" }), ReasonTimeline},
		"parent is newer":   {change(func(a *Archive) { a.Histories[0].Content = []byte("2\t0/01E80000\tx\n") }), ReasonTimeline},
		"two histories":     {change(func(a *Archive) { a.Histories = append(a.Histories, a.Histories[0]) }), ReasonTimeline},
		"histories differ":  {third("1\t0/02000000\tx\n2\t0/05A80000\tx\n"), ReasonTimeline},
		"goes back":         {third("1\t0/01E80000\tx\n2\t0/01000000\tx\n"), ReasonTimeline},
		"wrong order":       {third("2\t0/05A80000\tx\n1\t0/06E80000\tx\n"), ReasonTimeline},
		"unknown file size": {change(func(a *Archive) { a.Backups[0].StartLSN = 0x7700028 }), ReasonDamaged},
	} {
		if p, err := choose(c.in, "19", time.Time{}, at(200)); reasonOf(err) != c.reason || p != (Plan{}) {
			t.Errorf("%s: %+v %v", title, p, err)
		}
	}
	// A comment and an empty line are correct in a history file.
	fine := change(func(a *Archive) { a.Histories[0].Content = []byte("# x\n\n1\t0/01E80000\tx") })
	if _, err := choose(fine, "19", time.Time{}, at(200)); err != nil {
		t.Error(err)
	}
}

// TestGapFacts has what the customer must know about a gap.
func TestGapFacts(t *testing.T) {
	change := func(a Archive, do func(*Archive)) Archive { do(&a); return a }
	for title, c := range map[string]struct {
		in     Archive
		target time.Time
		want   Gap
	}{
		"one file": {change(simple(), func(a *Archive) { a.Files = without(a.Files, name(1, 58)) }), time.Time{},
			Gap{name(1, 58), 2, name(1, 60), name(1, 57), at(57)}},
		// Only the first one matters, also if the later ones arrived before it.
		"two gaps": {change(simple(), func(a *Archive) { a.Files = without(a.Files, name(1, 30), name(1, 31), name(1, 50)) }), time.Time{},
			Gap{name(1, 30), 28, name(1, 60), name(1, 29), at(29)}},
		"last file is empty": {change(simple(), func(a *Archive) { a.Files[59].Empty = true }), time.Time{},
			Gap{name(1, 60), 1, name(1, 60), name(1, 59), at(59)}},
		"only a backup is later": {change(simple(), func(a *Archive) {
			a.Files = files(1, 1, 30)
			a.Backups = append(a.Backups, Backup{First: name(1, 40), Last: name(1, 41)})
		}), time.Time{}, Gap{name(1, 31), 0, "", name(1, 30), at(30)}},
		"in the backup": {change(simple(), func(a *Archive) { a.Files = without(a.Files, name(1, 20)) }), time.Time{},
			Gap{name(1, 20), 40, name(1, 60), "", time.Time{}}},
		"before the timeline": {change(returned(), func(a *Archive) {
			a.Files = without(a.Files, name(1, 25))
			a.Backups = a.Backups[:1]
		}), time.Time{}, Gap{name(1, 25), 61, name(2, 90), name(1, 24), at(24)}},
		"moment after it": {change(simple(), func(a *Archive) { a.Files = without(a.Files, name(1, 40)) }), at(45),
			Gap{name(1, 40), 20, name(1, 60), name(1, 39), at(39)}},
	} {
		p, err := choose(c.in, "19", c.target, at(200))
		var got *Problem
		if !errors.As(err, &got) || got.Reason != ReasonGap || got.Gap == nil || *got.Gap != c.want {
			t.Errorf("%s: %+v %v, want %+v", title, p, err, c.want)
			if got != nil && got.Gap != nil {
				t.Errorf("got %+v", *got.Gap)
			}
			continue
		}
		if !strings.Contains(err.Error(), c.want.Missing) {
			t.Errorf("%s: %v does not name the file", title, err)
		}
	}
	// The first file of a new timeline did not arrive, but its history did.
	a := returned()
	a.Files, a.Backups = files(1, 1, 50), a.Backups[:2]
	_, err := choose(a, "19", time.Time{}, at(200))
	var got *Problem
	if !errors.As(err, &got) || got.Reason != ReasonTimeline || got.Gap == nil || *got.Gap != (Gap{name(2, 30), 0, "", name(1, 29), at(29)}) {
		t.Errorf("%v %+v", err, got)
	}
	// A moment before the gap is possible, but the plan knows the gap.
	a = simple()
	a.Files = without(a.Files, name(1, 40))
	if p, err := choose(a, "19", at(38), at(200)); err != nil || p.Gap == nil || p.Gap.Missing != name(1, 40) {
		t.Errorf("%+v %v", p, err)
	}
	if p, err := choose(simple(), "19", at(38), at(200)); err != nil || p.Gap != nil {
		t.Errorf("%+v %v", p, err)
	}
}
