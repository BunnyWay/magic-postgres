package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// The history has a full backup each week and small ones between them:
//
//	F0 (+I0) at day 0, F1 (+I1, +J1) at day 7, F2 (+I2, +J2) at day 14
//
// Each backup is one file long, and the chain is complete.
var (
	day0 = time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
)

func labelAt(days int, full string) string {
	stamp := day0.AddDate(0, 0, days).Format("20060102-150405")
	if full == "" {
		return stamp + "F"
	}
	return full + "_" + stamp + "I"
}

var (
	week0 = labelAt(0, "")
	week1 = labelAt(7, "")
	week2 = labelAt(14, "")
)

func history() *repo {
	r := goodRepo()
	r.backups, r.files = nil, map[string]int64{"archive/main/archive.info": 5, "backup/main/backup.info": 5}
	add := func(label, kind, prior string, n int) {
		r.backups = append(r.backups, backupJSON(label, kind, prior, n, n))
		r.files["backup/main/"+label+"/backup.manifest"] = 9
		r.files["backup/main/"+label+"/bundle/1"] = 9
	}
	for i, full := range []string{week0, week1, week2} {
		add(full, "full", "", 10*i+2)
		prior := full
		for d := 2; d < 7; d += 2 {
			small := labelAt(7*i+d, full)
			add(small, "incr", prior, 10*i+2+d)
			prior = small
		}
	}
	for n := 2; n <= 40; n++ {
		r.files[wal(n)] = 1
	}
	return r
}

func fullChain(t *testing.T) *Journal {
	t.Helper()
	j := &Journal{SystemID: testSystemID, SegmentSize: mb}
	for n := uint64(1); n <= 40; n++ {
		if err := j.arrived(at(1, n), day0, day0); err != nil {
			t.Fatal(err)
		}
	}
	return j
}

