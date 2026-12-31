package operations

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/alerts"
	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/control"
	"github.com/BunnyWay/magic-postgres/internal/message"
)

var taken = time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

const (
	full  = "20261220-030000F"
	small = full + "_20261224-030000I"
)

func segment(t *testing.T, n int) backup.Segment {
	t.Helper()
	s, err := backup.ParseSegment(fmt.Sprintf("00000001%016X", n))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// healthy has evidence for everything.
func healthy() backup.Snapshot {
	return backup.Snapshot{
		Taken: taken, Look: backup.LookComplete, Looked: taken.Add(-time.Hour),
		Last:   backup.Backup{Label: small, Stop: taken.Add(-12 * time.Hour)},
		Oldest: backup.Backup{Label: full, Stop: taken.Add(-108 * time.Hour)},
		Work:   backup.WorkIdle, Next: taken.Add(12 * time.Hour),
		Uploads: backup.Uploads{Known: true}, Gaps: backup.Gaps{Proven: true},
	}
}

// answer sends a status over the real socket, with all checks of both ends.
func answer(t *testing.T, s control.Service, c control.Command) (control.Answer, error) {
	t.Helper()
	// The socket needs a short path, and a place where only this user can write.
	parent, err := os.MkdirTemp("", "mp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(parent)
	folder := filepath.Join(parent, "control")
	server, err := control.Listen(folder, s)
	if err != nil {
		t.Fatal(err)
	}
	server.Failed = func(c control.Command, err error) { t.Logf("%s: %v", c, err) }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); server.Run(ctx) }()
	defer func() { cancel(); <-done }()
	return control.Ask(t.Context(), folder, c)
}

type fixed struct {
	control.Service
	status control.Status
}

func (f fixed) Status(context.Context) (control.Status, error) { return f.status, nil }

// TestProtection never says "protected" if one part of the evidence is old or
// missing.
func TestProtection(t *testing.T) {
	gap := backup.Gap{From: segment(t, 16), To: segment(t, 18), At: taken.Add(-time.Hour)}
	closed := gap
	closed.Closed = full
	for name, c := range map[string]struct {
		change  func(*backup.Snapshot)
		want    control.Protection
		storage control.StorageState
	}{
		"healthy":      {func(*backup.Snapshot) {}, control.Protected, control.StorageVerified},
		"a closed gap": {func(s *backup.Snapshot) { s.Gaps.List = []backup.Gap{closed} }, control.Protected, control.StorageVerified},
		"a new look":   {func(s *backup.Snapshot) { s.Work = backup.WorkRunning }, control.Protected, control.StorageVerified},

		"nothing is known": {func(s *backup.Snapshot) { *s = backup.Snapshot{Taken: taken} }, control.ProtectionUnknown, control.StorageUnverified},
		"nobody looked":    {func(s *backup.Snapshot) { s.Look, s.Looked = backup.LookNone, time.Time{} }, control.ProtectionUnknown, control.StorageUnverified},
		"no time":          {func(s *backup.Snapshot) { s.Looked = time.Time{} }, control.ProtectionUnknown, control.StorageUnverified},
		"an old look":      {func(s *backup.Snapshot) { s.Looked = taken.Add(-26 * time.Hour) }, control.ProtectionUnknown, control.StorageStale},
		// The date of the newest backup in S3 is not a look.
		"an old look, a new backup": {func(s *backup.Snapshot) {
			s.Looked, s.Last.Stop = taken.Add(-26*time.Hour), taken.Add(-time.Minute)
		}, control.ProtectionUnknown, control.StorageStale},
		"a failed look":         {func(s *backup.Snapshot) { s.Look = backup.LookFailed }, control.ProtectionUnknown, control.StorageUnreadable},
		"the schedule stopped":  {func(s *backup.Snapshot) { s.Work = backup.WorkUnknown }, control.ProtectionUnknown, control.StorageVerified},
		"no queue":              {func(s *backup.Snapshot) { s.Uploads = backup.Uploads{} }, control.ProtectionUnknown, control.StorageVerified},
		"no proof of the chain": {func(s *backup.Snapshot) { s.Gaps.Proven = false }, control.ProtectionUnknown, control.StorageVerified},

		"an open gap":       {func(s *backup.Snapshot) { s.Gaps = backup.Gaps{Open: true, List: []backup.Gap{gap}} }, control.AtRisk, control.StorageVerified},
		"changes wait":      {func(s *backup.Snapshot) { s.Uploads.Late = true }, control.AtRisk, control.StorageVerified},
		"no backup":         {func(s *backup.Snapshot) { s.Last, s.Oldest = backup.Backup{}, backup.Backup{} }, control.AtRisk, control.StorageVerified},
		"the last try":      {func(s *backup.Snapshot) { s.Failed = true }, control.AtRisk, control.StorageVerified},
		"a try after a try": {func(s *backup.Snapshot) { s.Failed, s.Work = true, backup.WorkRunning }, control.AtRisk, control.StorageVerified},
		"asked after a failure": {func(s *backup.Snapshot) {
			s.Failed, s.Request = true, backup.Request{ID: 1, State: backup.RequestWaiting, Asked: taken}
		}, control.AtRisk, control.StorageVerified},
	} {
		t.Run(name, func(t *testing.T) {
			s := healthy()
			c.change(&s)
			looked := s.Looked
			var status control.Status
			fill(&status, s)
			a, err := answer(t, fixed{status: status}, control.CommandStatus)
			if err != nil {
				t.Fatal(err)
			}
			got := a.Status
			if got.Protection() != c.want || got.Storage.State != c.storage {
				t.Errorf("%s, storage %s, want %s and %s", got.Protection(), got.Storage.State, c.want, c.storage)
			}
			if !got.Storage.Looked.Equal(looked) {
				t.Errorf("the last look was at %v, and the status says %v", looked, got.Storage.Looked)
			}
		})
	}
}

