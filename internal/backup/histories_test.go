package backup

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

const (
	history2 = "1\t0/500100\tno recovery target specified\n"
	history3 = history2 + "\n2\t0/900100\tno recovery target specified\n"
	// begin2 is what the first change file of timeline 2 has at its begin.
	begin2 = "rmgr: XLOG        len (rec/tot):    122/   122, tx:          0, lsn: 0/00500100, prev 0/005000A8, desc: CHECKPOINT_SHUTDOWN redo 0/00500100; tli 2; prev tli 1; fpw true; shutdown\n"
	other2 = "rmgr: Heap        len (rec/tot):     54/   186, tx:        663, lsn: 0/00500100, prev 0/005000A8, desc: INSERT off: 1, blkref #0: rel 1663/5/16384 blk 0\n"
	fpw2   = "rmgr: XLOG        len (rec/tot):     27/    27, tx:          0, lsn: 0/00500100, prev 0/005000A8, desc: FPW_CHANGE true\n"
	// segment8 is on the volume and in S3, and label8 can be.
	segment8 = "000000020000000000000008"
	label8   = segment8 + ".00000028.backup"
)

// secondTimeline moves the recorded backups to timeline 2, into the files 6 to 8.
var secondTimeline = strings.NewReplacer(
	"000000010000000000000009", "000000020000000000000006", "0/0090", "0/0060",
	"00000001000000000000000A", "000000020000000000000007", "0/00A0", "0/0070",
	"00000001000000000000000B", segment8, "0/00B0", "0/0080",
	"000000010000000000000008", "000000020000000000000005", `"delta":2992195`, `"delta":1`, `"delta":404`, `"delta":1`)

// copied is the end of the name of a change file in S3, with a checksum.
var copied = "-" + strings.Repeat("6b", sha1.Size) + ".gz"

// timeline2 is the first change file of timeline 2.
var timeline2 = "0000000200000000/000000020000000000000005" + copied

// placeScript is the backup tool with a folder as the place in S3. The file "fail"
// names the command that fails, and "calls" has each command with its arguments.
const placeScript = `
name=$1 folder=$2
cd "$folder"
shift 2
if [ "$name" = pg_controldata ]; then cat control; exit; fi
if [ "$name" = pg_waldump ]; then echo "$*" >> waldump; cat records; exit 1; fi
echo "$*" >> calls
shift 2
for last; do case $last in --*) ;; *) file=$last ;; esac; done
[ "$1" != "$(cat fail 2>/dev/null)" ] || { cat fail-text >&2; exit 41; }
case $1 in
info) cat info ;;
repo-get) cat "$file" ;;
archive-get) cat segment > "$last" ;;
archive-push) cp "$last" archive/main/19-1/; [ ! -f damage ] || echo x >> "archive/main/19-1/${last##*/}"
	[ ! -f after ] || . ./after ;;
repo-ls)
	printf '{".":{"type":"path"}'
	if [ "$2" = --recurse ]; then
		find archive backup -type f | while read -r file; do
			printf ',"%s":{"type":"file","size":%d,"time":1798131400}' "$file" "$(wc -c < "$file")"
		done
		echo '}'
		exit
	fi
	for file in "$last"/*; do
		if [ -d "$file" ]; then printf ',"%s":{"type":"path"}' "${file##*/}"
		elif [ -f "$file" ]; then printf ',"%s":{"type":"file","size":%d}' "${file##*/}" "$(wc -c < "$file")"; fi
	done
	echo '}' ;;
esac`

// location is a database on timeline 2 or 3, and its place in S3.
type location struct {
	t          *testing.T
	s          *Service
	s3, volume string
	log        strings.Builder
}