func TestOldBackup(t *testing.T) {
	// Day 20 and a half, right after the last small backup.
	at20 := day0.AddDate(0, 0, 20).Add(12 * time.Hour)
	last := at(1, 40)
	for name, c := range map[string]struct {
		days   int
		now    time.Time
		repo   func(*repo)
		chain  func(*Journal)
		last   Segment
		want   string // the full backup to delete
		reason string // a part of the reason to keep everything
	}{
		"nothing is old":          {days: 14, now: at20},
		"the first week is old":   {days: 13, now: at20, want: week0},
		"two weeks are old":       {days: 6, now: at20, want: week0},
		"only the newest is old":  {days: 1, now: at20, want: week0}, // week1 stays, see below
		"base is at the limit":    {days: 13, now: day0.AddDate(0, 0, 20).Add(2 * time.Minute)},
		"base is under the limit": {days: 13, now: day0.AddDate(0, 0, 20).Add(time.Hour), want: week0},
		"zero days":               {days: 0, now: at20, reason: "days"},

		"clock is a year ahead":  {days: 14, now: at20.AddDate(1, 0, 0), reason: "clock"},
		"clock is behind":        {days: 13, now: day0.AddDate(0, 0, 19), reason: "clock"},
		"clock jumped, one more": {days: 14, now: at20.AddDate(1, 0, 0).Add(time.Hour), reason: "clock", repo: func(r *repo) { r.add("20271121-150000F", 40) }},

		"base lost a file":           {days: 13, now: at20, reason: "not good", repo: func(r *repo) { r.files["backup/main/"+week1+"/bundle/1"] = 8 }},
		"base lost its list":         {days: 13, now: at20, reason: "not good", repo: func(r *repo) { delete(r.files, "backup/main/"+week1+"/backup.manifest") }},
		"newest full lost a file":    {days: 13, now: at20, reason: "not good", repo: func(r *repo) { delete(r.files, "backup/main/"+week2+"/bundle/1") }},
		"small backup lost a file":   {days: 13, now: at20, reason: "not good", repo: func(r *repo) { delete(r.files, "backup/main/"+labelAt(11, week1)+"/bundle/1") }},
		"old backup lost a file":     {days: 13, now: at20, want: week0, repo: func(r *repo) { delete(r.files, "backup/main/"+week0+"/bundle/1") }},
		"change file of base":        {days: 13, now: at20, reason: "not good", repo: func(r *repo) { delete(r.files, wal(12)) }},
		"change file in the middle":  {days: 13, now: at20, reason: "change files", repo: func(r *repo) { delete(r.files, wal(17)) }},
		"newest change file":         {days: 13, now: at20, reason: "change files", repo: func(r *repo) { delete(r.files, wal(40)) }},
		"change file before base":    {days: 13, now: at20, want: week0, repo: func(r *repo) { delete(r.files, wal(5)) }},
		"change file without data":   {days: 13, now: at20, reason: "change files", repo: func(r *repo) { r.files[wal(17)] = 0 }},
		"unknown backup, new":        {days: 13, now: at20, reason: "not complete", repo: func(r *repo) { r.files["backup/main/"+labelAt(20, "")+"/bundle/1"] = 1 }},
		"rest of an old deletion":    {days: 13, now: at20, want: week0, repo: func(r *repo) { r.files["backup/main/20261025-030000F/bundle/1"] = 1 }},
		"only one full is left":      {days: 13, now: at20, repo: func(r *repo) { r.backups = r.backups[8:] }},
		"repository belongs to some": {days: 13, now: at20, reason: "repository", repo: func(r *repo) { r.db += `,{"id":2,"repo-key":1,"system-id":77,"version":"19"}` }},

		"gap after base":                {days: 13, now: at20, reason: "gap", chain: func(j *Journal) { j.gap(20, 21, GapDropped, day0) }},
		"closed gap after base":         {days: 13, now: at20, reason: "gap", chain: func(j *Journal) { j.gap(20, 21, GapDropped, day0); j.Gaps[0].Closed = week2 }},
		"gap before base":               {days: 13, now: at20, want: week0, chain: func(j *Journal) { j.gap(5, 6, GapDropped, day0); j.Gaps[0].Closed = week1 }},
		"journal began after base":      {days: 13, now: at20, reason: "record", chain: func(j *Journal) { j.First = at(1, 13) }},
		"journal is empty":              {days: 13, now: at20, reason: "record", chain: func(j *Journal) { *j = Journal{SystemID: testSystemID, SegmentSize: mb} }},
		"journal is behind":             {days: 13, now: at20, reason: "record", last: at(1, 21)},
		"base is from before a restore": {days: 13, now: at20, last: at(2, 40)},
		"damaged base before a restore": {days: 13, now: at20, reason: "not good", last: at(2, 40), repo: func(r *repo) { r.files["backup/main/"+week1+"/bundle/1"] = 8 }},
		"base is from a newer timeline": {days: 13, now: at20, reason: "timeline", repo: func(r *repo) { r.restored() }},
		"all backups that stay are new": {days: 13, now: at20, want: week0, last: at(2, 40), repo: func(r *repo) { r.restored() }, chain: func(j *Journal) {
			*j = Journal{SystemID: testSystemID, SegmentSize: mb, First: at(2, 11), Last: at(2, 40)}
		}},
	} {
		r, j := history(), fullChain(t)
		if c.repo != nil {
			c.repo(r)
		}
		if c.chain != nil {
			c.chain(j)
		}
		if c.last == (Segment{}) {
			c.last = last
			if j.Last == (Segment{}) {
				c.last = Segment{}
			}
		}
		got, reason := OldBackup(r.inspect(ours), j, c.last, c.days, c.now)
		if got.Full != c.want || (reason != "") != (c.reason != "") || !strings.Contains(reason, c.reason) {
			t.Errorf("%s: %q, %q, want %q, %q", name, got.Full, reason, c.want, c.reason)
		}
	}
}

// restored moves the second week and all after it to timeline 2.
func (r *repo) restored() {
	r.archive = strings.Replace(r.archive, `"max":"00000001`, `"max":"00000002`, 1)
	for i := range r.backups[4:] {
		r.backups[4+i] = strings.NewReplacer(`"start":"00000001`, `"start":"00000002`, `"stop":"00000001`, `"stop":"00000002`).Replace(r.backups[4+i])
	}
	for n := 11; n <= 40; n++ {
		delete(r.files, wal(n))
		r.files[strings.ReplaceAll(wal(n), "00000001000000", "00000002000000")] = 1
	}
}

func (r *repo) add(label string, n int) {
	r.backups = append(r.backups, backupJSON(label, "full", "", n, n))
	r.files["backup/main/"+label+"/backup.manifest"] = 9
	r.files["backup/main/"+label+"/bundle/1"] = 9
}

