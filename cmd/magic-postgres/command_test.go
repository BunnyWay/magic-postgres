package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/control"
)

var at = control.Moment{Time: time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)}

// run gives one answer to a command, and returns the output and the exit code.
func run(t *testing.T, line string, a control.Answer, err error) (string, int) {
	t.Helper()
	var out bytes.Buffer
	c := console{out: &out, ask: func(_ context.Context, _ string, c control.Command) (control.Answer, error) {
		if string(c) != line {
			t.Errorf("%q asks for %q", line, c)
		}
		return a, err
	}}
	code, ok := c.run(t.Context(), strings.Fields(line))
	if !ok {
		t.Fatalf("%q is not a command", line)
	}
	return out.String(), code
}

// TestOtherArguments go to Postgres, as before.
func TestOtherArguments(t *testing.T) {
	for _, line := range []string{"postgres", "-c work_mem=9MB", "-h 127.0.0.1", "--work-mem=9MB", "postgres -c work_mem=9MB", "postgres status", "postgres help"} {
		if _, ok := (console{}).run(t.Context(), strings.Fields(line)); ok {
			t.Errorf("%q is a command", line)
		}
	}
}

// TestHelp starts nothing: the console has the exit code, and asks nobody.
func TestHelp(t *testing.T) {
	for line, want := range map[string]int{
		"help": 0, "--help": 0, "-h": 0,
		"": 2, "bash": 2, "backup": 2, "status now": 2, "backup cancel": 2, "backup now please": 2, "help SECRET": 2, "archive SECRET": 2,
	} {
		var out bytes.Buffer
		c := console{out: &out, ask: func(context.Context, string, control.Command) (control.Answer, error) {
			t.Errorf("%q asks the image", line)
			return control.Answer{}, nil
		}}
		code, ok := c.run(t.Context(), strings.Fields(line))
		if !ok || code != want || strings.Contains(out.String(), "MP712") != (want != 0) || strings.Contains(out.String(), "SECRET") {
			t.Errorf("%q: code %d, starts %v, output:\n%s", line, code, !ok, out.String())
		}
		for _, command := range []control.Command{control.CommandStatus, control.CommandBackup, control.CommandWebhook, "help", "postgres"} {
			if !strings.Contains(out.String(), "magic-postgres "+string(command)) {
				t.Errorf("%q: the help does not have %q", line, command)
			}
		}
	}
}

func TestBackupNow(t *testing.T) {
	for b, want := range map[control.Backup]struct {
		code int
		text string
	}{
		control.BackupAccepted: {0, "MP706"}, control.BackupWaiting: {0, "MP707"}, control.BackupRunning: {0, "MP707"},
		control.BackupOff: {1, "MP708"}, control.BackupTooSoon: {1, "MP708"}, control.BackupNotReady: {1, "MP708"},
		control.BackupReplica: {1, "on the primary"},
	} {
		out, code := run(t, "backup now", control.Answer{Backup: b}, nil)
		if code != want.code || !strings.Contains(out, want.text) {
			t.Errorf("%s: code %d, output:\n%s", b, code, out)
		}
		// Nobody made a backup yet.
		if strings.Contains(out, "is complete") {
			t.Errorf("%s: the output claims a result:\n%s", b, out)
		}
	}
}

func TestTestWebhook(t *testing.T) {
	for _, c := range []struct {
		w    control.Webhook
		code int
		text []string
	}{
		{control.Webhook{State: control.WebhookDelivered, Status: 204}, 0, []string{"MP709", "204"}},
		{control.Webhook{State: control.WebhookOff}, 1, []string{"MP710", "WEBHOOK_URL"}},
		{control.Webhook{State: control.WebhookFailed, Cause: control.CauseRefused, Status: 403}, 1, []string{"MP711", "403", "refuses"}},
		{control.Webhook{State: control.WebhookFailed, Cause: control.CausePrivate}, 1, []string{"MP711", "public"}},
		{control.Webhook{State: control.WebhookFailed, Cause: control.CauseOther}, 1, []string{"MP711"}},
	} {
		out, code := run(t, "test webhook", control.Answer{Webhook: &c.w}, nil)
		if code != c.code {
			t.Errorf("%+v: code %d", c.w, code)
		}
		for _, text := range c.text {
			if !strings.Contains(out, text) {
				t.Errorf("%+v: %q is not in:\n%s", c.w, text, out)
			}
		}
		if strings.Contains(out, "answer was 0") {
			t.Errorf("%+v:\n%s", c.w, out)
		}
	}
}

func TestNoAnswer(t *testing.T) {
	for _, err := range []error{control.ErrNotRunning, control.ErrNotAllowed, control.ErrNoAnswer, control.ProblemBusy, control.ProblemTimeout, control.ProblemStopping, control.ProblemFailed, fmt.Errorf("other")} {
		out, code := run(t, "status", control.Answer{}, err)
		if code != 1 || !strings.Contains(out, "MP705") {
			t.Errorf("%v: code %d, output:\n%s", err, code, out)
		}
	}
}

// protected has evidence for everything.
func protected() control.Status {
	return control.Status{
		Taken: at, Database: control.DatabaseRunning, Postgres: "19.0", Extensions: []string{"vector 0.8.1"}, Backups: control.BackupsOn,
		Place:   control.Place{Zone: "shop-zone", BackupID: "app-1"},
		Storage: control.Storage{State: control.StorageVerified, Looked: at},
		Last:    control.Last{State: control.LastGood, Backup: "20261224-030000F", Ended: at},
		Job:     control.Job{State: control.JobIdle, Next: at}, Request: control.Request{State: control.RequestNone},
		Changes: control.Changes{State: control.ChangesCurrent}, Gaps: control.Gaps{State: control.GapsNone},
		Oldest: control.Oldest{State: control.OldestKnown, Backup: "20261220-030000F", At: at},
		Owner:  control.OwnerUnknown, Certificate: control.Certificate{State: control.CertificateNone},
		Gates: control.Gates{Restore: control.GateOn, Deletion: control.GateOn, Days: 9},
	}
}

