package image

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const (
	// smallVolume is the size of a volume that a test fills, in MB. The guard
	// keeps a quarter of such a small volume free.
	smallVolume = 480
	guarded     = smallVolume / 4

	stateFolder = Root + "/19/docker.backup"
	dropped     = "WARNING MP314"
)

// small starts the image on a small volume, and waits for the first backup.
func small(t *testing.T, s *s3.Server) *Database {
	t.Helper()
	image, _ := build(t)
	d := Start(t, Options{Volume: docker.SmallVolume(t, image, smallVolume), S3: s, Env: with(normal, "BACKUP_INTERVAL", "5s")})
	waitFor(t, d, fullDone, 1, time.Minute)
	return d
}

func root(t *testing.T, d *Database, script string) string {
	t.Helper()
	out, err := d.ExecRoot("bash", "-ec", script)
	if err != nil {
		t.Fatalf("%s: %v %s", script, err, out)
	}
	return strings.TrimSpace(out)
}

// free is the free space of the volume in MB.
func free(t *testing.T, d *Database) int {
	t.Helper()
	n, err := strconv.Atoi(root(t, d, "echo $(( $(stat -f -c '%a * %S' "+Root+") / 1048576 ))"))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// fillTo writes a file, until only some MB are free. It is the data of the
// customer.
func fillTo(t *testing.T, d *Database, megabytes int) {
	t.Helper()
	root(t, d, fmt.Sprintf("dd if=/dev/zero of=%s/filler bs=1M count=%d status=none", Root, free(t, d)-megabytes))
}

// changes writes change files, and no data. The speed is the limit of a volume
// on the platform, 10 MB/s.
func changes(t *testing.T, d *Database, megabytes int) {
	t.Helper()
	for range megabytes / 5 {
		begin := time.Now()
		d.Query("select pg_logical_emit_message(false, 'load', repeat('x', 1000000)) from generate_series(1, 5)")
		time.Sleep(time.Until(begin.Add(500 * time.Millisecond)))
	}
}

func journal(t *testing.T, d *Database) string {
	t.Helper()
	return root(t, d, "cat "+stateFolder+"/journal.json")
}

// factsOf returns the facts of the first event with a name.
func factsOf(t *testing.T, log, name string) map[string]string {
	t.Helper()
	for line := range strings.Lines(log) {
		var e message.Event
		if text, ok := strings.CutPrefix(line, "[magic] {"); ok && json.Unmarshal([]byte("{"+text), &e) == nil && e.Name == name {
			return e.Facts
		}
	}
	t.Fatalf("there is no event %s", name)
	return nil
}

// keeps expects that S3 still has all earlier files.
func keeps(t *testing.T, s *s3.Server, before map[string]string) {
	t.Helper()
	now := s.Objects()
	for key, tag := range before {
		// The tool writes its two lists again for each backup.
		if !strings.Contains(key, ".info") && now[key] != tag {
			t.Errorf("%s is gone, or it changed", key)
		}
	}
}

// brokenBackups lets the change files arrive, but no backup.
func brokenBackups() s3.Fault {
	return s3.Fault{Status: http.StatusServiceUnavailable, Match: func(r *http.Request) bool {
		return r.Method != http.MethodGet && strings.Contains(r.URL.Path, "/backup/main/2")
	}}
}

// TestLongOutage writes more changes than the volume can hold, while S3 is
// away. The database continues, the gap is visible until a new full backup is
// correct, and the old backups stay.
func TestLongOutage(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := small(t, s)
	w := write(t, d)
	waitForRows(t, w, 50)
	d.Query("select pg_switch_wal()")
	time.Sleep(3 * time.Second)
	before := s.Objects()

	fillTo(t, d, 200)
	outage := time.Now()
	s.SetFaults(s3.Outage())
	least := free(t, d)
	for range 60 {
		changes(t, d, 10)
		least = min(least, free(t, d))
	}
	waitFor(t, d, dropped, 1, 30*time.Second)
	t.Logf("the volume always had %d MB or more, and the guard begins at %d MB", least, guarded)
	waitForRows(t, w, 50)
	if least < guarded/8 {
		t.Errorf("only %d MB were free", least)
	}
	contains(t, journal(t, d), `"Reason":"dropped"`)
	contains(t, d.Logs(), `"event":"changes_dropped"`, `"event":"volume_almost_full"`)
	keeps(t, s, before)
	// The gap begins before the outage, and not when the image gave up.
	first := factsOf(t, d.Logs(), "changes_dropped")
	since, err := time.Parse(time.RFC3339, first["since"])
	if err != nil || since.After(outage) || since.Before(outage.Add(-5*time.Minute)) {
		t.Errorf("the outage began at %v, and the gap: %v", outage, first)
	}

	// S3 returns, but no backup arrives. A restart does not hide the gap.
	s.SetFaults(brokenBackups())
	waitFor(t, d, "WARNING MP313", 1, 2*time.Minute)
	d.Stop()
	old := len(d.Logs())
	d.Restart()
	w.MoveTo(d.Inside())
	for deadline := time.Now().Add(time.Minute); !strings.Contains(d.Logs()[old:], dropped); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the restart hides the gap")
		}
	}
	if again := factsOf(t, d.Logs()[old:], "changes_dropped"); again["from"] != first["from"] || again["since"] != first["since"] {
		t.Errorf("before the restart %v, and after it %v", first, again)
	}
	if got := fulls(s); len(got) != 1 || strings.Contains(d.Logs()[old:], fullDone) {
		t.Fatalf("a full backup arrived: %v", got)
	}

	s.SetFaults()
	waitFor(t, d, `"event":"gap_closed"`, 1, 3*time.Minute)
	if closed := factsOf(t, d.Logs(), "gap_closed"); closed["from"] != first["from"] || closed["since"] != first["since"] || closed["to"] <= first["to"] || closed["until"] == "" {
		t.Errorf("the gap %v is closed as %v", first, closed)
	}
	if got := fulls(s); len(got) != 2 {
		t.Errorf("full backups: %v", got)
	}
	keeps(t, s, before)
	root(t, d, "rm "+Root+"/filler")
	StandardCheck(t, d, w)
}

