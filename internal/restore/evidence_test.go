package restore

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func newestPlan() Plan {
	return Plan{Kind: Newest, Attempt: idA, Source: shop, Own: shop, Backup: "20261224-122000F", BackupTimeline: 1, Timeline: 1, Highest: 1,
		SystemID: 7, SegmentSize: mb, First: name(1, 20), End: name(1, 60)}
}

func momentPlan() Plan {
	p := newestPlan()
	p.Kind, p.Target, p.End = Moment, at(30), ""
	return p
}

// proof is what a good replay of a plan gives.
func proof(p Plan) Evidence {
	e := Evidence{SystemID: p.SystemID, Promoted: true, Timeline: p.Highest + 1, TargetTimeline: "current", Complete: true,
		LastFile: p.End, ReadAll: true, Subscriptions: new(0), CleanStop: true}
	if p.Timeline != p.BackupTimeline {
		e.TargetTimeline = "2"
	}
	if !p.Target.IsZero() {
		e.TargetTime, e.StoppedBefore, e.LastCommit = p.Target, p.Target.Add(time.Second), p.Target.Add(-time.Second)
		e.LastFile = name(1, 31)
	}
	return e
}

func TestEvidence(t *testing.T) {
	copied := momentPlan()
	copied.Kind, copied.Source = Copy, stage
	followed := newestPlan()
	followed.Timeline, followed.Highest, followed.End = 2, 2, name(2, 60)

	for title, c := range map[string]struct {
		plan   Plan
		change func(*Evidence)
		reason Reason
	}{
		"newest":           {newestPlan(), func(e *Evidence) {}, ""},
		"moment":           {momentPlan(), func(e *Evidence) {}, ""},
		"copy":             {copied, func(e *Evidence) {}, ""},
		"other timeline":   {followed, func(e *Evidence) {}, ""},
		"no evidence":      {newestPlan(), func(e *Evidence) { *e = Evidence{} }, ReasonEvidence},
		"other database":   {newestPlan(), func(e *Evidence) { e.SystemID = 8 }, ReasonEvidence},
		"still in replay":  {newestPlan(), func(e *Evidence) { e.Promoted = false }, ReasonEvidence},
		"not complete":     {newestPlan(), func(e *Evidence) { e.Complete = false }, ReasonEvidence},
		"no clean stop":    {newestPlan(), func(e *Evidence) { e.CleanStop = false }, ReasonEvidence},
		"old timeline":     {newestPlan(), func(e *Evidence) { e.Timeline = 1 }, ReasonEvidence},
		"used timeline":    {followed, func(e *Evidence) { e.Timeline = 2 }, ReasonEvidence},
		"wrong path":       {followed, func(e *Evidence) { e.TargetTimeline = "current" }, ReasonEvidence},
		"newest path":      {newestPlan(), func(e *Evidence) { e.TargetTimeline = "latest" }, ReasonEvidence},
		"path as a number": {newestPlan(), func(e *Evidence) { e.TargetTimeline = "1" }, ""},

		// Postgres also ends well if a file in the middle is damaged.
		"stopped early":         {newestPlan(), func(e *Evidence) { e.LastFile = name(1, 59) }, ReasonEvidence},
		"damaged last file":     {newestPlan(), func(e *Evidence) { e.ReadAll = false }, ReasonEvidence},
		"moment, damage later":  {momentPlan(), func(e *Evidence) { e.ReadAll = false }, ""},
		"no file":               {newestPlan(), func(e *Evidence) { e.LastFile = "" }, ReasonEvidence},
		"new file came":         {newestPlan(), func(e *Evidence) { e.LastFile = name(1, 61) }, ""},
		"file of old path":      {followed, func(e *Evidence) { e.LastFile = name(1, 70) }, ReasonEvidence},
		"newest, has target":    {newestPlan(), func(e *Evidence) { e.TargetTime = at(30) }, ReasonEvidence},
		"newest, stopped":       {newestPlan(), func(e *Evidence) { e.StoppedBefore = at(30) }, ReasonEvidence},
		"moment, no target":     {momentPlan(), func(e *Evidence) { e.TargetTime = time.Time{} }, ReasonEvidence},
		"moment, other target":  {momentPlan(), func(e *Evidence) { e.TargetTime = at(31) }, ReasonEvidence},
		"moment, not reached":   {momentPlan(), func(e *Evidence) { e.StoppedBefore = time.Time{} }, ReasonEvidence},
		"moment, stopped early": {momentPlan(), func(e *Evidence) { e.StoppedBefore = at(29) }, ReasonEvidence},
		"moment, stopped at it": {momentPlan(), func(e *Evidence) { e.StoppedBefore = at(30) }, ReasonEvidence},
		"moment, too far":       {momentPlan(), func(e *Evidence) { e.LastCommit = at(30).Add(1000) }, ReasonEvidence},
		"moment, no commit":     {momentPlan(), func(e *Evidence) { e.LastCommit = time.Time{} }, ""},

		"copy with subscription": {copied, func(e *Evidence) { e.Subscriptions = new(1) }, ReasonReplication},
		"copy, nobody looked":    {copied, func(e *Evidence) { e.Subscriptions = nil }, ReasonEvidence},
		"own with subscription":  {momentPlan(), func(e *Evidence) { e.Subscriptions = new(1) }, ""},
		"own, nobody looked":     {momentPlan(), func(e *Evidence) { e.Subscriptions = nil }, ReasonEvidence},
	} {
		e := proof(c.plan)
		c.change(&e)
		if err := c.plan.judge(e); reasonOf(err) != c.reason {
			t.Errorf("%s: %v, want %q", title, err, c.reason)
		}
	}
}