func TestOldBackupNamesEverything(t *testing.T) {
	r := history()
	r.files["backup/main/20261025-030000F/bundle/1"] = 1
	got, reason := OldBackup(r.inspect(ours), fullChain(t), at(1, 40), 1, day0.AddDate(0, 0, 20).Add(12*time.Hour))
	if reason != "" {
		t.Fatal(reason)
	}
	want := []string{week0, labelAt(2, week0), labelAt(4, week0), labelAt(6, week0)}
	if !slices.Equal(got.Labels, want) || !slices.Equal(got.Rest, []string{"20261025-030000F"}) || got.Next != week1 || got.NextFirst != at(1, 12) || got.Fulls != 2 {
		t.Errorf("%+v", got)
	}
	// Bunny S3 keeps empty folders, and the tool deletes them again each time.
	r.files["backup/main/20261018-030000F/"] = 0
	r.files["backup/main/20261018-030000F/bundle/"] = 0
	if got, reason := OldBackup(r.inspect(ours), fullChain(t), at(1, 40), 1, day0.AddDate(0, 0, 20).Add(12*time.Hour)); reason != "" || !slices.Equal(got.Rest, []string{"20261018-030000F", "20261025-030000F"}) {
		t.Errorf("%v, %s", got.Rest, reason)
	}
	// The backup tool shows the empty folders as paths. A folder with a file is not
	// emptied, and a backup in the list of the tool is not either.
	r.files["backup/main/20261018-030000F_20261020-030000I/pg_data/x"] = 0
	r.folders = []string{"backup/main", "backup/main/20261011-030000F", "backup/main/20261011-030000F_20261013-030000I",
		"backup/main/20261018-030000F_20261020-030000I", "backup/main/20261018-030000F_20261020-030000I/bundle", "backup/main/" + week0, "backup/main/" + week0 + "/pg_data"}
	delete(r.files, "backup/main/"+labelAt(2, week0)+"/backup.manifest")
	delete(r.files, "backup/main/"+labelAt(2, week0)+"/bundle/1")
	r.folders = append(r.folders, "backup/main/"+labelAt(2, week0))
	found := r.inspect(ours)
	if want := []string{"20261011-030000F", "20261011-030000F_20261013-030000I", "20261018-030000F"}; !slices.Equal(found.Emptied, want) {
		t.Errorf("emptied: %v, want %v", found.Emptied, want)
	}
	if want := []string{"20261018-030000F_20261020-030000I", "20261025-030000F"}; !slices.Equal(found.Abandoned, want) {
		t.Errorf("abandoned: %v, want %v", found.Abandoned, want)
	}
	// All other backups must stay, and the check needs their names.
	if len(got.Stay) != 8 || got.Stay[0] != week1 {
		t.Errorf("stay: %v", got.Stay)
	}
}

// dryRun is an answer of the real tool, version 2.60.2.
func dryRun(old Old) string {
	set := "set "
	if len(old.Labels) == 1 {
		set = ""
	}
	return fmt.Sprintf(`2027-01-19 17:12:38.651 P00   INFO: [DRY-RUN] expire command begin 2.60.2: --config=/run/x --dry-run
2027-01-19 17:12:38.659 P00   INFO: [DRY-RUN] repo1: expire adhoc backup %s%s
2027-01-19 17:12:38.660 P00   INFO: [DRY-RUN] repo1: remove expired backup %s
2027-01-19 17:12:38.661 P00 DETAIL: [DRY-RUN] repo1: 19-1 archive retention on backup %s, start = %s
2027-01-19 17:12:38.662 P00   INFO: [DRY-RUN] repo1: 19-1 remove archive, start = 000000010000000000000002, stop = 00000001000000000000000B
2027-01-19 17:12:38.662 P00 DETAIL: [DRY-RUN] statistics: {"http.client":{"total":1}}
2027-01-19 17:12:38.662 P00   INFO: [DRY-RUN] expire command end: completed successfully (13ms)
`, set, strings.Join(old.Labels, ", "), strings.Join(old.Labels, "\n2027-01-19 17:12:38.660 P00   INFO: [DRY-RUN] repo1: remove expired backup "), old.Next, old.NextFirst)
}

