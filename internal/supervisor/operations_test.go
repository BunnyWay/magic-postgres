package supervisor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/alerts"
	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/control"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/settings"
)

const hookURL = "https://hooks.example.com/token-in-the-path"

// double is a webhook without a network.
type double struct {
	lock   sync.Mutex
	hidden []string
	sent   []message.Event
	// slow means that the target never answers.
	slow  bool
	ended bool
}

func (d *double) Hide(values ...string) { d.hidden = append(d.hidden, values...) }

func (d *double) Send(e message.Event) {
	d.lock.Lock()
	defer d.lock.Unlock()
	d.sent = append(d.sent, e)
}

func (d *double) Run(ctx context.Context) {
	<-ctx.Done()
	d.lock.Lock()
	defer d.lock.Unlock()
	d.ended = true
}

func (d *double) Flush(ctx context.Context) error {
	if d.slow {
		<-ctx.Done()
	}
	return ctx.Err()
}

func (d *double) Test(context.Context) (int, error) { return 204, nil }

func (d *double) names() (names []string) {
	d.lock.Lock()
	defer d.lock.Unlock()
	for _, e := range d.sent {
		names = append(names, e.Name)
	}
	return names
}

// withHook returns a supervisor whose webhook is the double.
func withHook(d *double, log *bytes.Buffer) *supervisor {
	s := &supervisor{log: log}
	s.operations.open = func(c alerts.Config) (webhook, error) {
		if c.URL != hookURL || c.Failed == nil {
			return nil, errors.New("wrong configuration")
		}
		return d, nil
	}
	return s
}

// TestEvents follows the messages of a start to the log and to the webhook.
func TestEvents(t *testing.T) {
	var log bytes.Buffer
	d := new(double)
	s := withHook(d, &log)
	end := s.operate(t.Context(), []string{"WEBHOOK_URL=" + hookURL, "S3_SECRET_KEY=key-1", "POSTGRES_PASSWORD=password-1"})
	s.say(message.BackupWaiting)
	s.say(message.Restoring, "a detail with SECRET")
	s.say(message.RestoreContinues)
	s.say(message.Restored)
	s.say(message.Ready)
	s.say(message.CertificateKept)
	s.say(message.CertificateNew)
	s.say(message.VolumeInUse)
	s.alert(message.Event{Time: time.Now(), Name: "backup_failed", Code: message.BackupFailed.Code})
	end()
	want := []string{"start_waits", "restore_started", "restore_done", "database_ready", "certificate_failed", "certificate_new", "start_refused", "backup_failed"}
	if got := d.names(); !slices.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	if !d.ended {
		t.Error("the webhook still runs")
	}
	for _, e := range d.sent {
		// The details can have any text, so they stay in the log.
		if len(e.Facts) > 0 || e.Code == "" || e.Time.IsZero() {
			t.Errorf("%+v", e)
		}
		if !strings.Contains(log.String(), `"event":"`+e.Name+`"`) {
			t.Errorf("%s is not in the log", e.Name)
		}
	}
	for _, secret := range []string{"key-1", "password-1"} {
		if !slices.Contains(d.hidden, secret) {
			t.Errorf("the webhook does not know the secret %s", secret)
		}
	}
	if strings.Contains(log.String(), "token-in-the-path") {
		t.Error("the address of the webhook is in the log")
	}
}

// TestEachRefusalIsAnEvent includes the refusals of tomorrow. The messages about
// the webhook itself must not go to the webhook.
func TestEachRefusalIsAnEvent(t *testing.T) {
	for _, m := range message.All {
		var log bytes.Buffer
		(&supervisor{log: &log}).say(m)
		event := strings.Contains(log.String(), `"event":`)
		if m.Level == message.Refusal && !event || m.Level == message.Error && !event || strings.HasPrefix(m.Code, "MP7") && event {
			t.Errorf("%s %s: event %v", m.Level, m.Code, event)
		}
	}
}

// TestSlowWebhookAtTheEnd has a target that never answers.
func TestSlowWebhookAtTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		d := &double{slow: true}
		end := withHook(d, &log).operate(t.Context(), []string{"WEBHOOK_URL=" + hookURL})
		begin := time.Now()
		end()
		if took := time.Since(begin); took != drainTime || !d.ended {
			t.Errorf("the end took %s", took)
		}
	})
}

// TestNoWebhook has no address, or one that the settings refuse. The product
// opens the webhook with its real way out.
func TestNoWebhook(t *testing.T) {
	for _, environ := range [][]string{nil, {"WEBHOOK_URL=http://example.com/"}, {"WEBHOOK_URL=https://127.0.0.1/"}, {"WEBHOOK_URL=https://localhost/"}} {
		var log bytes.Buffer
		s := &supervisor{log: &log}
		end := s.operate(t.Context(), environ)
		s.say(message.VolumeInUse)
		if s.operations.hook != nil {
			t.Errorf("%v: there is a webhook", environ)
		}
		end()
	}
	s := &supervisor{log: new(bytes.Buffer)}
	end := s.operate(t.Context(), []string{"WEBHOOK_URL=" + hookURL})
	defer end()
	if _, ok := s.operations.hook.(*alerts.Dispatcher); !ok {
		t.Errorf("the webhook is %T", s.operations.hook)
	}
}