func newLocation(t *testing.T, timeline string) *location {
	t.Helper()
	l := &location{t: t, s3: t.TempDir(), volume: filepath.Join(t.TempDir(), "docker")}
	l.s = &Service{
		config: Config{Endpoint: "de-s3.storage.bunnycdn.com", Region: "de", Bucket: "zone", SecretKey: "x", Name: "shop", Days: 14,
			Data: l.volume, Spool: l.volume + ".backup/spool", Socket: "/s", Port: "5432", User: "postgres"},
		group:       os.Getegid(),
		major:       "19",
		state:       l.volume + ".backup",
		historyTime: time.Minute,
		report:      func(m message.Message, details ...string) { l.log.WriteString(m.Text(details...)) },
		tool: Tool{Config: filepath.Join(l.s3, "backup.conf"), Command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
			return exec.CommandContext(ctx, "sh", append([]string{"-c", placeScript, "sh", name, l.s3}, args...)...)
		}},
		store: Store{Path: filepath.Join(t.TempDir(), "journal.json"), SystemID: testSystemID, SegmentSize: mb},
	}
	l.put(l.s3+"/control", "Latest checkpoint's REDO WAL file:    "+timeline+"0000000000000009\nLatest checkpoint's TimeLineID:       2\n")
	info, err := os.ReadFile("testdata/backups-info.json")
	if err != nil {
		t.Fatal(err)
	}
	l.put(l.s3+"/info", secondTimeline.Replace(string(info)))
	for _, label := range []string{"20261224-165547F", "20261224-165547F_20261224-165549I"} {
		l.put(l.s3+"/backup/main/"+label+"/backup.manifest", "x")
		l.put(l.s3+"/backup/main/"+label+"/bundle/1", "x")
	}
	l.put(l.stored("archive.info"), "x")
	l.put(l.s.config.Spool+"/x", "")
	l.put(l.s3+"/records", begin2)
	l.put(l.s3+"/segment", page(1, false))
	l.put(l.wal(segment8), "changes")
	l.put(l.mark(segment8+".done"), "")
	return l
}

// page is the begin of a change file of Postgres 19.
func page(timeline byte, continues bool) string {
	flags := "\x02"
	if continues {
		flags = "\x03"
	}
	return "\x1a\xd1" + flags + "\x00" + string([]byte{timeline, 0, 0, 0})
}

func (l *location) put(path, content string) {
	l.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		l.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		l.t.Fatal(err)
	}
}

// timeline puts the change files 5 to 8 of timeline 2 into S3. The volume has the
// last one too.
func (l *location) timeline() {
	l.put(l.stored(timeline2), "x")
	l.put(l.stored("0000000200000000/000000020000000000000006"+copied), "x")
	l.put(l.stored("0000000200000000/000000020000000000000007"+copied), "x")
	l.put(l.stored(fmt.Sprintf("0000000200000000/%s-%x.gz", segment8, sha1.Sum([]byte("changes")))), "x")
}

// first leaves only timeline 1 in S3.
func (l *location) first() {
	os.RemoveAll(l.stored("0000000200000000"))
	l.put(l.s3+"/info", strings.ReplaceAll(l.read(l.s3+"/info"), "0000000200000000", "0000000100000000"))
}

func (l *location) stored(name string) string { return filepath.Join(l.s3, "archive/main/19-1", name) }
func (l *location) wal(name string) string    { return filepath.Join(l.volume, "pg_wal", name) }
func (l *location) mark(name string) string   { return l.wal("archive_status/" + name) }

// start is one start of the image. It returns the codes in the log, and the
// commands of the tool.
func (l *location) start() (found, calls string) {
	l.t.Helper()
	l.log.Reset()
	os.Remove(l.s3 + "/calls")
	begin := time.Now()
	if err := l.s.CheckHistories(l.t.Context()); err != nil {
		l.t.Fatal(err)
	}
	// The database waits for this.
	if took := time.Since(begin); took > l.s.historyTime+10*time.Second {
		l.t.Errorf("the check needed %v", took)
	}
	if l.s.HistoriesWrong() == strings.Contains(l.log.String(), "MP326") && l.log.Len() > 0 {
		l.t.Errorf("the state does not fit the log:\n%s", l.log.String())
	}
	l.s.WarnHistories()
	content, _ := os.ReadFile(l.s3 + "/calls")
	if strings.Contains(l.log.String(), "MP326") {
		l.accepts()
	}
	return codes(l.log.String()), string(content)
}