func TestOff(t *testing.T) {
	base := func(context.Context) control.Status {
		// A caller cannot claim a state of the backups.
		return control.Status{Database: control.DatabaseRunning, Backups: control.BackupsOn, Last: control.Last{State: control.LastGood}}
	}
	s := New(Config{Base: base})
	a, err := answer(t, s, control.CommandStatus)
	if err != nil {
		t.Fatal(err)
	}
	if a.Status.Protection() != control.ProtectionOff || a.Status.Database != control.DatabaseRunning || a.Status.Last.State != control.LastUnknown || a.Status.Storage.State != control.StorageUnverified {
		t.Errorf("%+v", a.Status)
	}
	if a, err := answer(t, s, control.CommandBackup); err != nil || a.Backup != control.BackupOff || s.CancelBackup() {
		t.Errorf("%+v, %v", a, err)
	}
	if a, err := answer(t, s, control.CommandWebhook); err != nil || a.Webhook.State != control.WebhookOff {
		t.Errorf("%+v, %v", a, err)
	}
}

// TestReplica never asks for a backup, also if there is a schedule.
func TestReplica(t *testing.T) {
	s := New(Config{Replica: true, Backups: &backup.Desk{}, Base: func(context.Context) control.Status {
		return control.Status{Replica: true, Following: &control.Following{Outdated: true}}
	}})
	if a, err := answer(t, s, control.CommandBackup); err != nil || a.Backup != control.BackupReplica {
		t.Errorf("%+v, %v", a, err)
	}
	if a, err := answer(t, New(Config{Base: s.config.Base}), control.CommandStatus); err != nil || !a.Status.Replica || a.Status.Following == nil || !a.Status.Following.Outdated {
		t.Errorf("%+v, %v", a, err)
	}
}

func TestStatusIsACopy(t *testing.T) {
	shared := []string{"vector 0.8.1"}
	s := New(Config{Base: func(context.Context) control.Status {
		return control.Status{Extensions: shared, Encryption: control.EncryptionOff, History: control.HistoryWrong}
	}})
	got, err := s.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	shared[0] = "changed"
	if got.Extensions[0] != "vector 0.8.1" {
		t.Error("the caller can change the status later")
	}
	if got.Encryption != control.EncryptionOff {
		t.Errorf("the encryption is %q", got.Encryption)
	}
	if got.History != control.HistoryWrong {
		t.Errorf("the history is %q", got.History)
	}
}