func TestDryRunMustMatch(t *testing.T) {
	old := Old{Full: week0, Labels: []string{week0, labelAt(2, week0)}, Rest: []string{"20261025-030000F"}, Next: week1, NextFirst: at(1, 12), Fulls: 2, Stay: []string{week1, week2}}
	text := dryRun(old)
	if !old.matches(Output{Stdout: []byte(text)}, true) {
		t.Fatal("the correct answer does not match")
	}
	extra := func(line string) string {
		return strings.Replace(text, "2027-01-19 17:12:38.661", "2027-01-19 17:12:38.660 P00   INFO: [DRY-RUN] "+line+"\n2027-01-19 17:12:38.661", 1)
	}
	if !old.matches(Output{Stdout: []byte(extra("repo1: remove expired backup 20261025-030000F"))}, true) {
		t.Error("the rest of an old deletion does not match")
	}
	for name, o := range map[string]Output{
		"empty":               {},
		"failed":              {Exit: 1, Stdout: []byte(text)},
		"warning":             {Stdout: []byte(text), Stderr: []byte("WARN: x")},
		"not a dry run":       {Stdout: []byte(strings.ReplaceAll(text, "[DRY-RUN] ", ""))},
		"one line is real":    {Stdout: []byte(strings.Replace(text, "[DRY-RUN] repo1: remove", "repo1: remove", 1))},
		"one more backup":     {Stdout: []byte(extra("repo1: remove expired backup " + week1))},
		"one more in the set": {Stdout: []byte(strings.Replace(text, "backup set "+week0, "backup set "+week1+", "+week0, 1))},
		"one backup less":     {Stdout: []byte(strings.Replace(text, "repo1: remove expired backup "+labelAt(2, week0), "x", 1))},
		"by time":             {Stdout: []byte(strings.Replace(text, "adhoc", "time-based", 1))},
		"different base":      {Stdout: []byte(strings.Replace(text, "on backup "+week1, "on backup "+week2, 1))},
		"later start":         {Stdout: []byte(strings.Replace(text, "start = 00000001000000000000000C", "start = 00000001000000000000000D", 1))},
		"archive at the base": {Stdout: []byte(strings.Replace(text, "stop = 00000001000000000000000B", "stop = 00000001000000000000000C", 1))},
		"unknown line":        {Stdout: []byte(extra("repo1: something new"))},
		"other repository":    {Stdout: []byte(extra("repo2: remove expired backup " + week0))},
		"no end":              {Stdout: []byte(strings.Replace(text, "completed successfully", "aborted", 1))},
		"archive stays":       {Stdout: []byte(strings.Replace(text, "19-1 archive retention on backup", "19-1 x", 1))},
	} {
		if old.matches(o, true) {
			t.Errorf("%s: matches", name)
		}
	}
}

// TestDryRunOfFolders has the lines of the real tool for complete folders of change
// files, and for older timelines.
func TestDryRunOfFolders(t *testing.T) {
	next, err := ParseSegment("000000030000000200000005")
	if err != nil {
		t.Fatal(err)
	}
	old := Old{Full: week0, Labels: []string{week0}, Next: week1, NextFirst: next, Fulls: 2}
	answer := func(lines ...string) Output {
		const known = "repo1: 19-1 remove archive, start = 000000010000000000000002, stop = 00000001000000000000000B"
		return Output{Stdout: []byte(strings.Replace(dryRun(old), known, strings.Join(lines, "\n2027-01-19 17:12:38.662 P00 DETAIL: [DRY-RUN] "), 1))}
	}
	const all = "repo1: 19-1 remove archive, start = 0000000100000000, stop = "
	for _, good := range [][]string{
		{"repo1: 19-1 remove archive path 0000000100000000", "repo1: 19-1 remove archive path 0000000300000001", all + "0000000300000001"},
		{"repo1: 19-1 remove archive path 0000000200000007", all + "000000030000000200000004"},
		{all + "000000030000000200000004", "repo1: 19-1 remove history file 00000002.history"},
	} {
		if !old.matches(answer(good...), true) {
			t.Errorf("%q does not match", good)
		}
	}
	for _, bad := range []string{
		"repo1: 19-1 remove archive path 0000000300000002", "repo1: 19-1 remove archive path 0000000400000000", "repo1: remove archive path 0000000100000000",
		all + "0000000300000002", all + "000000030000000200000005", all + "00000003000000", all + "0000000000000000",
		"repo1: 19-1 remove history file 00000003.history", "repo1: 19-1 remove history file 00000004.history",
	} {
		if old.matches(answer(bad), true) {
			t.Errorf("%q matches", bad)
		}
	}
}

// A full backup without incremental ones has its own form of the first line.
func TestDryRunOfOneBackup(t *testing.T) {
	rest := labelAt(2, week0)
	old := Old{Full: week0, Labels: []string{week0}, Rest: []string{rest}, Next: week1, NextFirst: at(1, 12), Fulls: 2, Stay: []string{week1, week2}}
	text := dryRun(old)
	line := "repo1: remove expired backup " + week0
	if !strings.Contains(text, "expire adhoc backup "+week0+"\n") || !old.matches(Output{Stdout: []byte(text)}, true) {
		t.Error("the correct answer does not match")
	}
	if !old.matches(Output{Stdout: []byte(strings.Replace(text, line, "repo1: remove expired backup "+rest+"\n2027-01-19 17:12:38.660 P00   INFO: [DRY-RUN] "+line, 1))}, true) {
		t.Error("the rest of an old deletion does not match")
	}
	for name, bad := range map[string]string{
		"set of one":      strings.Replace(text, "adhoc backup ", "adhoc backup set ", 1),
		"two without set": strings.Replace(text, "adhoc backup "+week0, "adhoc backup "+week0+", "+week1, 1),
		"different one":   strings.Replace(text, "adhoc backup "+week0, "adhoc backup "+week1, 1),
		"rest in the set": strings.Replace(text, "adhoc backup "+week0, "adhoc backup set "+week0+", "+rest, 1),
	} {
		if old.matches(Output{Stdout: []byte(bad)}, true) {
			t.Errorf("%s: matches", name)
		}
	}
}