// accepts expects that a restore can use the place as it is now.
func (l *location) accepts() {
	l.t.Helper()
	own, err := l.s.Source("")
	if err != nil {
		l.t.Fatal(err)
	}
	a, err := own.Look(l.t.Context())
	if err != nil {
		l.t.Fatal(err)
	}
	if p, err := a.Newest("19"); err != nil || p.Timeline < 2 {
		l.t.Errorf("the log has MP326, but the restore has the plan %+v: %v", p, err)
	}
}

func (l *location) read(path string) string {
	content, err := os.ReadFile(path)
	if err != nil {
		return "no file"
	}
	return string(content)
}

// TestCheckHistories has each state of a place, two starts in a row. Each start has
// exactly one result, and no upload if the name exists.
func TestCheckHistories(t *testing.T) {
	const denied = "ERROR: [039]: HTTP request failed with 403 (Forbidden)"
	const push = "archive-push"
	for name, c := range map[string]struct {
		change func(l *location)
		// text is in the log of the first start.
		first, text string
		uploads     int
		second      string
		// stored is the file in S3 in the end.
		stored string
	}{
		"complete":     {func(l *location) { l.put(l.stored("00000002.history"), history2) }, "", "", 0, "", history2},
		"missing":      {func(l *location) {}, "MP326", "00000002.history", 1, "", history2},
		"new timeline": {func(l *location) { l.first() }, "", "", 1, "", history2},
		// Bunny S3 keeps the folder of deleted files.
		"only a folder": {func(l *location) {
			l.first()
			os.Mkdir(l.stored("0000000200000000"), 0o700)
		}, "", "", 1, "", history2},
		"empty place": {func(l *location) { l.first(); l.s.empty = true }, "", "", 1, "", history2},

		"different":  {func(l *location) { l.put(l.stored("00000002.history"), history2+"\n") }, "MP327", "a conflict", 0, "MP327", history2 + "\n"},
		"empty file": {func(l *location) { l.put(l.stored("00000002.history"), "") }, "MP327", "a conflict", 0, "MP327", ""},
		"unreadable": {func(l *location) {
			l.put(l.stored("00000002.history"), history2)
			l.put(l.s3+"/fail", "repo-get")
			l.put(l.s3+"/fail-text", "ERROR: [101]: cipher header invalid")
		}, "MP327", "a conflict", 0, "MP327", history2},
		// The list works, so the key is correct, and only this file is wrong.
		"refused": {func(l *location) {
			l.put(l.stored("00000002.history"), history2)
			l.put(l.s3+"/fail", "repo-get")
			l.put(l.s3+"/fail-text", denied)
		}, "MP327", "a conflict", 0, "MP327", history2},
		"different, name of a secret": {func(l *location) {
			l.put(l.stored("00000002.history"), "x")
			l.s.encryption = EncryptedWithName
		}, "MP327", "real BACKUP_PASSPHRASE and a new, random BACKUP_NAME together", 0, "MP327", "x"},
		// A new place gets no history from this volume.
		"different, no source": {func(l *location) {
			l.put(l.stored("00000002.history"), "x")
			os.Remove(l.wal("00000002.history"))
		}, "MP327", "A new BACKUP_NAME does not help", 0, "MP327", "x"},
		"unclear backup": {func(l *location) {
			l.put(l.s3+"/info", strings.Replace(l.read(l.s3+"/info"), "0/00700028", "x", 1))
		}, "MP327", "a conflict", 0, "MP327", "no file"},
		"backup without a position": {func(l *location) {
			l.put(l.s3+"/info", strings.Replace(l.read(l.s3+"/info"), `"start":"0/00700028",`, "", 1))
		}, "MP327", "a conflict", 0, "MP327", "no file"},

		"other changes":      {func(l *location) { l.put(l.wal(segment8), "different") }, "MP327", "not the same as on the volume", 0, "MP327", "no file"},
		"nothing to compare": {func(l *location) { os.Remove(l.wal(segment8)) }, "MP327", "proves that it is from this database", 0, "MP327", "no file"},
		"only a label": {func(l *location) {
			os.Remove(l.wal(segment8))
			for _, path := range []string{l.wal(label8), l.stored("0000000200000000/" + label8)} {
				l.put(path, "START TIME: 1")
			}
			l.put(l.mark(label8+".done"), "")
		}, "MP326", "00000002.history", 1, "", history2},
		"other label": {func(l *location) {
			l.put(l.wal(label8), "START TIME: 1")
			l.put(l.stored("0000000200000000/"+label8), "START TIME: 2")
			l.put(l.mark(label8+".done"), "")
		}, "MP327", "not the same as on the volume", 0, "MP327", "no file"},
		"other record at the begin": {func(l *location) { l.put(l.s3+"/records", other2+begin2) }, "MP327", "begins at this position", 0, "MP327", "no file"},
		"begin at a different position": {func(l *location) {
			l.put(l.wal("00000002.history"), "1\t0/5000A8\tx\n")
		}, "MP327", "begins at this position", 0, "MP327", "no file"},
		"begin of a different parent": {func(l *location) {
			l.put(l.s3+"/records", strings.Replace(begin2, "prev tli 1", "prev tli 3", 1))
		}, "MP327", "begins at this position", 0, "MP327", "no file"},
		"no records": {func(l *location) { l.put(l.s3+"/records", "") }, "MP327", "begins at this position", 0, "MP327", "no file"},
		"one record before the begin": {func(l *location) {
			l.put(l.s3+"/records", fpw2+strings.Replace(begin2, "lsn: 0/00500100", "lsn: 0/00500120", 1))
		}, "MP326", "00000002.history", 1, "", history2},
		"begin is in a different place": {func(l *location) {
			os.Remove(l.stored(timeline2))
			l.put(l.s3+"/segment", page(2, false))
			l.put(l.s3+"/records", strings.Replace(other2, "0/00500100", "0/00600028", 1))
		}, "MP326", "00000002.history", 1, "", history2},
		"begin is in a different place, long record": {func(l *location) {
			os.Remove(l.stored(timeline2))
			l.put(l.s3+"/segment", page(2, true))
			l.put(l.s3+"/records", "")
		}, "MP326", "00000002.history", 1, "", history2},
		// S3 has the begin in the change file 5, and the history file says 4.
		"begin in the file before": {func(l *location) {
			l.put(l.wal("00000002.history"), "1\t0/400100\tx\n")
			l.put(l.s3+"/records", strings.Replace(other2, "0/00500100", "0/00500028", 1))
		}, "MP327", "begins at this position", 0, "MP327", "no file"},
		"begin in the file before, at the border": {func(l *location) {
			l.put(l.wal("00000002.history"), "1\t0/400100\tx\n")
			l.put(l.s3+"/segment", page(2, false))
			l.put(l.s3+"/records", strings.Replace(begin2, "lsn: 0/00500100", "lsn: 0/00500028", 1))
		}, "MP327", "begins at this position", 0, "MP327", "no file"},
		"first file without a record": {func(l *location) {
			os.Remove(l.stored(timeline2))
			l.put(l.s3+"/segment", page(2, false))
			l.put(l.s3+"/records", "")
		}, "MP327", "begins at this position", 0, "MP327", "no file"},
		"first file is not complete": {func(l *location) {
			os.Remove(l.stored(timeline2))
			l.put(l.s3+"/segment", "x")
			l.put(l.s3+"/records", strings.Replace(other2, "0/00500100", "0/00600028", 1))
		}, "MP327", "begins at this position", 0, "MP327", "no file"},

		"backup ends in a different file": {func(l *location) {
			l.put(l.s3+"/info", strings.Replace(l.read(l.s3+"/info"), "0/00800050", "0/00900050", 1))
		}, "MP327", "a conflict", 0, "MP327", "no file"},
		"backup without an end": {func(l *location) {
			l.put(l.s3+"/info", strings.Replace(l.read(l.s3+"/info"), `,"stop":"0/00800050"`, "", 1))
		}, "MP327", "a conflict", 0, "MP327", "no file"},
		"backup ends before its start": {func(l *location) {
			l.put(l.s3+"/info", strings.Replace(l.read(l.s3+"/info"), "0/00600128", "0/00600020", 1))
		}, "MP327", "a conflict", 0, "MP327", "no file"},
		"backup ends at a border": {func(l *location) {
			l.put(l.s3+"/info", strings.Replace(l.read(l.s3+"/info"), "0/00800050", "0/00900000", 1))
		}, "MP326", "00000002.history", 1, "", history2},

		"two different files with one name": {func(l *location) {
			l.put(l.stored(strings.Replace(timeline2, "05-6b", "07-6b", 1)), "x")
			l.put(l.stored(strings.Replace(timeline2, "05-6b", "07-7c", 1)), "x")
		}, "MP327", "a conflict", 0, "MP327", "no file"},
		"file without content": {func(l *location) {
			l.put(l.stored(strings.Replace(timeline2, "05-6b", "07-6b", 1)), "")
		}, "MP327", "a conflict", 0, "MP327", "no file"},
		"other branch": {func(l *location) { l.put(l.wal("00000002.history"), "1\t0/700000\tx\n") }, "MP327", "a conflict", 0, "MP327", "no file"},
		"later files": {func(l *location) {
			l.put(l.stored("0000000200000001/000000020000000100000005"+copied), "x")
		}, "MP327", "a conflict", 0, "MP327", "no file"},

		"no source":      {func(l *location) { os.Remove(l.wal("00000002.history")) }, "MP327", "no source", 0, "MP327", "no file"},
		"damaged source": {func(l *location) { l.put(l.wal("00000002.history"), "") }, "MP327", "no source", 0, "MP327", "no file"},
		"source is a link": {func(l *location) {
			os.Rename(l.wal("00000002.history"), l.wal("other"))
			os.Symlink("other", l.wal("00000002.history"))
		}, "MP327", "no source", 0, "MP327", "no file"},
		"no source, empty place": {func(l *location) { os.Remove(l.wal("00000002.history")); l.s.empty = true }, "MP327", "no source", 0, "MP327", "no file"},

		"upload fails": {func(l *location) { l.put(l.s3+"/fail", push); l.put(l.s3+"/fail-text", denied) }, "MP327", "S3 refuses the key", 1, "MP326", history2},
		"wrong copy":   {func(l *location) { l.put(l.s3+"/damage", "") }, "MP327", "the upload:", 1, "MP327", history2 + "x\n"},
		"outage": {func(l *location) {
			l.put(l.s3+"/fail", "repo-ls")
			l.put(l.s3+"/fail-text", "ERROR: [103]: HTTP request failed with 503\n[503] Service Unavailable")
			l.s.historyTime = time.Second
		}, "MP327", "S3 does not answer", 0, "MP326", history2},
		"no control file": {func(l *location) { os.Rename(l.s3+"/control", l.s3+"/fail") }, "MP327", "control file", 0, "MP326", history2},
		"no answer":       {func(l *location) { l.put(l.s3+"/fail", "repo-ls"); l.put(l.s3+"/fail-text", denied) }, "MP327", "the upload:", 0, "MP326", history2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLocation(t, "00000002")
			l.put(l.wal("00000002.history"), history2)
			l.timeline()
			c.change(l)
			found, calls := l.start()
			if found != c.first || !strings.Contains(l.log.String(), c.text) || strings.Count(calls, push) != c.uploads {
				t.Errorf("first start: %q and %d uploads\n%s", found, strings.Count(calls, push), l.log.String())
			}
			// S3 works again, except that a wrong copy stays.
			if c.second == "MP326" {
				if l.read(l.s3+"/control") == "no file" {
					os.Rename(l.s3+"/fail", l.s3+"/control")
				}
				os.Remove(l.s3 + "/fail")
				l.s.historyTime = time.Minute
			}
			if left, _ := os.ReadDir(l.s.config.Spool); len(left) != 1 {
				t.Errorf("the spool has %v", left)
			}
			l.s.empty = false
			if found, calls = l.start(); found != c.second || c.second != "MP326" && strings.Contains(calls, push) {
				t.Errorf("second start: %q\n%s\n%s", found, calls, l.log.String())
			}
			if got := l.read(l.stored("00000002.history")); got != c.stored {
				t.Errorf("S3 has %q, want %q", got, c.stored)
			}
		})
	}
}