func TestRequestBeforeTheSchedule(t *testing.T) {
	s := New(Config{Backups: new(backup.Desk)})
	if b, err := s.RequestBackup(t.Context()); b != control.BackupNotReady || err != nil {
		t.Errorf("%s, %v", b, err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.RequestBackup(ended); !errors.Is(err, context.Canceled) {
		t.Errorf("a client that left: %v", err)
	}
}

func TestWebhook(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		err    error
		want   control.Webhook
	}{
		"good":        {204, nil, control.Webhook{State: control.WebhookDelivered, Status: 204}},
		"refused":     {403, alerts.ReasonRefused, control.Webhook{State: control.WebhookFailed, Cause: control.CauseRefused, Status: 403}},
		"broken":      {503, alerts.ReasonBroken, control.Webhook{State: control.WebhookFailed, Cause: control.CauseBroken, Status: 503}},
		"redirect":    {302, alerts.ReasonRedirect, control.Webhook{State: control.WebhookFailed, Cause: control.CauseRedirect, Status: 302}},
		"no name":     {0, alerts.ReasonName, control.Webhook{State: control.WebhookFailed, Cause: control.CauseName}},
		"private":     {0, alerts.ReasonPrivate, control.Webhook{State: control.WebhookFailed, Cause: control.CausePrivate}},
		"connect":     {0, alerts.ReasonConnect, control.Webhook{State: control.WebhookFailed, Cause: control.CauseConnect}},
		"certificate": {0, alerts.ReasonCertificate, control.Webhook{State: control.WebhookFailed, Cause: control.CauseCertificate}},
		"slow":        {0, alerts.ReasonSlow, control.Webhook{State: control.WebhookFailed, Cause: control.CauseSlow}},
		"stopped":     {0, alerts.ReasonStopped, control.Webhook{State: control.WebhookFailed, Cause: control.CauseOther}},
		// A target can send any number, and an error can have any text.
		"a strange number": {999, alerts.ReasonRefused, control.Webhook{State: control.WebhookFailed, Cause: control.CauseRefused}},
		"a strange error":  {0, errors.New("https://SECRET"), control.Webhook{State: control.WebhookFailed, Cause: control.CauseOther}},
	} {
		var calls atomic.Int32
		s := New(Config{Webhook: func(context.Context) (int, error) { calls.Add(1); return c.status, c.err }})
		a, err := answer(t, s, control.CommandWebhook)
		if err != nil || *a.Webhook != c.want || calls.Load() != 1 {
			t.Errorf("%s: %+v, %v, %d calls", name, a.Webhook, err, calls.Load())
		}
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	s := New(Config{Webhook: func(context.Context) (int, error) { return 0, alerts.ReasonStopped }})
	if _, err := s.TestWebhook(ended); !errors.Is(err, context.Canceled) {
		t.Errorf("a client that left: %v", err)
	}
}

// tool answers as pgBackRest, for a place with one full backup. "backup" adds a
// small one, after the file "go" exists.
const tool = `
cd "$1"
shift 3
case $1 in
info | repo-ls) if [ -e made ]; then cat "$1-after"; else cat "$1"; fi ;;
backup)
	echo "$*" >> calls
	while [ ! -e go ]; do sleep 0.01; done
	touch made ;;
esac`

func entry(label, kind, prior string, first, last int) string {
	quoted, references := "null", "null"
	if prior != "" {
		quoted = `"` + prior + `"`
		references = "[" + quoted + "]"
	}
	at, _ := time.Parse("20060102-150405", label[max(0, strings.LastIndex(label, "_")+1):][:15])
	return fmt.Sprintf(`{"archive":{"start":"00000001%016X","stop":"00000001%016X"},"database":{"id":1,"repo-key":1},"error":false,
		"info":{"repository":{"delta":9}},"label":%q,"prior":%s,"reference":%s,"timestamp":{"start":%d,"stop":%d},"type":%q}`,
		first, last, label, quoted, references, at.Unix(), at.Unix()+60, kind)
}

func place(labels []string, entries ...string) (info, files string) {
	all := []string{`"archive/main/archive.info":{"type":"file","size":5}`, `"backup/main/backup.info":{"type":"file","size":5}`}
	for n := 2; n <= 40; n++ {
		all = append(all, fmt.Sprintf(`"archive/main/19-1/0000000100000000/00000001%016X-%040x.gz":{"type":"file","size":1}`, n, n))
	}
	for _, l := range labels {
		all = append(all, `"backup/main/`+l+`/backup.manifest":{"type":"file","size":9}`, `"backup/main/`+l+`/bundle/1":{"type":"file","size":9}`)
	}
	info = `[{"name":"main","status":{"code":0,"message":"ok"},"repo":[{"key":1,"status":{"code":0,"message":"ok"}}],
		"db":[{"id":1,"repo-key":1,"system-id":42,"version":"19"}],
		"archive":[{"database":{"id":1,"repo-key":1},"id":"19-1","min":"000000010000000000000002","max":"000000010000000000000028"}],
		"backup":[` + strings.Join(entries, ",") + `]}]`
	return info, "{" + strings.Join(all, ",") + "}"
}

// TestBackupNow goes the complete way of the operator: from the socket, over the
// real schedule, to the result in the status. Only the backup tool is a double.
func TestBackupNow(t *testing.T) {
	folder := t.TempDir()
	put := func(name, content string) {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := "20261224-010000F"
	made := old + "_20261224-145000I"
	info, files := place([]string{old}, entry(old, "full", "", 2, 3))
	put("info", info)
	put("repo-ls", files)
	info, files = place([]string{old, made}, entry(old, "full", "", 2, 3), entry(made, "incr", old, 38, 39))
	put("info-after", info)
	put("repo-ls-after", files)

	wal := t.TempDir()
	if err := os.Mkdir(filepath.Join(wal, "archive_status"), 0o700); err != nil {
		t.Fatal(err)
	}
	store := backup.Store{Path: filepath.Join(t.TempDir(), "journal.json"), SystemID: 42, SegmentSize: 1 << 20}
	for n := 2; n <= 40; n++ {
		if _, err := store.Record(backup.Push{File: segment(t, n).String(), Written: taken, At: taken}); err != nil {
			t.Fatal(err)
		}
	}
	desk := new(backup.Desk)
	r := &backup.Runner{
		Tool: backup.Tool{Config: "/unused", Command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
			return exec.CommandContext(ctx, "sh", append([]string{"-c", tool, name, folder}, args...)...)
		}},
		Store: store, Want: backup.Want{SystemID: 42, Major: "19", SegmentSize: 1 << 20}, WAL: wal, Days: 14,
		Report: func(message.Message, ...string) {}, Now: func() time.Time { return taken },
		Every: 10 * time.Millisecond, Arrival: time.Second, Desk: desk,
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	defer func() { cancel(); <-done }()

	s := New(Config{Backups: desk})
	ask := func(c control.Command) control.Answer {
		t.Helper()
		a, err := answer(t, s, c)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	until := func(want control.RequestState) *control.Status {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			a := ask(control.CommandStatus)
			if a.Status.Request.State == want && a.Status.Storage.State == control.StorageVerified {
				return a.Status
			}
			if time.Now().After(deadline) {
				t.Fatalf("no %s: %+v", want, a.Status)
			}
		}
	}
	if s := until(control.RequestNone); s.Protection() != control.Protected || s.Last.Backup != old {
		t.Errorf("before the request: %s, %+v", s.Protection(), s)
	}
	if b := ask(control.CommandBackup).Backup; b != control.BackupAccepted {
		t.Fatalf("the answer is %s", b)
	}
	// "accepted" is not "done", and the status says so.
	if s := until(control.RequestRunning); !s.Request.Ran || s.Request.Backup != "" || s.Last.Backup != old || s.Job.State != control.JobRunning {
		t.Errorf("during the backup: %+v", s)
	}
	if b := ask(control.CommandBackup).Backup; b != control.BackupRunning || s.CancelBackup() {
		t.Errorf("during the backup, the answer is %s", b)
	}
	put("go", "")
	if s := until(control.RequestDone); s.Request.Backup != made || s.Last.Backup != made || s.Oldest.Backup != old || s.Protection() != control.Protected {
		t.Errorf("after the backup: %s, %+v", s.Protection(), s)
	}
	if b := ask(control.CommandBackup).Backup; b != control.BackupTooSoon {
		t.Errorf("after the backup, the answer is %s", b)
	}
	calls, _ := os.ReadFile(filepath.Join(folder, "calls"))
	if got := strings.Fields(string(calls)); !slices.Equal(got, []string{"backup", "--type=incr"}) {
		t.Errorf("calls: %q", calls)
	}
}