func verifyText(status string, bad string, labels ...string) string {
	text := "stanza: main\nstatus: " + status + "\n  archiveId: 19-1, total WAL checked: 2, total valid WAL: 2\n    missing: 0, checksum invalid: 0, size invalid: 0, other: 0\n"
	for _, label := range labels {
		if label == bad {
			text += "  backup: " + label + ", status: invalid, total files checked: 9, total valid files: 8\n    missing: 1, checksum invalid: 0, size invalid: 0, other: 0\n"
			continue
		}
		text += "  backup: " + label + ", status: valid, total files checked: 9, total valid files: 9\n    missing: 0, checksum invalid: 0, size invalid: 0, other: 0\n"
	}
	return text
}

// gone is how the tool shows the empty folder of a deleted backup.
func gone(label string) string {
	return "  backup: " + label + ", status: manifest missing, total files checked: 0, total valid files: 0\n"
}

func TestVerifyNeedsProof(t *testing.T) {
	for name, c := range map[string]struct {
		text            string
		proves, damaged bool
	}{
		"good":                 {verifyText("ok", "", week0, week1), true, false},
		"other backup is bad":  {verifyText("error", week0, week0, week1), true, false},
		"backup is bad":        {verifyText("error", week1, week0, week1), false, true},
		"backup is not there":  {verifyText("ok", "", week0), false, false},
		"bad without a reason": {verifyText("error", "", week0, week1), false, false},
		"good with an error":   {verifyText("ok", week0, week0, week1), false, false},
		"empty":                {"", false, false},
		"not a label":          {"stanza: main\nstatus: error\n  backup set " + week1 + " is not valid\n", false, false},
		"change file is bad":   {strings.Replace(verifyText("error", "", week1), "valid WAL: 2\n    missing: 0, checksum invalid: 0", "valid WAL: 1\n    missing: 0, checksum invalid: 1", 1), false, true},
		"no change files":      {strings.Replace(verifyText("ok", "", week1), "total WAL checked: 2, total valid WAL: 2", "total WAL checked: 0, total valid WAL: 0", 1), false, true},
		"new line in new tool": {verifyText("ok", "", week1) + "  something: new\n    missing: 0, checksum invalid: 0, size invalid: 0, other: 0\n", false, false},
		"status is new":        {verifyText("fine", "", week1), false, false},
		// Bunny S3 keeps the empty folder of a deleted backup.
		"folder of a deleted one":  {verifyText("ok", "", week1) + gone(week0), true, false},
		"same, before the others":  {strings.Replace(verifyText("ok", "", week1), "  backup: ", gone(week0)+"  backup: ", 1), true, false},
		"same, other one is bad":   {verifyText("error", week2, week1, week2) + gone(week0), true, false},
		"same, error, no reason":   {verifyText("error", "", week1) + gone(week0), false, false},
		"same, for this backup":    {verifyText("ok", "", week2) + gone(week1), false, false},
		"list missing, with files": {verifyText("ok", "", week1) + strings.Replace(gone(week0), "checked: 0", "checked: 1", 1), false, false},
		"backup is in progress":    {strings.Replace(verifyText("ok", "", week1), "status: valid", "status: in-progress", 1), false, true},
	} {
		v := ParseVerify(Output{Stdout: []byte(c.text)})
		if v.proves(week1) != c.proves || v.Damaged(week1) != c.damaged {
			t.Errorf("%s: proves %v, damaged %v", name, v.proves(week1), v.Damaged(week1))
		}
	}
	warn := func(label string) Output {
		return Output{Stdout: []byte(verifyText("ok", "", week1) + gone(week0)), Stderr: []byte("WARN: backup '" + label + "' found in the repository but not in backup.info\n")}
	}
	if !ParseVerify(warn(week0)).proves(week1) {
		t.Error("the warning about the folder of a deleted backup is not accepted")
	}
	if ParseVerify(warn(week1)).proves(week1) {
		t.Error("a backup that is not in the list of the tool is a proof")
	}
	if ParseVerify(Output{Exit: 1, Stdout: []byte(verifyText("ok", "", week1))}).proves(week1) || ParseVerify(Output{Stderr: []byte("WARN: x"), Stdout: []byte(verifyText("ok", "", week1))}).proves(week1) {
		t.Error("a failed run is a proof")
	}
}