// TestGapWithoutRecord cannot write the record of the gap. The image then keeps
// all changes, although the volume fills.
func TestGapWithoutRecord(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := small(t, s)
	root(t, d, "chown root "+stateFolder)
	before := journal(t, d)
	fillTo(t, d, 160)
	s.SetFaults(s3.Outage())
	changes(t, d, 80)
	time.Sleep(15 * time.Second)
	if got := journal(t, d); got != before {
		t.Errorf("the record changed: %s", got)
	}
	waiting := func() int {
		n, _ := strconv.Atoi(root(t, d, "ls "+Root+"/19/docker/pg_wal/archive_status | grep -c ready || true"))
		return n
	}
	all := waiting()
	if all < 70 {
		t.Errorf("only %d change files wait", all)
	}
	contains(t, d.Logs(), "cannot record")
	if strings.Contains(d.Logs(), dropped) {
		t.Error("the log has a gap that is not in the record")
	}

	// With the record, the image gives up the files.
	root(t, d, "chown postgres "+stateFolder)
	d.Query("select pg_switch_wal()")
	waitFor(t, d, dropped, 1, 90*time.Second)
	for deadline := time.Now().Add(30 * time.Second); waiting() > 5; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d change files still wait", waiting())
		}
	}
	s.SetFaults()
	waitFor(t, d, `"event":"gap_closed"`, 1, 3*time.Minute)
	StandardCheck(t, d, nil)
}