// TestMissedEvent is in the log without the address, and makes no new event.
func TestMissedEvent(t *testing.T) {
	var log bytes.Buffer
	(&supervisor{log: &log}).missed(alerts.Failure{Reason: alerts.ReasonBroken, Event: "backup_failed", Events: 1, Tries: 6, Status: 503})
	for _, part := range []string{"WARNING MP703", "backup_failed", "503", string(alerts.ReasonBroken)} {
		if !strings.Contains(log.String(), part) {
			t.Errorf("%q is not in:\n%s", part, log.String())
		}
	}
	if strings.Contains(log.String(), `"event":`) {
		t.Error("a lost event makes a new event")
	}
}

func socketFolder(t *testing.T) string {
	t.Helper()
	parent, err := os.MkdirTemp("", "mp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(parent) })
	return filepath.Join(parent, "control")
}

// TestCommands asks from the start until the end.
func TestCommands(t *testing.T) {
	folder := socketFolder(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	s := withHook(new(double), new(bytes.Buffer))
	environ := []string{"S3_ENDPOINT=de-s3.storage.bunnycdn.com", "S3_BUCKET=zone", "S3_SECRET_KEY=x", "BACKUP_PASSPHRASE=x", "BACKUP_NAME=shop", "BACKUP_DAYS=9"}
	values, _, _ := settings.Load(environ)
	var problems []string
	if s.backup, problems = backup.New(values, environ, "/var/lib/postgresql/19/docker"); len(problems) > 0 {
		t.Fatal(problems)
	}
	s.version = "19.0"
	end := s.operate(ctx, []string{"WEBHOOK_URL=" + hookURL})
	s.listen(folder)
	ask := func(c control.Command) control.Answer {
		t.Helper()
		a, err := control.Ask(t.Context(), folder, c)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	status := func(want control.Database) {
		t.Helper()
		got := ask(control.CommandStatus).Status
		if got.Database != want || got.Taken.IsZero() || got.Backups != control.BackupsOn {
			t.Errorf("want %s, got %+v", want, got)
		}
		// Without a schedule, nothing proves a protection.
		if got.Protection() != control.ProtectionUnknown {
			t.Errorf("the protection is %s", got.Protection())
		}
		if got.Gates != (control.Gates{Restore: control.GateOn, Deletion: control.GateOn, Days: 9}) {
			t.Errorf("the gates are %+v", got.Gates)
		}
	}
	status(control.DatabaseStarting)
	s.say(message.Restoring)
	status(control.DatabaseRestoring)
	if b := ask(control.CommandBackup).Backup; b != control.BackupNotReady {
		t.Errorf("a backup during a restore: %s", b)
	}
	s.say(message.Restored)
	status(control.DatabaseStarting)
	s.operations.extensions("pg_cron 1.6, vector 0.8.1")
	s.say(message.Ready)
	status(control.DatabaseRunning)
	if got := ask(control.CommandStatus).Status; got.Postgres != "19.0" || len(got.Extensions) != 2 || got.Certificate.State != control.CertificateNone {
		t.Errorf("%+v", got)
	}
	if w := ask(control.CommandWebhook).Webhook; w.State != control.WebhookDelivered || w.Status != 204 {
		t.Errorf("%+v", w)
	}
	stop()
	for deadline := time.Now().Add(5 * time.Second); ask(control.CommandStatus).Status.Database != control.DatabaseStopping; {
		if time.Now().After(deadline) {
			t.Fatal("the status does not show the stop")
		}
	}
	// A late message does not hide the stop.
	s.say(message.Ready)
	status(control.DatabaseStopping)
	end()
	if _, err := control.Ask(t.Context(), folder, control.CommandStatus); err != control.ErrNotRunning {
		t.Errorf("after the end: %v", err)
	}
}

func TestCommandsWithoutAnything(t *testing.T) {
	folder := socketFolder(t)
	s := &supervisor{log: new(bytes.Buffer)}
	defer s.operate(t.Context(), nil)()
	s.listen(folder)
	for c, want := range map[control.Command]control.Answer{
		control.CommandBackup:  {Backup: control.BackupOff},
		control.CommandWebhook: {Webhook: &control.Webhook{State: control.WebhookOff}},
	} {
		a, err := control.Ask(t.Context(), folder, c)
		if err != nil || a.Backup != want.Backup || (want.Webhook != nil && *a.Webhook != *want.Webhook) {
			t.Errorf("%s: %+v, %v", c, a, err)
		}
	}
	if a, err := control.Ask(t.Context(), folder, control.CommandStatus); err != nil || a.Status.Protection() != control.ProtectionOff {
		t.Errorf("%+v, %v", a, err)
	}
}

// TestNoSocket shows that the database does not need the commands.
func TestNoSocket(t *testing.T) {
	var log bytes.Buffer
	s := &supervisor{log: &log}
	end := s.operate(t.Context(), nil)
	s.listen(filepath.Join(t.TempDir(), "missing", "control"))
	end()
	if !strings.Contains(log.String(), "WARNING MP702") {
		t.Errorf("log:\n%s", log.String())
	}
}

// TestWebhookSettingIsReady has no warning about a setting without an effect.
func TestWebhookSettingIsReady(t *testing.T) {
	v, problems, _ := settings.Load([]string{"WEBHOOK_URL=" + hookURL})
	if len(problems) > 0 || len(v.NotReady()) > 0 {
		t.Errorf("problems %v, not ready %v", problems, v.NotReady())
	}
}