// TestReasonOfKeptBackups has each reason of a check without a proof. The texts of
// the tool have the word "hidden", and it must not appear.
func TestReasonOfKeptBackups(t *testing.T) {
	good := verifyText("ok", "", week1, week2)
	change := func(from, to string) string {
		if !strings.Contains(good, from) {
			t.Fatalf("no %q", from)
		}
		return strings.Replace(good, from, to, 1)
	}
	first := "  backup: " + week1 + ", status: valid, total files checked: 9, total valid files: 9\n    missing: 0, checksum invalid: 0, size invalid: 0, other: 0\n"
	const changes = "total valid WAL: 2\n    missing: 0, checksum invalid: 0, size invalid: 0, other: 0\n"
	const none = "missing 0, wrong checksum 0, wrong size 0, other 0"
	for want, prepare := range map[string]func(f fake, r *Runner){
		"the check stopped at its time limit": func(f fake, r *Runner) { verifyLongest = 0 },
		"the check stopped, because there is a new gap in the changes": func(f fake, r *Runner) {
			f.put("slow", "")
			r.known = goodRepo().inspect(ours)
			if err := r.Store.update(func(j *Journal) error { return j.giveUp(at(1, 41), at(1, 41), day0) }); err != nil {
				t.Fatal(err)
			}
		},
		"S3 refuses the key":                   func(f fake, r *Runner) { f.put("verify-error", "ERROR: hidden: HTTP request failed with 403 (hidden)") },
		"the backup tool reports the error 41": func(f fake, r *Runner) { f.put("verify-error", "ERROR: hidden") },
		"the tool could not read the list of backups or of change files": func(f fake, r *Runner) {
			f.put("verify", "stanza: main\nstatus: error\n  No usable backup.info file\n  No usable archive.info file\n")
		},
		"the image does not understand the answer": func(f fake, r *Runner) { f.put("verify", good+"  hidden\n") },
		"the change files have an error: 1 of 2 are correct, missing 1, wrong checksum 2, wrong size 3, other 4": func(f fake, r *Runner) {
			f.put("verify", change(changes, "total valid WAL: 1\n    missing: 1, checksum invalid: 2, size invalid: 3, other: 4\n"))
		},
		"the change files have an error: the check found 0 folders for them, and not 1": func(f fake, r *Runner) {
			f.put("verify", "stanza: main\nstatus: ok\n"+first)
		},
		"the backup " + week1 + " has an error: status invalid, 5 of 9 files are correct, missing 1, wrong checksum 2, wrong size 3, other 4": func(f fake, r *Runner) {
			f.put("verify", change(first, "  backup: "+week1+", status: invalid, total files checked: 9, total valid files: 5\n    missing: 1, checksum invalid: 2, size invalid: 3, other: 4\n"))
		},
		"the backup " + week1 + " has an error: status not known, 9 of 9 files are correct, " + none: func(f fake, r *Runner) {
			f.put("verify", change("status: valid", "status: hidden"))
		},
		"the check did not include the backup " + week1: func(f fake, r *Runner) { f.put("verify", change(first, "")) },
	} {
		f := newFake(t)
		f.put("verify", good)
		r, _ := newRunner(t, f, 1, 40, day0)
		limit := verifyLongest
		prepare(f, r)
		got := r.deleteAll(t.Context(), Old{Full: week0, Needed: []string{week1, week2}})
		verifyLongest = limit
		if got != "the backup tool did not confirm the backups that stay: "+want {
			t.Errorf("%q, want %q", got, want)
		}
		if strings.Contains(got, "hidden") || f.calls() != "" {
			t.Errorf("%s: a text of the tool, or a deletion: %q", got, f.calls())
		}
	}
	// The tool names only the list that it could not read.
	for _, list := range []string{"backup", "archive"} {
		v := ParseVerify(Output{Stdout: []byte("stanza: main\nstatus: error\n  No usable " + list + ".info file\n")})
		if got := v.problem(week1); got != "the tool could not read the list of backups or of change files" {
			t.Errorf("only %s.info: %q", list, got)
		}
	}
	for _, text := range []string{"stanza: main\nstatus: ok\n", "stanza: main\nstatus: ok\n  hidden\n"} {
		if got := ParseVerify(Output{Stdout: []byte(text)}).problem(week1); got != notUnderstood {
			t.Errorf("%q: %q", text, got)
		}
	}
	unlisted := ParseVerify(Output{Stdout: []byte(good), Stderr: []byte("WARN: backup '" + week1 + "' found in the repository but not in backup.info\n")})
	if got := unlisted.problem(week1); got != "the backup "+week1+" is not in the list of the tool" {
		t.Error(got)
	}
}

func (r *repo) without(labels ...string) *repo {
	r.backups = slices.DeleteFunc(r.backups, func(b string) bool {
		return slices.ContainsFunc(labels, func(l string) bool { return strings.Contains(b, `"label":"`+l+`"`) })
	})
	for _, l := range labels {
		delete(r.files, "backup/main/"+l+"/backup.manifest")
		delete(r.files, "backup/main/"+l+"/bundle/1")
	}
	return r
}