// TestRestoreDecides has a database that went back to an earlier moment. The newest
// backup is on timeline 1, which this left, and in the folder 3. A restore begins at
// the first backup, and needs the files 2 to 9 of timeline 2. With files of 1 GB, a
// folder has 4 of them, so the folder 1 has no end of a timeline.
func TestRestoreDecides(t *testing.T) {
	const begin, records = "1\t0/80000100\tx\n", "0/80000100"
	file := func(timeline byte, n int) string {
		return fmt.Sprintf("%08X%08X/%08X%08X%08X", timeline, n/4, timeline, n/4, n%4)
	}
	const manifest = "/backup/main/20261224-165547F/backup.manifest"
	for name, c := range map[string]struct {
		change     func(l *location)
		want, text string
		uploads    int
	}{
		"complete": {func(*location) {}, "MP326", "00000002.history", 1},
		"two different files with one name": {func(l *location) {
			l.put(l.stored(file(2, 5)+strings.Replace(copied, "-6b", "-7c", 1)), "y")
		}, "MP327", "is a conflict", 0},
		// The plan does not see the empty one, but the tool refuses both.
		"an empty file with the same name": {func(l *location) {
			l.put(l.stored(file(2, 5)+strings.Replace(copied, "-6b", "-7c", 1)), "")
		}, "MP327", "S3 has an empty WAL segment", 0},
		"missing file":   {func(l *location) { os.Remove(l.stored(file(2, 5) + copied)) }, "MP327", "000000020000000100000001 is missing", 0},
		"no good backup": {func(l *location) { os.Remove(l.s3 + manifest) }, "MP327", "A restore refuses this location", 0},
		"later timeline of a different database": {func(l *location) {
			l.put(l.stored("00000003.history"), "1\t3/40000100\tx\n")
			l.put(l.stored(file(3, 13)+copied), "x")
		}, "MP327", "follows a different timeline", 0},
		"wrong after the upload": {func(l *location) { l.put(l.s3+"/after", "rm ."+manifest) }, "MP327", "is the upload", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLocation(t, "00000002")
			l.s.store.SegmentSize = 1 << 30
			l.put(l.s3+"/control", "Latest checkpoint's REDO WAL file:    000000020000000200000002\n")
			l.put(l.s3+"/records", strings.Replace(begin2, "0/00500100", records, 1))
			l.put(l.wal("00000002.history"), begin)
			l.put(l.s3+"/info", strings.NewReplacer(
				"000000020000000000000006", "000000010000000000000001", "0/00600", "0/40000",
				"000000020000000000000007", "000000010000000300000001", "0/00700", "3/40000",
				segment8, "000000010000000300000001", "0/00800", "3/40000",
				"000000020000000000000005", "000000010000000000000001").Replace(l.read(l.s3+"/info")))
			for n := 1; n <= 13; n++ {
				l.put(l.stored(file(1, n)+copied), "x")
			}
			for n := 2; n <= 8; n++ {
				l.put(l.stored(file(2, n)+copied), "x")
			}
			last := file(2, 9)
			l.put(l.stored(fmt.Sprintf("%s-%x.gz", last, sha1.Sum([]byte("changes")))), "x")
			l.put(l.wal(last[17:]), "changes")
			l.put(l.mark(last[17:]+".done"), "")
			c.change(l)
			found, calls := l.start()
			if found != c.want || !strings.Contains(l.log.String(), c.text) || strings.Count(calls, "archive-push") != c.uploads {
				t.Errorf("%q and %d uploads\n%s", found, strings.Count(calls, "archive-push"), l.log.String())
			}
			if stored := l.read(l.stored("00000002.history")); (stored == begin) != (c.uploads > 0) {
				t.Errorf("S3 has %q", stored)
			}
		})
	}
}

