package supervisor

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/alerts"
	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/control"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/operations"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// drainTime is how long the end of the image waits for the last events. Postgres
// already stopped then, so a slow webhook has no effect on the data.
const drainTime = 5 * time.Second

// controlFolder has the socket for the commands. Postgres cannot enter it.
var controlFolder = filepath.Join(server.Folder, "control")

// webhook is the part of alerts.Dispatcher that this package uses.
type webhook interface {
	Hide(values ...string)
	Send(message.Event)
	Run(context.Context)
	Flush(context.Context) error
	Test(context.Context) (status int, err error)
}

// desk connects the image with its administrator: with the commands in the
// console, and with the webhook. A problem here never stops the database.
type desk struct {
	// open replaces the real webhook in the tests of this package. Nothing else
	// can set it.
	open func(alerts.Config) (webhook, error)
	// hook is nil without an address.
	hook webhook
	// backups is the way to the one schedule.
	backups backup.Desk
	// unlisten ends the commands.
	unlisten func()

	// lock protects the rest.
	lock  sync.Mutex
	known control.Status
	// certificate is nil if Postgres uses no TLS.
	certificate func() tlsconfig.State
}

// signal is what a message means for a program. An empty part means nothing.
type signal struct {
	event    string
	database control.Database
}

// signals has the messages that are also events. Every refusal is one too. The
// events of the backups have facts, so they come from the backups. A message
// about the webhook must not be here, because it could cause itself.
var signals = map[string]signal{
	message.ReplicaLost.Code:   {"replica_wal_limit", ""},
	message.ReplicaLow.Code:    {"replica_low_space", ""},
	message.Ready.Code:         {"database_ready", control.DatabaseRunning},
	message.BackupWaiting.Code: {"start_waits", ""},
	message.ReplicaReady.Code:  {"database_ready", control.DatabaseRunning},
	message.ReplicaWaits.Code:  {"start_waits", ""},

	message.ReplicaOffline.Code:       {"replica_disconnected", ""},
	message.ReplicaAway.Code:          {"replica_disconnected", ""},
	message.ReplicaOutdated.Code:      {"replica_outdated", ""},
	message.ReplicaBehindSetting.Code: {"replica_setting", ""},

	message.Restoring.Code:        {"restore_started", control.DatabaseRestoring},
	message.Restored.Code:         {"restore_done", control.DatabaseStarting},
	message.RestoreStopped.Code:   {"restore_stopped", ""},
	message.RestoreFailed.Code:    {"restore_failed", ""},
	message.RestoreUnsettled.Code: {"restore_failed", ""},
	message.RestoreGap.Code:       {"restore_failed", ""},

	message.ReplicaStopped.Code:    {"replica_stopped", control.DatabaseStopping},
	message.StoppedAlone.Code:      {"database_stopped", ""},
	message.StartFailed.Code:       {"start_failed", ""},
	message.CreateFailed.Code:      {"start_failed", ""},
	message.BackupsImpossible.Code: {"start_failed", ""},
	message.PasswordNotSet.Code:    {"start_failed", ""},
	message.ReplicaCopyFailed.Code: {"start_failed", ""},
	message.ReplicaUser.Code:       {"start_failed", ""},
	message.ReplicaSetting.Code:    {"start_failed", ""},
	message.ReplicaNoSpace.Code:    {"start_failed", ""},

	message.CertificateKept.Code: {"certificate_failed", ""},
	message.OutsideClosed.Code:   {"outside_closed", ""},
	message.CertificateNew.Code:  {"certificate_new", ""},

	message.CertificateFailed.Code: {"certificate_failed", ""},
}

// operate starts the webhook. It comes first, so that a refusal is an event too.
// The answer ends the commands and the webhook, after everything else.
func (s *supervisor) operate(ctx context.Context, environ []string) (end func()) {
	o := &s.operations
	o.set(control.DatabaseStarting)
	forget := context.AfterFunc(ctx, func() { o.set(control.DatabaseStopping) })
	drain := func() {}
	// The settings report a wrong address, with all other problems.
	if v, _, _ := settings.Load(environ); v.Get(settings.WebhookURL) != "" {
		open := o.open
		if open == nil {
			open = func(c alerts.Config) (webhook, error) { return alerts.New(c) }
		}
		if hook, err := open(alerts.Config{URL: v.Get(settings.WebhookURL), Failed: s.missed}); err == nil {
			for _, setting := range settings.All {
				if setting.Secret {
					hook.Hide(v.Get(setting.Name))
				}
			}
			o.hook, drain = hook, run(hook)
		}
	}
	return func() {
		forget()
		if o.unlisten != nil {
			o.unlisten()
		}
		drain()
	}
}

// run sends the events until the answer ends it, with a limit.
func run(hook webhook) (drain func()) {
	// Not the context of the container: the last events come after its end.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hook.Run(ctx)
	}()
	return func() {
		limited, stop := context.WithTimeout(context.Background(), drainTime)
		defer stop()
		// The webhook itself reports the events that remain.
		_ = hook.Flush(limited)
		cancel()
		<-done
	}
}