// emptied has the folders of two deleted backups, as Bunny S3 lists them. The dry run
// names these labels again, before the backups that are old now.
func emptied(before, after *repo, old Old, named ...string) func(fake, *Runner) {
	folders := []string{"backup", "backup/main", "backup/main/20261018-030000F", "backup/main/20261018-030000F_20261020-030000I"}
	return func(f fake, r *Runner) {
		now, next := *before, *after
		now.folders, next.folders = folders, folders
		f.has("", &now)
		f.has("next-", &next)
		const line = "2027-01-19 17:12:38.660 P00   INFO: [DRY-RUN] repo1: remove expired backup "
		f.put("dry-run", strings.Replace(dryRun(old), line, line+strings.Join(named, "\n"+line)+"\n"+line, 1))
	}
}

// TestRunnerDeletesOnlyWithProof runs all steps in order. One missing proof, and
// the tool does not get the command.
func TestRunnerDeletesOnlyWithProof(t *testing.T) {
	when := day0.AddDate(0, 0, 20).Add(12 * time.Hour)
	set := []string{week0, labelAt(2, week0), labelAt(4, week0), labelAt(6, week0)}
	labels := []string{week0, set[1], set[2], set[3], week1, labelAt(9, week1), labelAt(11, week1), labelAt(13, week1), week2, labelAt(16, week2), labelAt(18, week2), labelAt(20, week2)}
	old := Old{Labels: set, Next: week1, NextFirst: at(1, 12)}
	command := "expire --set=" + week0 + " --repo1-retention-full-type=count --repo1-retention-full=9999999 --repo1-retention-archive-type=full --repo1-retention-archive=2 --log-level-console=detail"
	after := history().without(set...)
	for name, c := range map[string]struct {
		prepare func(f fake, r *Runner)
		calls   string
		codes   string
		wrong   bool
	}{
		"all proofs":                {func(f fake, r *Runner) {}, command, "MP317", false},
		"nothing is old":            {func(f fake, r *Runner) { r.Days = 14; f.put("verify", "") }, "", "", false},
		"S3 is away":                {func(f fake, r *Runner) { f.put("info-error", "ERROR: [042]: unexpected eof while reading line") }, "", "MP318", false},
		"base is damaged inside":    {func(f fake, r *Runner) { f.put("verify", verifyText("error", week1, labels...)) }, "", "MP318", false},
		"old one is damaged inside": {func(f fake, r *Runner) { f.put("verify", verifyText("error", week0, labels...)) }, command, "MP317", false},
		"verify fails":              {func(f fake, r *Runner) { f.put("verify-error", "ERROR: x") }, "", "MP318", false},
		"verify says nothing":       {func(f fake, r *Runner) { f.put("verify", "") }, "", "MP318", false},
		"dry run is different": {func(f fake, r *Runner) {
			f.put("dry-run", strings.Replace(dryRun(old), "on backup "+week1, "on backup "+week2, 1))
		}, "", "MP318", false},
		"empty folders of deleted backups": {emptied(history(), after, old, "20261018-030000F_20261020-030000I", "20261018-030000F"), command, "MP317", false},
		"and one unknown backup":           {emptied(history(), after, old, "20261018-030000F_20261020-030000I", "20261018-030000F", "20261011-030000F"), "", "MP318", false},
		"too large": {func(f fake, r *Runner) {
			big := history()
			big.files["backup/main/"+week2+"/bundle/1"] = verifyMost + 1
			f.has("", big)
		}, "", "MP318", false},
		"too much is gone": {func(f fake, r *Runner) { f.has("next-", history().without(append(slices.Clone(set), week1)...)) }, command, "MP319", true},
		"nothing is gone":  {func(f fake, r *Runner) { f.has("next-", history()) }, command, "MP319", true},
		"a change file is gone": {func(f fake, r *Runner) {
			less := history().without(set...)
			delete(less.files, wal(17))
			f.has("next-", less)
		}, command, "MP319", true},
	} {
		f := newFake(t)
		f.has("", history())
		f.has("next-", after)
		f.put("verify", verifyText("ok", "", labels...))
		f.put("dry-run", dryRun(old))
		f.put("expire", strings.ReplaceAll(dryRun(old), "[DRY-RUN] ", ""))
		r, log := newRunner(t, f, 1, 40, day0)
		r.Now, r.Days, r.DeleteOld = func() time.Time { return when }, 13, true
		c.prepare(f, r)
		r.deleteOld(t.Context())
		if f.calls() != c.calls || codes(log.String()) != c.codes || r.wrong != c.wrong {
			t.Errorf("%s: calls %q, messages %q, wrong %v\n%s", name, f.calls(), codes(log.String()), r.wrong, log)
		}
		// Without a new backup, there is no second try. After a wrong result,
		// there is never one.
		r.tidied = !r.wrong
		calls := f.calls()
		r.deleteOld(t.Context())
		if f.calls() != calls {
			t.Errorf("%s: a second try", name)
		}
	}
}

