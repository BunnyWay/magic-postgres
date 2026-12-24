package backup

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// wards runs the real archive command for one database, with real change
// files. Only the backup tool and the free space are not real.
type wards struct {
	t     *testing.T
	bin   string
	store Store
}

func newWards(t *testing.T, store Store) wards {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pgbackrest"), []byte("#!/bin/sh\n[ ! -f "+bin+"/down ] || { echo 'ERROR: [082]: unexpected eof while reading line' >&2; exit 82; }\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return wards{t, bin, store}
}

func (w wards) archive(file Segment, written time.Time, space Space) {
	w.t.Helper()
	setup, err := json.Marshal(archiving{Config: "/unused", Stopping: filepath.Join(w.bin, "stopping"), WAL: w.bin, Journal: w.store})
	if err != nil {
		w.t.Fatal(err)
	}
	config, path := filepath.Join(w.bin, "setup.json"), filepath.Join(w.bin, file.String())
	for name, content := range map[string][]byte{config: setup, path: nil} {
		if err := os.WriteFile(name, content, 0o600); err != nil {
			w.t.Fatal(err)
		}
	}
	if err := os.Chtimes(path, written, written); err != nil {
		w.t.Fatal(err)
	}
	if err := archiveFile(w.t.Context(), config, path, os.Environ(), func(string, int64) (Space, error) { return space, nil }); err != nil {
		w.t.Fatal(err)
	}
}

// arrive uploads a file that Postgres completed at a time.
func (w wards) arrive(n uint64, written time.Time) {
	w.t.Helper()
	w.archive(at(1, n), written, Space{Total: 1 << 30, Free: 1 << 30})
}

// drop is an outage that ends with the loss of some files.
func (w wards) drop(from, to uint64) {
	w.t.Helper()
	down := filepath.Join(w.bin, "down")
	if err := os.WriteFile(down, nil, 0o600); err != nil {
		w.t.Fatal(err)
	}
	size := int64(to-from+1) * mb
	w.archive(at(1, from), time.Now(), Space{Total: 1 << 30, Free: 10 * mb, Queue: Queue{Files: int(to - from + 1), Bytes: max(size, 200*mb), First: at(1, from), Last: at(1, to)}})
	if err := os.Remove(down); err != nil {
		w.t.Fatal(err)
	}
}

// alerts collects the events of a runner.
func alerts(r *Runner) *[]message.Event {
	events := &[]message.Event{}
	r.Alert = func(e message.Event) { *events = append(*events, e) }
	return events
}

// restarted is the first look of a new container at the same volume.
func (w wards) restarted() []message.Event {
	w.t.Helper()
	r, _ := newRunner(w.t, newFake(w.t), 2, 2, afterLast)
	r.Store = w.store
	events := alerts(r)
	r.guard(w.t.Context())
	return *events
}

func (w wards) expect(when string, from, to uint64, since string) {
	w.t.Helper()
	events := w.restarted()
	if len(events) != 1 || events[0].Name != "changes_dropped" {
		w.t.Fatalf("%s: %+v", when, events)
	}
	if f := events[0].Facts; f["from"] != at(1, from).String() || f["to"] != at(1, to).String() || f["since"] != since {
		w.t.Errorf("%s: %v, want %s to %s since %s", when, f, at(1, from), at(1, to), since)
	}
}

// hoursAgo is a time that a file of the volume can have.
func hoursAgo(n int) time.Time { return time.Now().Add(-time.Duration(n) * time.Hour) }

// TestGapBeginsBeforeTheDrop waits hours for S3 before it gives up changes. The
// time of this decision hides the lost hours. The time of the upload hides the
// changes that waited behind a slow upload.
func TestGapBeginsBeforeTheDrop(t *testing.T) {
	w := newWards(t, testStore(t))
	complete := hoursAgo(5)
	w.arrive(4, hoursAgo(6))
	w.arrive(5, complete)
	w.drop(6, 200)
	w.expect("after hours", 6, 200, stamp(complete))
	w.drop(201, 300)
	w.expect("the gap grows", 6, 300, stamp(complete))
}

// TestFirstOpenGapStays adds later gaps of each kind, with a restart after each.
func TestFirstOpenGapStays(t *testing.T) {
	w := newWards(t, testStore(t))
	first := hoursAgo(9)
	w.arrive(5, first)
	w.drop(6, 7)
	w.arrive(8, hoursAgo(7))
	w.expect("one outage", 6, 7, stamp(first))
	w.drop(9, 10)
	w.expect("two outages", 6, 10, stamp(first))
	w.arrive(11, hoursAgo(5))
	w.arrive(14, hoursAgo(4))
	w.expect("files not seen", 6, 13, stamp(first))
	w.arrive(15, hoursAgo(3))
	if err := w.store.Verify(map[Segment]bool{at(1, 5): true, at(1, 8): true, at(1, 11): true, at(1, 14): true}, at(1, 5), at(1, 15), time.Now()); err != nil {
		t.Fatal(err)
	}
	w.expect("a lost file", 6, 15, stamp(first))
}