// missed reports events that did not reach the webhook. It has no address.
func (s *supervisor) missed(f alerts.Failure) {
	facts := []string{reason(f.Reason)}
	if f.Event != "" {
		facts = append(facts, "The event is "+f.Event+".")
	}
	if f.Events > 1 {
		facts = append(facts, fmt.Sprintf("%d events are lost.", f.Events))
	}
	if f.Status != 0 {
		facts = append(facts, fmt.Sprintf("The last answer was %d, after %d calls.", f.Status, f.Tries))
	}
	s.say(message.WebhookMissed, facts...)
}

// notice makes an event from a message, and updates the status. The details of
// the message stay in the log, because they can have any text.
func (s *supervisor) notice(m message.Message) {
	is, known := signals[m.Code]
	if !known && m.Level == message.Refusal {
		is.event = "start_refused"
	}
	if is.database == control.DatabaseRunning {
		s.ready()
	}
	if is.database != "" {
		s.operations.set(is.database)
	}
	if is.event != "" {
		s.alert(message.Event{Time: time.Now().UTC(), Name: is.event, Code: m.Code, Level: m.Level, What: m.What})
	}
}

// ready keeps what the status shows about a running database.
func (s *supervisor) ready() {
	o := &s.operations
	o.lock.Lock()
	defer o.lock.Unlock()
	o.known.Postgres = s.version
	if s.backup != nil {
		o.known.Encryption = encryptions[s.backup.Encryption()]
		o.known.History = control.HistoryComplete
		if s.backup.HistoriesWrong() {
			o.known.History = control.HistoryWrong
		}
	}
	o.known.Certificate.State = control.CertificateNone
	if s.server != nil && s.server.TLS.File != "" {
		o.certificate = s.outside.manager.State
	}
}

// set changes the state of the database. Nothing comes after a stop.
func (o *desk) set(d control.Database) {
	o.lock.Lock()
	defer o.lock.Unlock()
	if o.known.Database != control.DatabaseStopping {
		o.known.Database = d
	}
}

// approval keeps what this start did with the approval in the settings.
func (o *desk) approval(a control.Approval) {
	o.lock.Lock()
	defer o.lock.Unlock()
	o.known.Approval = a
}

// extensions keeps the list from the summary of the start.
func (o *desk) extensions(list string) {
	o.lock.Lock()
	defer o.lock.Unlock()
	o.known.Extensions = strings.Split(list, ", ")
}

// send gives an event to the webhook, if there is one. It never waits.
func (o *desk) send(e message.Event) {
	if o.hook != nil {
		o.hook.Send(e)
	}
}

// hide keeps a secret that is not in the settings out of the webhook.
func (o *desk) hide(secret string) {
	if o.hook != nil {
		o.hook.Hide(secret)
	}
}

var encryptions = map[backup.Encryption]control.Encryption{
	backup.NotEncrypted: control.EncryptionOff, backup.Encrypted: control.EncryptionOn, backup.EncryptedWithName: control.EncryptionKnownName,
}

var certificates = map[tlsconfig.Trust]control.CertificateState{
	tlsconfig.TrustPinned:  control.CertificateSelfSigned,
	tlsconfig.TrustPublic:  control.CertificatePublic,
	tlsconfig.TrustPrivate: control.CertificatePrivate,
}

// status has the parts that are not about the backups.
func (o *desk) status(context.Context) control.Status {
	o.lock.Lock()
	known, certificate := o.known, o.certificate
	o.lock.Unlock()
	if certificate != nil {
		now := certificate()
		known.Certificate = control.Certificate{State: certificates[now.Trust], Ends: control.Moment{Time: now.Ends}, Fingerprint: now.Fingerprint}
	}
	return known
}

// listen accepts the commands of the administrator. It works before a restore,
// because a restore can take hours. A backup is only possible later.
func (s *supervisor) listen(folder string) {
	o := &s.operations
	// The schedule of the backups always deletes old ones.
	gates := control.Gates{Restore: control.GateOn, Deletion: control.GateOff}
	var place control.Place
	if s.backup != nil {
		gates.Deletion, gates.Days = control.GateOn, s.backup.Days()
		place.Zone, place.BackupID = s.backup.Names()
	}
	o.lock.Lock()
	o.known.Gates, o.known.Place, o.known.Replica = gates, place, s.replica
	if !s.replica && s.values.IsSet(settings.ReplicaPassword) {
		o.known.Replication = &control.Replication{}
	}
	if s.replica {
		o.known.Following = &control.Following{}
	}
	o.lock.Unlock()
	o.approval(control.ApprovalNone)
	if s.values.IsSet(settings.RestoreApproval) {
		o.approval(control.ApprovalUnused)
	}
	c := operations.Config{Base: o.status, Replica: s.replica}
	if s.backup != nil {
		c.Backups = &o.backups
	}
	if o.hook != nil {
		c.Webhook = o.hook.Test
	}
	commands, err := control.Listen(folder, operations.New(c))
	if err != nil {
		s.say(message.CommandsOff, reason(err))
		return
	}
	// The error can have a secret.
	commands.Failed = func(c control.Command, _ error) {
		s.say(message.CommandFailed, "The command is `"+string(c)+"`.")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		commands.Run(ctx)
	}()
	o.unlisten = func() {
		cancel()
		<-done
	}
}
