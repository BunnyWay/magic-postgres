package alerts

import (
	"strconv"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

func because(reason string) map[string]string { return map[string]string{"reason": reason} }

func TestRepeat(t *testing.T) {
	failed := event("backup_failed", message.BackupFailed, because("S3 does not answer"))
	other := event("backup_failed", message.BackupFailed, because("S3 refuses the key"))
	done := event("backup_done", message.BackupDone, nil)
	wait, arrive := event("changes_wait", message.ChangesWait, nil), event("changes_arrive", message.ChangesArrive, nil)
	missing := event("changes_missing", message.ChangesMissing, nil)
	dropped, closed := event("changes_dropped", message.ChangesDropped, nil), event("gap_closed", message.GapClosed, nil)
	type step struct {
		after time.Duration
		event message.Event
		want  bool
	}
	for name, steps := range map[string][]step{
		"a failure that continues": {
			{0, failed, true}, {time.Minute, failed, false}, {repeatAfter - 2*time.Minute, failed, false},
			{time.Minute, failed, true}, {time.Minute, failed, false},
		},
		"a new reason": {{0, failed, true}, {0, other, true}, {0, failed, false}, {0, other, false}},
		"works again": {
			{0, failed, true}, {time.Minute, failed, false}, {0, done, true}, {time.Hour, done, false}, {0, failed, true}, {0, done, true},
		},
		"works again after a long time": {{0, failed, true}, {30 * 24 * time.Hour, done, true}, {0, done, false}},
		"a normal backup":               {{0, done, false}, {time.Hour, done, false}},
		"a new full backup":             {{0, missing, true}, {0, done, true}, {0, done, false}},
		// A backup does not prove that the changes arrive.
		"two failures":         {{0, wait, true}, {0, failed, true}, {0, done, true}, {0, wait, false}, {0, arrive, true}, {0, wait, true}},
		"a gap":                {{0, dropped, true}, {0, failed, true}, {0, closed, true}, {0, done, false}, {0, dropped, true}},
		"after a restart":      {{0, closed, true}, {0, arrive, true}},
		"only in the log":      {{0, event("backups_deleted", message.BackupsDeleted, nil), false}, {0, event("deletion_off", message.DeletionOff, nil), false}},
		"a start that waits":   {{0, event("start_waits", message.BackupWaiting, nil), true}, {0, event("database_ready", message.Ready, nil), true}, {0, event("database_ready", message.Ready, nil), false}},
		"a normal start":       {{0, event("database_ready", message.Ready, nil), false}},
		"a certificate":        {{0, event("certificate_new", message.CertificateNew, nil), false}, {0, event("certificate_failed", message.CertificateKept, nil), true}, {0, event("outside_closed", message.OutsideClosed, nil), true}, {0, event("certificate_new", message.CertificateNew, nil), true}, {0, event("certificate_new", message.CertificateNew, nil), false}},
		"an event of tomorrow": {{0, event("restore_started", message.Restoring, nil), true}, {0, event("start_refused", message.VolumeInUse, nil), true}, {0, event("start_refused", message.OtherVersion, nil), true}, {0, event("start_refused", message.OtherVersion, nil), false}},
	} {
		m, at := new(memory), now
		for i, s := range steps {
			at = at.Add(s.after)
			if got := m.take(s.event, at); got != s.want {
				t.Errorf("%s, step %d, %s: got %v, want %v", name, i, s.event.Name, got, s.want)
			}
		}
	}
}

// TestRepeatReasons limits a reason that always changes, so it cannot flood the
// target or fill the memory.
func TestRepeatReasons(t *testing.T) {
	m, sent := new(memory), 0
	for i := range 1000 {
		if m.take(event("backup_failed", message.BackupFailed, because(strconv.Itoa(i))), now.Add(time.Duration(i)*time.Second)) {
			sent++
		}
	}
	if sent != mostReasons {
		t.Errorf("got %d calls, want %d", sent, mostReasons)
	}
	if !m.take(event("backup_failed", message.BackupFailed, because("new")), now.Add(repeatAfter)) {
		t.Error("a new reason must go out when an old one is old enough")
	}
	if n := len(m.sent["backup_failed"]); n > mostReasons {
		t.Errorf("the memory has %d reasons", n)
	}
}

// TestRepeatLost sends the next one of a failure that never arrived, and still
// tells that it works again.
func TestRepeatLost(t *testing.T) {
	m, e := new(memory), event("backup_failed", message.BackupFailed, nil)
	m.take(e, now)
	m.lost(e)
	if !m.take(e, now) {
		t.Error("the target never got the failure, so the next one must go out")
	}
	m.lost(e)
	if !m.take(event("backup_done", message.BackupDone, nil), now) {
		t.Error("the end of a failure must go out")
	}
	// A failure from before the end is not open again.
	m.lost(e)
	if m.take(event("backup_done", message.BackupDone, nil), now) {
		t.Error("nothing is open")
	}
}