// TestProofAfterUpload has a correct upload, but then the restore does not accept the
// place, or S3 gives no answer. Each later start warns and looks again, until the
// restore accepts the place. After this, it is a complete place like each other one.
func TestProofAfterUpload(t *testing.T) {
	const manifest = "backup/main/20261224-165547F/backup.manifest"
	for name, c := range map[string]struct{ fault, repair string }{
		"refused":   {"mv " + manifest + " hidden", "mv hidden " + manifest},
		"no answer": {"echo repo-ls > fail; echo 'ERROR: [039]: HTTP request failed with 403 (Forbidden)' > fail-text", "rm fail"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLocation(t, "00000002")
			l.put(l.wal("00000002.history"), history2)
			l.timeline()
			l.put(l.s3+"/after", c.fault)
			expect := func(start, want string, uploads int, looks bool) {
				t.Helper()
				found, calls := l.start()
				if found != want || want != "" && !strings.Contains(l.log.String(), "is the upload") || strings.Count(calls, "archive-push") != uploads {
					t.Errorf("%s: %q\n%s\n%s", start, found, calls, l.log.String())
				}
				if name == "refused" && strings.Contains(calls, "--recurse") != looks {
					t.Errorf("%s: a look of a restore is %v", start, !looks)
				}
				if l.s.HistoriesWrong() != (want != "") {
					t.Errorf("%s: the status does not fit", start)
				}
			}
			expect("upload", "MP327", 1, true)
			expect("second start", "MP327", 0, true)
			expect("third start", "MP327", 0, true)
			if out, err := exec.Command("sh", "-c", "cd "+l.s3+" && "+c.repair).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			// The mark is only for the place that got the file.
			l.s.config.Name = "other"
			expect("other place", "", 0, false)
			l.s.config.Name = "shop"
			expect("after the fault", "", 0, true)
			l.accepts()
			expect("complete", "", 0, false)
		})
	}
}