// TestUnknownBeginning does not invent a time.
func TestUnknownBeginning(t *testing.T) {
	w := newWards(t, testStore(t))
	w.drop(6, 7)
	w.expect("nothing arrived before", 6, 7, "unknown")

	w = newWards(t, testStore(t))
	for n := uint64(3); n <= 5; n++ {
		w.arrive(n, hoursAgo(9-int(n)))
	}
	w.drop(6, 7)
	if err := w.store.Verify(map[Segment]bool{at(1, 3): true, at(1, 5): true}, at(1, 3), at(1, 5), time.Now()); err != nil {
		t.Fatal(err)
	}
	// File 4 reached S3 before file 5, so the time of file 5 is too late.
	w.expect("an earlier file is lost", 4, 7, "unknown")

	// An older image wrote this record, without the time of the file.
	w = newWards(t, testStore(t))
	old := `{"SystemID":"` + "SYSTEM" + `","SegmentSize":1048576,"First":"` + at(1, 5).String() + `","Last":"` + at(1, 7).String() + `","LastArrival":"2026-12-24T10:00:00Z",` +
		`"Gaps":[{"From":"` + at(1, 6).String() + `","To":"` + at(1, 7).String() + `","Reason":"dropped","At":"2026-12-24T17:00:00Z"}]}`
	id, _ := json.Marshal(&Journal{SystemID: w.store.SystemID})
	var parsed struct{ SystemID string }
	if err := json.Unmarshal(id, &parsed); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.store.Path, []byte(strings.Replace(old, "SYSTEM", parsed.SystemID, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	w.expect("an old record", 6, 7, "unknown")

	// Nobody knows when the last file of the old timeline was complete.
	w = newWards(t, testStore(t))
	w.arrive(5, hoursAgo(5))
	w.arrive(6, hoursAgo(4))
	w.arrive(7, hoursAgo(3))
	if _, err := w.store.Record(Push{File: "00000002.history", History: []byte("1\t0/600028\tx\n"), At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.Record(Push{File: at(2, 6).String(), Result: refused, From: at(2, 6), To: at(2, 8), At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	events := w.restarted()
	if len(events) != 1 || events[0].Facts["from"] != at(2, 6).String() || events[0].Facts["since"] != "unknown" {
		t.Errorf("a new timeline: %+v", events)
	}
}

// TestEachOutageHasMessage tells about a second outage in the same container,
// and not about the same gap again.
func TestEachOutageHasMessage(t *testing.T) {
	w := newWards(t, testStore(t))
	first := hoursAgo(5)
	w.arrive(5, first)
	r, _ := newRunner(t, newFake(t), 2, 2, afterLast)
	r.Store = w.store
	events := alerts(r)
	for _, step := range []func(){
		func() { w.drop(6, 7) }, func() { w.drop(8, 9) }, func() { w.arrive(10, hoursAgo(3)) }, func() { w.drop(11, 12) }, func() { w.drop(13, 14) },
	} {
		step()
		r.guard(t.Context())
		r.guard(t.Context())
	}
	var ends []string
	for _, e := range *events {
		ends = append(ends, e.Facts["to"])
		if e.Facts["from"] != at(1, 6).String() || e.Facts["since"] != stamp(first) {
			t.Errorf("%v", e.Facts)
		}
	}
	if !slices.Equal(ends, []string{at(1, 7).String(), at(1, 12).String()}) {
		t.Errorf("messages up to %v", ends)
	}
}

// twoGaps has two outages before the new full backup.
func twoGaps(t *testing.T) (w wards, f fake, r *Runner, since time.Time) {
	t.Helper()
	f = newFake(t)
	f.has("", withFull3())
	r, _ = newRunner(t, f, 2, 30, hoursAgo(9))
	r.Now = func() time.Time { return afterLast }
	w, since = newWards(t, r.Store), hoursAgo(8)
	w.arrive(31, since)
	w.drop(32, 33)
	w.arrive(34, hoursAgo(6))
	w.drop(35, 36)
	for n := uint64(37); n <= 40; n++ {
		w.arrive(n, hoursAgo(2))
	}
	return w, f, r, since
}

// TestClosedRange goes from the first gap to the end of the checked backup. No
// restore can use the files between them.
func TestClosedRange(t *testing.T) {
	w, f, r, since := twoGaps(t)
	r, _ = newRunner(t, f, 2, 2, afterLast)
	r.Store = w.store
	events := alerts(r)
	f.put("verify", verifyGood)
	r.Step(t.Context())
	i := slices.IndexFunc(*events, func(e message.Event) bool { return e.Name == "gap_closed" })
	if i < 0 {
		t.Fatalf("%+v", *events)
	}
	backups := withFull3().inspect(ours).Backups
	full := backups[len(backups)-1]
	want := facts{"backup": full3, "from": at(1, 32).String(), "to": full.Last.String(), "since": stamp(since), "until": stamp(full.Stop)}
	for name, value := range want {
		if got := (*events)[i].Facts[name]; got != value {
			t.Errorf("%s is %q, want %q", name, got, value)
		}
	}
	if _, open := w.store.mustRead(t).open(); open {
		t.Error("a gap is open")
	}
}

// TestGapDuringCheck loses changes while the tool reads the new full backup. The
// backup is good, but it does not protect the newest changes.
func TestGapDuringCheck(t *testing.T) {
	w, f, r, since := twoGaps(t)
	events := alerts(r)
	f.put("verify", verifyGood)
	command, dropped := r.Tool.Command, false
	r.Tool.Command = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if slices.Contains(args, "verify") && !dropped {
			dropped = true
			w.drop(41, 42)
		}
		return command(ctx, name, args...)
	}
	r.Step(t.Context())
	if !dropped {
		t.Fatal("the tool did not check the backup")
	}
	if slices.ContainsFunc(*events, func(e message.Event) bool { return e.Name == "gap_closed" }) {
		t.Errorf("the log promises protection: %+v", *events)
	}
	w.expect("after the check", 32, 42, stamp(since))
}