// TestDeletionAfterBackup is a part of the normal schedule.
func TestDeletionAfterBackup(t *testing.T) {
	f := newFake(t)
	f.has("", history())
	r, _ := newRunner(t, f, 1, 40, day0)
	r.Now, r.Days, r.DeleteOld = func() time.Time { return day0.AddDate(0, 0, 20).Add(12 * time.Hour) }, 13, true
	r.Step(t.Context())
	if !r.tidied {
		t.Error("the step does not look for old backups")
	}
	if _, err := os.Stat(filepath.Join(f.folder, "calls")); err == nil {
		t.Errorf("without a proof: %s", f.calls())
	}
}

// deletable has old backups, and each proof that a deletion needs.
func deletable(t *testing.T) fake {
	t.Helper()
	set := []string{week0, labelAt(2, week0), labelAt(4, week0), labelAt(6, week0)}
	old := Old{Labels: set, Next: week1, NextFirst: at(1, 12)}
	f := newFake(t)
	f.has("", history())
	f.has("next-", history().without(set...))
	f.put("verify", verifyText("ok", "", append(slices.Clone(set), week1, labelAt(9, week1), labelAt(11, week1), labelAt(13, week1), week2, labelAt(16, week2), labelAt(18, week2), labelAt(20, week2))...))
	f.put("dry-run", dryRun(old))
	f.put("expire", strings.ReplaceAll(dryRun(old), "[DRY-RUN] ", ""))
	return f
}

// TestProductDeletes uses the runner of the product in its normal schedule.
func TestProductDeletes(t *testing.T) {
	if s, problems := service(t, "BACKUP_NAME=shop"); len(problems) > 0 || s.runner().Days != 14 || !s.runner().DeleteOld {
		t.Fatal("the default is not to delete after 14 days")
	}
	f := deletable(t)
	s, problems := service(t, "BACKUP_NAME=shop", "BACKUP_DAYS=13")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	prepared, _ := newRunner(t, f, 1, 40, day0)
	s.tool, s.store, s.major = f.tool(), prepared.Store, ours.Major
	s.report = func(message.Message, ...string) {}
	var events []message.Event
	s.Alert = func(e message.Event) { events = append(events, e) }
	r := s.runner()
	r.Now = func() time.Time { return day0.AddDate(0, 0, 20).Add(12 * time.Hour) }
	for range 3 {
		r.Step(t.Context())
	}
	if !strings.HasPrefix(f.calls(), "expire --set="+week0) || len(events) != 1 || events[0].Name != "backups_deleted" || events[0].Code != "MP317" {
		t.Errorf("calls %q, events %+v", f.calls(), events)
	}
}

// TestDeletionWithoutLook cannot read S3 after the deletion. The list from
// before the deletion is not a proof of an error, and not a proof of success.
func TestDeletionWithoutLook(t *testing.T) {
	for name, c := range map[string]struct {
		after *repo
		codes string
		wrong bool
	}{
		"all is there":     {nil, "MP318 MP317", false},
		"too much is gone": {history().without(week0, labelAt(2, week0), labelAt(4, week0), labelAt(6, week0), week1), "MP318 MP319", true},
	} {
		f := deletable(t)
		if c.after != nil {
			f.has("next-", c.after)
		}
		f.put("next-info-error", "ERROR: [042]: unexpected eof while reading line")
		r, log := newRunner(t, f, 1, 40, day0)
		r.Now, r.Days, r.DeleteOld = func() time.Time { return day0.AddDate(0, 0, 20).Add(12 * time.Hour) }, 13, true
		r.deleteOld(t.Context())
		if codes(log.String()) != "MP318" || r.wrong || !strings.HasPrefix(f.calls(), "expire --set="+week0) {
			t.Errorf("%s: without a look: %s, wrong %v, calls %q", name, codes(log.String()), r.wrong, f.calls())
		}
		if err := os.Remove(filepath.Join(f.folder, "info-error")); err != nil {
			t.Fatal(err)
		}
		calls := f.calls()
		r.deleteOld(t.Context())
		r.deleteOld(t.Context())
		if codes(log.String()) != c.codes || r.wrong != c.wrong || f.calls() != calls {
			t.Errorf("%s: %s, wrong %v, calls %q", name, codes(log.String()), r.wrong, f.calls())
		}
	}
}