// restored are the files after the backup tool, and replayed after Postgres.
var (
	restored = []string{"PG_VERSION", "global/pg_control", "backup_label", "recovery.signal", "pg_tblspc/", "pg_wal/archive_status/"}
	replayed = []string{"PG_VERSION", "global/pg_control", "backup_label.old", "pg_tblspc/", "pg_wal/00000002.history", "pg_wal/archive_status/00000002.history.ready"}
)

// database writes a folder, with "19" as its version.
func database(t *testing.T, folder string, names []string) {
	t.Helper()
	put(t, folder, names...)
	if slices.Contains(names, "PG_VERSION") {
		if err := os.WriteFile(filepath.Join(folder, "PG_VERSION"), []byte("19\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFiles(t *testing.T) {
	remove := func(list []string, name string) []string {
		return slices.DeleteFunc(slices.Clone(list), func(n string) bool { return n == name })
	}
	add := func(list []string, name string) []string { return append(slices.Clone(list), name) }
	check := func(names []string, look func(string) error) error {
		folder := t.TempDir()
		database(t, folder, names)
		return look(folder)
	}
	after := func(folder string) error { return checkRestored(folder, "19") }
	end := func(folder string) error { return checkReplayed(folder, "19", 2) }

	for title, c := range map[string]struct {
		files []string
		look  func(string) error
		good  bool
	}{
		"restored":                 {restored, after, true},
		"restored, nothing":        {nil, after, false},
		"restored, no version":     {remove(restored, "PG_VERSION"), after, false},
		"restored, no control":     {remove(restored, "global/pg_control"), after, false},
		"restored, no label":       {remove(restored, "backup_label"), after, false},
		"restored, no replay":      {remove(restored, "recovery.signal"), after, false},
		"restored, as standby":     {add(restored, "standby.signal"), after, false},
		"restored, tablespace":     {add(restored, "pg_tblspc/16400/"), after, false},
		"restored, no WAL folder":  {remove(restored, "pg_wal/archive_status/"), after, false},
		"restored, tablespace map": {add(restored, "tablespace_map"), after, false},
		"replayed":                 {replayed, end, true},
		"replayed, other version":  {replayed, func(f string) error { return checkReplayed(f, "20", 2) }, false},
		"replayed, other timeline": {replayed, func(f string) error { return checkReplayed(f, "19", 3) }, false},
		"replayed, not started":    {restored, end, false},
		"replayed, label":          {add(replayed, "backup_label"), end, false},
		"replayed, signal":         {add(replayed, "recovery.signal"), end, false},
		"replayed, standby":        {add(replayed, "standby.signal"), end, false},
		"replayed, still runs":     {add(replayed, "postmaster.pid"), end, false},
		// A replay can create a tablespace too.
		"replayed, tablespace": {add(replayed, "pg_tblspc/16400"), end, false},
		"replayed, no history": {remove(replayed, "pg_wal/00000002.history"), end, false},
		// Without this mark, the archive never gets the history of the timeline.
		"replayed, history does not wait": {remove(replayed, "pg_wal/archive_status/00000002.history.ready"), end, false},
	} {
		if err := check(c.files, c.look); (err == nil) != c.good {
			t.Errorf("%s: %v", title, err)
		}
	}
}

// TestRestoredLink has pg_wal as a link that leads out of the folder.
func TestRestoredLink(t *testing.T) {
	folder, wal := t.TempDir(), t.TempDir()
	database(t, folder, restored)
	if err := errors.Join(os.RemoveAll(filepath.Join(folder, walFolder)), os.Symlink(wal, filepath.Join(folder, walFolder))); err != nil {
		t.Fatal(err)
	}
	if err := checkRestored(folder, "19"); reasonOf(err) != ReasonTool {
		t.Errorf("%v", err)
	}
}

const line = "2026-12-24 15:02:00.450 UTC [39] LOG:  "

func TestReplayLog(t *testing.T) {
	recorded, err := os.ReadFile("../../test/scale/testdata/restore.log")
	if err != nil {
		t.Skip("the recorded log of a real replay is not there: ", err)
	}
	var l ReplayLog
	l.Write(recorded)
	if e := l.Evidence(); !e.Complete || e.LastFile != name(1, 9) || !e.ReadAll || !e.StoppedBefore.IsZero() {
		t.Errorf("recorded log: %+v", e)
	}
}

func TestReplayLogParts(t *testing.T) {
	var seen []string
	l := ReplayLog{OnFile: func(name string) { seen = append(seen, name) }}
	text := line + `restored log file "00000002.history" from archive` + "\n" +
		line + `restored log file "` + name(1, 31) + `" from archive` + "\n" +
		line + `restored log file "` + name(1, 30) + `" from archive` + "\n" +
		line + "recovery stopping before commit of transaction 743, time 2026-12-24 12:30:00.123456+00\n" +
		line + "archive recovery complete\n"
	// The log arrives in parts of any size.
	for _, b := range []byte(text) {
		if n, err := l.Write([]byte{b}); n != 1 || err != nil {
			t.Fatal(n, err)
		}
	}
	e := l.Evidence()
	if want := at(30).Add(123456 * time.Microsecond); !e.Complete || e.LastFile != name(1, 31) || !e.StoppedBefore.Equal(want) {
		t.Errorf("%+v", e)
	}
	if !slices.Equal(seen, []string{name(1, 31), name(1, 30)}) {
		t.Errorf("%v", seen)
	}

	for title, text := range map[string]string{
		"stop after":       line + "recovery stopping after commit of transaction 743, time 2026-12-24 12:30:00+00\n",
		"wrong time":       line + "recovery stopping before commit of transaction 743, time yesterday\n",
		"not a log line":   "archive recovery complete\n",
		"text in a detail": line + "x\n\tarchive recovery complete\n" + strings.Replace(line, "LOG", "DETAIL", 1) + "archive recovery complete\n",
		"end is missing":   line + "archive recovery complete",
		"very long line":   line + strings.Repeat("x", 1<<20) + "\n",
	} {
		var l ReplayLog
		l.Write([]byte(text))
		if e := l.Evidence(); e != (Evidence{}) {
			t.Errorf("%s: %+v", title, e)
		}
		if cap(l.rest) > 2*maxLine {
			t.Errorf("%s: the log keeps %d bytes", title, cap(l.rest))
		}
		l.Write([]byte("\n" + line + "archive recovery complete\n"))
		if title != "end is missing" && !l.Evidence().Complete {
			t.Errorf("%s: the next line is lost", title)
		}
	}
}