// TestRecordOnFullVolume has no free byte. The reserved space holds the record.
func TestRecordOnFullVolume(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := small(t, s)
	fillTo(t, d, 170)
	s.SetFaults(s3.Outage())
	changes(t, d, 40)
	if strings.Contains(d.Logs(), dropped) {
		t.Fatal("the image gave up changes too early")
	}
	const reserve = stateFolder + "/journal.json.reserve"
	root(t, d, "test -s "+reserve)
	// One large step, so that the image does not see an almost full volume before.
	if out := root(t, d, "fallocate -l $(( $(stat -f -c '%a * %S' "+Root+") )) "+Root+"/filler2; dd if=/dev/zero of="+Root+"/filler3 bs=4k 2>&1 || true"); !strings.Contains(out, "No space left") {
		t.Fatalf("the volume is not full: %s", out)
	}
	waitFor(t, d, dropped, 1, 90*time.Second)
	// The image gives the reserve back for the record, or for the checkpoint.
	root(t, d, "test ! -e "+reserve)
	contains(t, journal(t, d), `"Reason":"dropped"`)
	root(t, d, "rm -f "+Root+"/filler2 "+Root+"/filler3")
	s.SetFaults()
	waitFor(t, d, `"event":"gap_closed"`, 1, 3*time.Minute)
	StandardCheck(t, d, nil)
}

// TestFullVolumeWithoutQueue is full because of the data. The changes arrive, so
// the image never gives them up.
func TestFullVolumeWithoutQueue(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := small(t, s)
	fillTo(t, d, 90)
	changes(t, d, 100)
	waitFor(t, d, `"event":"volume_almost_full"`, 1, 20*time.Second)
	time.Sleep(10 * time.Second)
	if log := d.Logs(); strings.Contains(log, dropped) || strings.Contains(log, "MP313") {
		t.Error("the image gave up changes")
	}
	if got := fulls(s); len(got) != 1 {
		t.Errorf("full backups: %v", got)
	}
	root(t, d, "rm "+Root+"/filler")
	StandardCheck(t, d, nil)
}

// TestFullVolumeWithoutBackups has only the check of the free space.
func TestFullVolumeWithoutBackups(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	n := docker.NewPublicNetwork(t)
	r := receive(t, n)
	d := Start(t, Options{Volume: docker.SmallVolume(t, image, smallVolume),
		Env:   with(normal, "BACKUPS", "off", "WEBHOOK_URL", r.url, "SSL_CERT_FILE", "/trust.pem"),
		Files: map[string][]byte{"/trust.pem": r.ca}})
	n.Join(d.Container, 2)
	const almostFull = "WARNING MP316"
	fillTo(t, d, guarded/2)
	waitFor(t, d, almostFull, 1, 20*time.Second)
	r.wait(t, "volume_almost_full", 20*time.Second)
	time.Sleep(5 * time.Second)
	if n := strings.Count(d.Logs(), almostFull); n != 1 {
		t.Errorf("%d messages for one full volume", n)
	}
	if facts := factsOf(t, d.Logs(), "volume_almost_full"); facts["waiting"] != "0" || facts["free"] == "" || facts["total"] != strconv.Itoa(smallVolume<<20) {
		t.Errorf("the facts are %v", facts)
	}

	// With free space, the message ends. So a volume that fills again is new.
	root(t, d, "rm "+Root+"/filler")
	time.Sleep(5 * time.Second)
	if n := strings.Count(d.Logs(), almostFull); n != 1 {
		t.Errorf("%d messages after the space is free", n)
	}
	fillTo(t, d, guarded/2)
	waitFor(t, d, almostFull, 2, 20*time.Second)
	root(t, d, "rm "+Root+"/filler; test ! -e "+stateFolder)
	for _, code := range []string{"MP308", "MP309", "MP311", "MP313", "MP314"} {
		if strings.Contains(d.Logs(), code) {
			t.Errorf("a part of the backups runs: %s", code)
		}
	}
	StandardCheck(t, d, nil)
}