func TestStatus(t *testing.T) {
	const good = "Protected."
	for name, c := range map[string]struct {
		change func(*control.Status)
		want   []string
		not    []string
	}{
		"protected": {func(*control.Status) {}, []string{good, "2026-12-24T15:00:00Z", "running", "19.0", "vector 0.8.1", "20261224-030000F",
			"shop-zone", "app-1", "on, for backups older than BACKUP_DAYS (9)."}, []string{"AT RISK"}},
		"a gap": {func(s *control.Status) {
			s.Gaps = control.Gaps{State: control.GapsOpen, List: []control.Gap{{From: "000000010000000000000010", To: "000000010000000000000012", Since: at, Found: at, Open: true}}}
		}, []string{"AT RISK", "000000010000000000000010"}, []string{good}},
		"no history":    {func(s *control.Status) { s.History = control.HistoryWrong }, []string{"Protection     AT RISK. See MP327 in the log."}, []string{good}},
		"encrypted":     {func(s *control.Status) { s.Encryption = control.EncryptionOn }, []string{"Encryption  "}, []string{"MP324", "MP325"}},
		"not encrypted": {func(s *control.Status) { s.Encryption = control.EncryptionOff }, []string{good, "off. See MP324"}, nil},
		"known name":    {func(s *control.Status) { s.Encryption = control.EncryptionKnownName }, []string{good, "See MP325"}, nil},
		"no days":       {func(s *control.Status) { s.Gates.Days = 0 }, []string{"BACKUP_DAYS (not known)"}, nil},
		"off":           {func(s *control.Status) { *s = control.Status{Taken: at, Backups: control.BackupsOff} }, []string{"Backups are off", "MP302"}, []string{good, "AT RISK"}},
		"replica": {func(s *control.Status) {
			*s = control.Status{Taken: at, Backups: control.BackupsOff, Database: control.DatabaseRunning, Replica: true}
		}, []string{"read-only replica", "A replica makes no backups"}, []string{good, "AT RISK", "you lose all data"}},
		"nothing": {func(s *control.Status) { *s = control.Status{Taken: at} }, []string{"not known"}, []string{good, "AT RISK", "0001-01-01"}},
		"old look": {func(s *control.Status) { s.Storage.State = control.StorageStale }, []string{"not known", "too old"},
			[]string{good}},
		"approval stays": {func(s *control.Status) { s.Approval = control.ApprovalUnused }, []string{good, "Remove RESTORE_APPROVAL"}, nil},
		"approval used":  {func(s *control.Status) { s.Approval = control.ApprovalUsed }, []string{good, "Remove RESTORE_APPROVAL", "no proof"}, nil},
		"no approval":    {func(s *control.Status) { s.Approval = control.ApprovalNone }, []string{good}, []string{"RESTORE_APPROVAL"}},
		"refused request": {func(s *control.Status) {
			s.Request = control.Request{State: control.RequestRefused, Asked: at, Ended: at}
		}, []string{"refused", "log"}, nil},
	} {
		s := protected()
		c.change(&s)
		out, code := run(t, "status", control.Answer{Status: &s}, nil)
		if code != 0 {
			t.Errorf("%s: code %d", name, code)
		}
		for _, text := range c.want {
			if !strings.Contains(out, text) {
				t.Errorf("%s: %q is not in:\n%s", name, text, out)
			}
		}
		for _, text := range c.not {
			if strings.Contains(out, text) {
				t.Errorf("%s: %q is in:\n%s", name, text, out)
			}
		}
	}
}

func TestReplicaStatusUnknown(t *testing.T) {
	s := protected()
	s.Replication = &control.Replication{}
	out, code := run(t, "status", control.Answer{Status: &s}, nil)
	compact := strings.Join(strings.Fields(out), " ")
	for _, line := range []string{"Replica", "Replica lag", "Last confirmation", "Retained WAL", "WAL limit"} {
		if code != 0 || !strings.Contains(compact, line+" not known") {
			t.Errorf("%s has no evidence:\n%s", line, out)
		}
	}
}

// TestFollowingStatus: the time of the last change is no lag, and a missing value
// never looks like a good one.
func TestFollowingStatus(t *testing.T) {
	for name, c := range map[string]struct {
		f    control.Following
		want string
	}{
		"nothing": {control.Following{}, "Primary not known Replica lag not known Last replayed change not known"},
		"idle": {control.Following{Connected: new(true), Behind: new(int64(0)), Replayed: control.Moment{Time: at.Add(-time.Hour)}},
			"Primary connected Replica lag current Last replayed change 2026-12-24T14:00:00Z"},
		"behind":       {control.Following{Connected: new(true), Behind: new(int64(7))}, "Primary connected Replica lag 7 bytes"},
		"disconnected": {control.Following{Connected: new(false), Behind: new(int64(0))}, "Primary not connected Replica lag 0 bytes"},
		"outdated":     {control.Following{Connected: new(false), Outdated: true}, "Primary not connected. This replica needs a new copy. See MP527 in the log. Replica lag not known"},
	} {
		s := control.Status{Taken: at, Backups: control.BackupsOff, Database: control.DatabaseRunning, Replica: true, Following: &c.f}
		out, code := run(t, "status", control.Answer{Status: &s}, nil)
		if compact := strings.Join(strings.Fields(out), " "); code != 0 || !strings.Contains(compact, "Role read-only replica "+c.want) {
			t.Errorf("%s: %q is not in:\n%s", name, c.want, out)
		}
	}
}
