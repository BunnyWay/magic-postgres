package backup

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// fake is a backup tool that gives prepared answers.
type fake struct {
	t      *testing.T
	folder string
}

func newFake(t *testing.T) fake { return fake{t, t.TempDir()} }

func (f fake) put(name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.folder, name), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// has selects the answers. With "next-", they are those after a backup.
func (f fake) has(prefix string, r *repo) {
	info, files := r.answers()
	f.put(prefix+"info", string(info.Stdout))
	f.put(prefix+"repo-ls", string(files.Stdout))
}

// calls are the commands that change S3.
func (f fake) calls() string {
	content, _ := os.ReadFile(filepath.Join(f.folder, "calls"))
	return strings.TrimSpace(string(content))
}

// fakeScript gets the folder, and then the arguments of the tool.
const fakeScript = `
cd "$1"
shift 3
[ ! -f slow ] || sleep 30
name=$1
[ "$name $*" != "expire $*" ] || case "$*" in *--dry-run*) name=dry-run ;; esac
[ ! -f "$1-error" ] || { cat "$1-error" >&2; exit 41; }
case $name in verify | dry-run) echo "$name" >> checks ;; esac
case $name in
info | repo-ls | verify | dry-run) cat "$name" ;;
*)
	echo "$*" >> calls
	[ ! -e "$name" ] || cat "$name"
	for name in info repo-ls info-error; do [ ! -f next-$name ] || mv next-$name $name; done
esac`

func (f fake) tool() Tool {
	return Tool{Config: "/unused", Command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", append([]string{"-c", fakeScript, name, f.folder}, args...)...)
	}}
}