// TestRepairOrder: the image looks for the name before the upload, and reads the
// content after it. Only then, it says that the place is complete.
func TestRepairOrder(t *testing.T) {
	l := newLocation(t, "00000002")
	l.put(l.wal("00000002.history"), history2)
	l.timeline()
	report := l.s.report
	l.s.report = func(m message.Message, details ...string) {
		calls := l.read(l.s3 + "/calls")
		// The plan of a restore needs the complete list, before the upload and after it.
		look, push, read := strings.Index(calls, "--recurse"), strings.Index(calls, "archive-push"), strings.LastIndex(calls, "repo-get")
		if look < 0 || push < look || read < push || strings.LastIndex(calls, "--recurse") < push {
			t.Errorf("%s came after:\n%s", m.Code, calls)
		}
		report(m, details...)
	}
	if found, _ := l.start(); found != "MP326" {
		t.Errorf("the log has %q", found)
	}
}

// TestHistoriesOfOwnPlace has a copy, so there is a second place in the settings. The
// check must read and write only the own one.
func TestHistoriesOfOwnPlace(t *testing.T) {
	l := newLocation(t, "00000002")
	l.put(l.wal("00000002.history"), history2)
	l.timeline()
	// The image refuses a folder that others can change.
	if err := os.Chmod(l.s3, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := l.s.config.Write(l.s.tool.Config, l.s.group); err != nil {
		t.Fatal(err)
	}
	other, err := l.s.Source("original")
	if err != nil {
		t.Fatal(err)
	}
	if other.tool.Config == l.s.tool.Config || !strings.Contains(l.read(other.tool.Config), "repo1-path=/magic-postgres/original/repo\n") {
		t.Fatal("there is no second place")
	}
	found, calls := l.start()
	if found != "MP326" || !strings.Contains(calls, "archive-push") {
		t.Errorf("no repair: %q\n%s", found, calls)
	}
	for _, call := range strings.Split(strings.TrimSpace(calls), "\n") {
		if !strings.HasPrefix(call, "--config="+l.s.tool.Config+" --stanza=main ") || strings.Contains(call, "repo1") {
			t.Errorf("not the own place: %s", call)
		}
	}
	if !strings.Contains(l.read(l.s.tool.Config), "repo1-path=/magic-postgres/shop/repo\n") {
		t.Error("the file of the own place has a different place")
	}
}

// TestOtherTimeline has a place with the history of timeline 2, and changes that do
// not agree with it. The history of timeline 3 is missing, and must not repair this.
func TestOtherTimeline(t *testing.T) {
	const segment9 = "000000030000000000000009"
	for name, c := range map[string]struct{ file, want string }{
		"agrees":           {timeline2, "MP326"},
		"before its begin": {strings.Replace(timeline2, "05-", "04-", 1), "MP327"},
	} {
		l := newLocation(t, "00000003")
		l.put(l.s3+"/control", "Latest checkpoint's REDO WAL file:    00000003000000000000000A\n")
		l.put(l.wal("00000002.history"), history2)
		l.put(l.wal("00000003.history"), history3)
		l.put(l.stored("00000002.history"), history2)
		l.timeline()
		l.put(l.stored(c.file), "x")
		l.put(l.wal(segment9), "changes")
		l.put(l.mark(segment9+".done"), "")
		l.put(l.stored(fmt.Sprintf("0000000300000000/%s-%x.gz", segment9, sha1.Sum([]byte("changes")))), "x")
		l.put(l.s3+"/records", strings.NewReplacer("0/00500100", "0/00900100", "; tli 2; prev tli 1", "; tli 3; prev tli 2").Replace(begin2))
		found, calls := l.start()
		if found != c.want || strings.Contains(calls, "archive-push") != (c.want == "MP326") {
			t.Errorf("%s: %q\n%s\n%s", name, found, calls, l.log.String())
		}
	}
}

// TestCompletePlace: nothing on the volume stops the start of a complete place. The
// folder of the marks can belong to a different user.
func TestCompletePlace(t *testing.T) {
	l := newLocation(t, "00000002")
	l.put(l.wal("00000002.history"), history2)
	l.put(l.stored("00000002.history"), history2)
	l.timeline()
	if err := os.RemoveAll(l.wal("archive_status")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", l.wal("archive_status")); err != nil {
		t.Fatal(err)
	}
	if found, calls := l.start(); found != "" || strings.Contains(calls, "archive-push") || strings.Contains(calls, "archive-get") {
		t.Errorf("%q\n%s", found, calls)
	}
}

// TestArchiveHistory: the archive command cannot replace a history file in S3. But
// the file leaves the queue, and the journal knows the new timeline. If not, it
// starts again, and the image makes a full backup that nobody needs.
func TestArchiveHistory(t *testing.T) {
	folder := t.TempDir()
	store := Store{Path: filepath.Join(folder, "journal.json"), SystemID: testSystemID, SegmentSize: mb}
	content, err := json.Marshal(archiving{Journal: store, Histories: []string{"00000003.history"}})
	if err != nil {
		t.Fatal(err)
	}
	setup, file := filepath.Join(folder, "setup.json"), filepath.Join(folder, "00000003.history")
	for path, content := range map[string]string{setup: string(content), file: history3, filepath.Join(folder, "00000004.history"): history3} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pgbackrest"), []byte("#!/bin/sh\ntouch "+bin+"/ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	if err := Archive(t.Context(), setup, file, os.Environ()); err != nil {
		t.Error(err)
	}
	if j := store.mustRead(t); len(j.Branches) != 1 || j.Branches[0] != (Branch{3, 2, 9}) {
		t.Errorf("the journal has %v", j.Branches)
	}
	// The start of the image did not see this one.
	if err := Archive(t.Context(), setup, filepath.Join(folder, "00000004.history"), os.Environ()); err == nil {
		t.Error("the command says that an unknown file is in S3")
	}
	if _, err := os.Stat(bin + "/ran"); err == nil {
		t.Error("the command starts the backup tool")
	}
}