// newRunner has a journal with the change files from "first" to "last".
func newRunner(t *testing.T, f fake, first, last uint64, at time.Time) (r *Runner, log *strings.Builder) {
	t.Helper()
	log = &strings.Builder{}
	store := Store{Path: filepath.Join(t.TempDir(), "journal.json"), SystemID: testSystemID, SegmentSize: mb}
	if err := store.update(func(j *Journal) error {
		for n := first; n <= last; n++ {
			if err := j.arrived(segmentAt(1, n, mb), at, at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return &Runner{
		Tool: f.tool(), Store: store, Want: ours, WAL: t.TempDir(), Days: 14,
		Report: func(m message.Message, details ...string) { log.WriteString(m.Text(details...)) },
		Now:    func() time.Time { return at }, Every: 10 * time.Millisecond, Arrival: 50 * time.Millisecond,
	}, log
}

var (
	// The last backup of goodRepo is from December 13, 03:00.
	afterLast = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	nextDue   = time.Date(2026, 12, 14, 3, 0, 0, 0, time.UTC)
)

const full3 = "20261213-120000F"

// withFull3 adds one more full backup.
func withFull3() *repo {
	r := goodRepo()
	r.backups = append(r.backups, backupJSON(full3, "full", "", 38, 39))
	r.files["backup/main/"+full3+"/backup.manifest"] = 9
	r.files["backup/main/"+full3+"/bundle/1"] = 9
	return r
}

func codes(log string) string {
	var found []string
	for _, word := range strings.Fields(log) {
		if strings.HasPrefix(word, "MP") && strings.HasSuffix(word, ":") {
			found = append(found, strings.TrimSuffix(word, ":"))
		}
	}
	return strings.Join(found, " ")
}

func TestRunnerStep(t *testing.T) {
	empty := goodRepo()
	empty.backups = nil
	for name, c := range map[string]struct {
		prepare func(f fake)
		// The journal has the change files from first to last.
		first, last uint64
		calls       string
		codes       string
		next        time.Time
		detail      string
	}{
		"nothing to do": {func(f fake) { f.has("", goodRepo()) }, 2, 40, "", "MP320", nextDue, ""},
		"first backup": {func(f fake) { f.has("", empty); f.has("next-", withFull3()) }, 2, 40,
			"backup --type=full", "MP308 MP320", afterLast.Add(24 * time.Hour), full3},
		// The changes between two journals are not known.
		"journal is new": {func(f fake) { f.has("", goodRepo()); f.has("next-", withFull3()) }, 35, 40,
			"backup --type=full", "MP313 MP308 MP320", afterLast.Add(24 * time.Hour), ""},
		"change file is gone in S3": {func(f fake) {
			r := goodRepo()
			delete(r.files, wal(33))
			f.has("", r)
			f.has("next-", withFull3())
			f.put("verify", verifyGood)
		}, 2, 40, "backup --type=full", "MP313 MP308 MP315 MP320", afterLast.Add(24 * time.Hour), ""},

		"tool fails": {func(f fake) {
			f.has("", empty)
			f.put("backup-error", "ERROR: [042]: hidden: unexpected eof while reading line")
		}, 2, 40,
			"", "MP309", afterLast.Add(time.Minute), "S3 does not answer"},
		"tool fails, reason is new": {func(f fake) { f.has("", empty); f.put("backup-error", "ERROR: [099]: hidden") }, 2, 40,
			"", "MP309", afterLast.Add(time.Minute), "error 41"},
		"good exit, no backup": {func(f fake) { f.has("", empty) }, 2, 40,
			"backup --type=full", "MP309", afterLast.Add(time.Minute), "not in S3"},
		"good exit, damaged backup": {func(f fake) {
			f.has("", empty)
			r := withFull3()
			delete(r.files, wal(39))
			f.has("next-", r)
		}, 2, 40, "backup --type=full", "MP309", afterLast.Add(time.Minute), "change files are missing"},
		"Postgres is behind": {func(f fake) { f.has("", empty); f.has("next-", withFull3()) }, 0, 0,
			"backup --type=full", "MP309", afterLast.Add(time.Minute), "Postgres did not send"},

		"database is damaged": {func(f fake) {
			r := goodRepo()
			r.backups = []string{strings.Replace(backupJSON(full3, "full", "", 38, 39), `"error":false`, `"error":true`, 1)}
			f.has("", r)
		}, 2, 40, "", "MP309", afterLast.Add(24 * time.Hour), "damaged data"},

		"S3 refuses": {func(f fake) {
			f.put("info-error", "ERROR: hidden HTTP request failed with 403 (Forbidden)")
			f.put("repo-ls", "{}")
		}, 2, 40,
			"", "MP309", afterLast.Add(time.Minute), "S3 refuses the key"},
		"different database": {func(f fake) {
			r := goodRepo()
			r.db += fmt.Sprintf(`,{"id":2,"repo-key":1,"system-id":%d,"version":"19"}`, 77)
			f.has("", r)
		}, 2, 40, "", "MP309", afterLast.Add(time.Minute), "foreign"},
	} {
		f := newFake(t)
		c.prepare(f)
		r, log := newRunner(t, f, c.first, c.last, afterLast)
		next := r.Step(t.Context())
		if got := codes(log.String()); f.calls() != c.calls || got != c.codes || !next.Equal(c.next) {
			t.Errorf("%s: calls %q, want %q; messages %q, want %q; next %v, want %v\n%s", name, f.calls(), c.calls, got, c.codes, next, c.next, log)
		}
		if !strings.Contains(log.String(), c.detail) || strings.Contains(log.String(), "hidden") {
			t.Errorf("%s: no %q, or a text of the tool, in:\n%s", name, c.detail, log)
		}
	}
}

func TestRunnerWaitsLongerAfterEachFailure(t *testing.T) {
	f := newFake(t)
	f.put("info-error", "ERROR: x")
	f.put("repo-ls", "{}")
	r, _ := newRunner(t, f, 2, 40, afterLast)
	for _, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
		if got := r.Step(t.Context()).Sub(afterLast); got != want {
			t.Errorf("%v, want %v", got, want)
		}
	}
	empty := goodRepo()
	empty.backups = nil
	os.Remove(filepath.Join(f.folder, "info-error"))
	f.has("", empty)
	f.has("next-", withFull3())
	r.Now = func() time.Time { return afterLast.Add(time.Hour) }
	if r.Step(t.Context()); r.failures != 0 || f.calls() != "backup --type=full" {
		t.Errorf("%d failures after a good backup, calls %q", r.failures, f.calls())
	}
}

// TestRunnerSeesNewGap finds a gap between two looks at S3.
func TestRunnerSeesNewGap(t *testing.T) {
	f := newFake(t)
	f.has("", goodRepo())
	r, log := newRunner(t, f, 2, 40, afterLast)
	next := r.Step(t.Context())
	if !next.Equal(nextDue) || r.newGap() {
		t.Fatal("a good repository has a gap")
	}
	if err := r.Store.update(func(j *Journal) error { return j.arrived(segmentAt(1, 42, mb), afterLast, afterLast) }); err != nil {
		t.Fatal(err)
	}
	if !r.newGap() {
		t.Fatal("the gap is not found")
	}
	r.Step(t.Context())
	if r.newGap() || codes(log.String()) != "MP320 MP313 MP309" {
		t.Errorf("the same gap starts a backup again and again: %s", codes(log.String()))
	}
}

// TestRunnerWaitsForS3 looks each minute, because a look costs nothing while
// S3 is away. The log has one message, and not one for each look.
func TestRunnerWaitsForS3(t *testing.T) {
	f := newFake(t)
	f.has("", goodRepo())
	f.put("info-error", "ERROR: [042]: unexpected eof while reading line")
	r, log := newRunner(t, f, 2, 40, afterLast)
	clock := afterLast
	r.Now = func() time.Time { return clock }
	for range 30 {
		next := r.Step(t.Context())
		if got := next.Sub(clock); got != time.Minute {
			t.Fatalf("the next look is after %v", got)
		}
		clock = next
	}
	if codes(log.String()) != "MP309" {
		t.Errorf("messages: %s", codes(log.String()))
	}
	clock = clock.Add(time.Hour)
	r.Step(t.Context())
	if codes(log.String()) != "MP309 MP309" {
		t.Errorf("messages after an hour: %s", codes(log.String()))
	}
	// A look is not a failed backup, so the first try begins immediately.
	empty := goodRepo()
	empty.backups = nil
	os.Remove(filepath.Join(f.folder, "info-error"))
	f.has("", empty)
	f.has("next-", withFull3())
	r.Step(t.Context())
	if f.calls() != "backup --type=full" {
		t.Errorf("calls %q", f.calls())
	}
}

// TestRunnerSeesReturn does not wait for the next try of a failed backup when
// a change file proves that S3 is back.
func TestRunnerSeesReturn(t *testing.T) {
	f := newFake(t)
	empty := goodRepo()
	empty.backups = nil
	f.has("", empty)
	f.put("backup-error", "ERROR: [042]: unexpected eof while reading line")
	r, _ := newRunner(t, f, 2, 40, afterLast)
	r.failures = 6
	if next := r.Step(t.Context()); next.Sub(afterLast) < 30*time.Minute || r.returned() {
		t.Fatalf("next %v, returned %v", next, r.returned())
	}
	push := func(n uint64, o Output, after time.Duration) {
		t.Helper()
		if _, err := r.Store.Record(Push{File: at(1, n).String(), Result: o, At: afterLast.Add(after)}); err != nil {
			t.Fatal(err)
		}
	}
	// A file that arrives without an outage says nothing about the backup.
	push(41, good, time.Second)
	if r.returned() {
		t.Error("a normal upload looks like a return")
	}
	push(42, refused, 2*time.Second)
	if r.returned() {
		t.Error("an outage looks like a return")
	}
	push(42, good, 3*time.Second)
	if !r.returned() {
		t.Error("the return is not seen")
	}
	os.Remove(filepath.Join(f.folder, "backup-error"))
	f.has("next-", withFull3())
	r.Now = func() time.Time { return afterLast.Add(4 * time.Second) }
	r.Step(t.Context())
	if f.calls() != "backup --type=full" {
		t.Errorf("calls %q", f.calls())
	}
}

const (
	verifyGood = `stanza: main
status: ok
  archiveId: 19-1, total WAL checked: 2, total valid WAL: 2
    missing: 0, checksum invalid: 0, size invalid: 0, other: 0
  backup: ` + full3 + `, status: valid, total files checked: 973, total valid files: 973
    missing: 0, checksum invalid: 0, size invalid: 0, other: 0
`
	verifyBad = `stanza: main
status: error
  archiveId: 19-1, total WAL checked: 2, total valid WAL: 2
    missing: 0, checksum invalid: 0, size invalid: 0, other: 0
  backup: ` + full3 + `, status: invalid, total files checked: 973, total valid files: 972
    missing: 0, checksum invalid: 1, size invalid: 0, other: 0
`
)

// gapCase has a gap from the image itself, before a new full backup.
func gapCase(t *testing.T) (f fake, r *Runner, log *strings.Builder) {
	t.Helper()
	f = newFake(t)
	f.has("", goodRepo())
	f.has("next-", withFull3())
	r, log = newRunner(t, f, 2, 34, afterLast)
	if err := r.Store.update(func(j *Journal) error {
		if err := j.giveUp(at(1, 35), at(1, 36), afterLast); err != nil {
			return err
		}
		for n := uint64(37); n <= 40; n++ {
			if err := j.arrived(at(1, n), afterLast, afterLast); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return f, r, log
}

// TestGapStaysOpenUntilVerified does not trust a new full backup before the
// tool read all of it. A restart does not close the gap.
func TestGapStaysOpenUntilVerified(t *testing.T) {
	f, r, log := gapCase(t)
	isOpen := func() bool { _, open := r.Store.mustRead(t).open(); return open }
	r.guard(t.Context())
	r.guard(t.Context())
	if codes(log.String()) != "MP314" || !strings.Contains(log.String(), at(1, 35).String()) {
		t.Fatalf("the gap gives: %s", log)
	}
	f.put("verify-error", "ERROR: [042]: unexpected eof while reading line")
	next := r.Step(t.Context())
	if f.calls() != "backup --type=full" || !isOpen() || next.Sub(afterLast) > time.Hour || codes(log.String()) != "MP314 MP313 MP308 MP309 MP320" {
		t.Fatalf("calls %q, open %v, next %v, messages %s", f.calls(), isOpen(), next, codes(log.String()))
	}

	// After a restart, the runner knows only what is on the volume and in S3.
	again, log := newRunner(t, f, 2, 2, afterLast)
	again.Store = r.Store
	again.guard(t.Context())
	if codes(log.String()) != "MP314" {
		t.Errorf("after a restart: %s", codes(log.String()))
	}
	// An answer without a proof changes nothing.
	os.Remove(filepath.Join(f.folder, "verify-error"))
	f.put("verify", "")
	again.Step(t.Context())
	if !isOpen() || f.calls() != "backup --type=full" {
		t.Errorf("open %v, calls %q", isOpen(), f.calls())
	}
	f.put("verify", verifyGood)
	again.unsureUntil = time.Time{}
	again.Step(t.Context())
	if isOpen() || !strings.Contains(codes(log.String()), "MP315") {
		t.Errorf("a verified backup does not close the gap: %s", log)
	}
	if g := r.Store.mustRead(t).Gaps; len(g) != 1 || g[0].Closed != full3 {
		t.Errorf("the record of the gap: %+v", g)
	}
	log.Reset()
	again.guard(t.Context())
	if log.Len() != 0 {
		t.Errorf("a closed gap gives: %s", log)
	}
}

// TestOpenGapDoesNotStopBackups cannot check the new full backup for a day. The
// small backups go on.
func TestOpenGapDoesNotStopBackups(t *testing.T) {
	f, r, log := gapCase(t)
	f.put("verify-error", "ERROR: [042]: unexpected eof while reading line")
	clock := afterLast
	r.Now = func() time.Time { return clock }
	for range 25 {
		next := r.Step(t.Context())
		if next.Sub(clock) > time.Hour || next.Sub(clock) < time.Minute {
			t.Fatalf("the next step is after %v", next.Sub(clock))
		}
		clock = next
	}
	if !strings.HasPrefix(f.calls(), "backup --type=full\nbackup --type=incr") {
		t.Errorf("calls %q\n%s", f.calls(), log)
	}
}

// TestGapNeedsAnotherFull has a new full backup with a damaged file.
func TestGapNeedsAnotherFull(t *testing.T) {
	f, r, log := gapCase(t)
	f.put("verify", verifyBad)
	clock := afterLast
	r.Now = func() time.Time { return clock }
	clock = r.Step(t.Context())
	if _, open := r.Store.mustRead(t).open(); !open || strings.Contains(codes(log.String()), "MP315") {
		t.Fatal("a damaged backup closes the gap")
	}
	r.Step(t.Context())
	if f.calls() != "backup --type=full\nbackup --type=full" {
		t.Errorf("calls %q", f.calls())
	}
}

// TestGuard has one message when the volume is almost full, and asks Postgres
// for a checkpoint. Only a checkpoint deletes files that the image gave up.
func TestGuard(t *testing.T) {
	_, r, log := gapCase(t)
	folder := filepath.Join(r.WAL, "archive_status")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	waiting := filepath.Join(folder, at(1, 36).String()+".ready")
	if err := os.WriteFile(waiting, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	space := Space{Total: 1 << 30, Free: 10 * mb}
	r.Space = func() (Space, error) { return space, nil }
	checkpoints, clock := 0, afterLast
	r.Now = func() time.Time { return clock }
	r.Checkpoint = func(context.Context) error { checkpoints++; return nil }
	r.guard(t.Context())
	r.guard(t.Context())
	if got := codes(log.String()); got != "MP316 MP314" || checkpoints != 1 {
		t.Errorf("messages %s, %d checkpoints", got, checkpoints)
	}
	if _, err := os.Stat(r.Store.reservePath()); err == nil {
		t.Error("the reserve takes space on a full volume")
	}
	clock = clock.Add(time.Minute)
	os.Remove(waiting)
	r.guard(t.Context())
	clock = clock.Add(time.Minute)
	r.guard(t.Context())
	if checkpoints != 2 {
		t.Errorf("%d checkpoints, want one more after the last file", checkpoints)
	}
	// A small change around the limit is not a new event.
	space.Free = 257 * mb
	r.guard(t.Context())
	space.Free = 255 * mb
	r.guard(t.Context())
	if got := codes(log.String()); got != "MP316 MP314" {
		t.Errorf("messages %s", got)
	}
	if _, err := os.Stat(r.Store.reservePath()); err != nil {
		t.Error("there is no reserve")
	}
	space.Free = 900 * mb
	r.guard(t.Context())
	space.Free = 10 * mb
	r.guard(t.Context())
	if got := codes(log.String()); got != "MP316 MP314 MP316" {
		t.Errorf("messages %s", got)
	}
}

// TestAlerts gives each event to the hook, with stable names and fields.
func TestAlerts(t *testing.T) {
	_, r, _ := gapCase(t)
	var events []message.Event
	r.Alert = func(e message.Event) { events = append(events, e) }
	r.guard(t.Context())
	if len(events) != 1 || events[0].Name != "changes_dropped" || events[0].Code != "MP314" || events[0].Facts["from"] != at(1, 35).String() || events[0].Facts["to"] != at(1, 36).String() {
		t.Errorf("%+v", events)
	}
}

func TestRunnerWatchesUploads(t *testing.T) {
	r, log := newRunner(t, newFake(t), 2, 40, time.Now())
	folder := filepath.Join(r.WAL, "archive_status")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder, at(1, 41).String()+".ready")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.watch()
	if log.Len() != 0 {
		t.Errorf("a new file is late:\n%s", log)
	}
	r.Now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	r.watch()
	r.watch()
	if codes(log.String()) != "MP311" {
		t.Errorf("one late file gives:\n%s", log)
	}
	os.Remove(file)
	r.watch()
	r.watch()
	if codes(log.String()) != "MP311 MP312" {
		t.Errorf("after the upload:\n%s", log)
	}
}

// TestRunnerStops ends a backup that runs, without a message.
func TestRunnerStops(t *testing.T) {
	f := newFake(t)
	f.put("slow", "")
	r, log := newRunner(t, f, 2, 40, afterLast)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	begin := time.Now()
	r.Run(ctx)
	if took := time.Since(begin); took > 10*time.Second || log.Len() != 0 {
		t.Errorf("after %v:\n%s", took, log)
	}
}

// TestReserveBeforeCheckpoint has a gap whose record fitted without the
// reserve. A checkpoint writes files too, and without space it stops Postgres.
func TestReserveBeforeCheckpoint(t *testing.T) {
	enough, full := Space{Total: 480 * mb, Free: 200 * mb}, Space{Total: 480 * mb}
	for name, c := range map[string]struct {
		// looks are the answers about the volume. The last one stays.
		looks []Space
		kept  bool
	}{
		"full volume":         {[]Space{full}, false},
		"full after the look": {[]Space{enough, full}, false},
		"enough space":        {[]Space{enough}, true},
		"low, but with space": {[]Space{{Total: 480 * mb, Free: 100 * mb}}, true},
		"very little space":   {[]Space{{Total: 480 * mb, Free: mb}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, r, _ := gapCase(t)
			if err := r.Store.reserve(); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(r.WAL, "archive_status"), 0o700); err != nil {
				t.Fatal(err)
			}
			r.Space = func() (Space, error) {
				s := c.looks[0]
				if len(c.looks) > 1 {
					c.looks = c.looks[1:]
				}
				return s, nil
			}
			checkpoints := 0
			r.Checkpoint = func(context.Context) error {
				checkpoints++
				if _, err := os.Stat(r.Store.reservePath()); (err == nil) != c.kept {
					t.Errorf("at the checkpoint, the reserve: %v, want it kept: %v", err, c.kept)
				}
				if _, open := r.Store.mustRead(t).open(); !open {
					t.Error("at the checkpoint, the gap has no record")
				}
				return nil
			}
			r.guard(t.Context())
			if checkpoints != 1 {
				t.Errorf("%d checkpoints", checkpoints)
			}
		})
	}
}

// TestReserveStaysBeforeCheckpoint cannot delete the reserve. A checkpoint is
// then not safe, so the next look tries again.
func TestReserveStaysBeforeCheckpoint(t *testing.T) {
	_, r, _ := gapCase(t)
	if err := os.Mkdir(filepath.Join(r.WAL, "archive_status"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Nobody can delete a folder with content in one step, also not root.
	if err := os.MkdirAll(filepath.Join(r.Store.reservePath(), "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.Space = func() (Space, error) { return Space{Total: 480 * mb}, nil }
	checkpoints := 0
	r.Checkpoint = func(context.Context) error { checkpoints++; return nil }
	r.guard(t.Context())
	if checkpoints != 0 {
		t.Errorf("%d checkpoints with the reserve on a full volume", checkpoints)
	}
	if err := os.RemoveAll(r.Store.reservePath()); err != nil {
		t.Fatal(err)
	}
	// The reserve can also be gone already, because the record needed it.
	r.guard(t.Context())
	if checkpoints != 1 {
		t.Errorf("%d checkpoints after the next look", checkpoints)
	}
}
