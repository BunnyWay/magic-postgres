package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/control"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/server"
)

// console runs the commands of the administrator. It only asks the image that
// runs in this container, so it needs no setting and reads no secret.
type console struct {
	out io.Writer
	ask func(ctx context.Context, folder string, c control.Command) (control.Answer, error)
}

const help = `Commands for the console, as the user root:
  magic-postgres status        Shows the database and the backups.
  magic-postgres backup now    Asks for a backup.
  magic-postgres test webhook  Sends a test event to the webhook.
  magic-postgres help          Shows this text.

The container itself runs: magic-postgres postgres [options of Postgres]
`

// starts tells if the arguments are the start of the container. As in the
// official image, options without the word "postgres" are for Postgres too.
func starts(args []string) bool {
	return len(args) > 0 && (args[0] == "postgres" || strings.HasPrefix(args[0], "-"))
}

// run is not ok if the arguments start the container. Only then can the caller
// start something. The exit code is 0 if the command had the effect that the
// administrator wants, and 2 if there is no such command.
func (c console) run(ctx context.Context, args []string) (code int, ok bool) {
	if len(args) == 1 && slices.Contains([]string{"help", "--help", "-h"}, args[0]) {
		io.WriteString(c.out, help)
		return 0, true
	}
	if starts(args) {
		return 0, false
	}
	command, ok := control.Parse(args)
	if !ok {
		// The arguments can have a secret, so the text does not repeat them.
		c.say(message.CommandUnknown)
		io.WriteString(c.out, help)
		return 2, true
	}
	a, err := c.ask(ctx, filepath.Join(server.Folder, "control"), command)
	switch {
	case err != nil:
		c.say(message.NoAnswer, noAnswer(err))
		return 1, true
	case command == control.CommandBackup:
		return c.backup(a.Backup), true
	case command == control.CommandWebhook:
		return c.webhook(*a.Webhook), true
	}
	c.status(*a.Status)
	return 0, true
}

func (c console) say(m message.Message, details ...string) { io.WriteString(c.out, m.Text(details...)) }

func noAnswer(err error) string {
	switch {
	case errors.Is(err, control.ErrNotRunning):
		return "The image does not run in this container, or it is not ready for commands."
	case errors.Is(err, control.ErrNotAllowed):
		return "Only the user root can use the commands."
	case errors.Is(err, control.ProblemBusy):
		return "The image is busy with other commands."
	case errors.Is(err, control.ProblemTimeout), errors.Is(err, context.DeadlineExceeded):
		return "The image did not answer in time. The command can still have an effect."
	case errors.Is(err, control.ProblemStopping):
		return "The container stops."
	}
	return "The answer of the image is not correct. The command can still have an effect."
}

func (c console) backup(b control.Backup) (code int) {
	switch b {
	case control.BackupAccepted:
		c.say(message.BackupAccepted)
		return 0
	case control.BackupWaiting, control.BackupRunning:
		c.say(message.BackupAsked)
		return 0
	case control.BackupOff:
		c.say(message.BackupNotNow, "Backups are off. Set the three S3 settings.")
	case control.BackupReplica:
		c.say(message.BackupNotNow, "This database is a read-only replica. Run the command on the primary, which makes the backups.")
	case control.BackupTooSoon:
		c.say(message.BackupNotNow, "The last request ended a short time ago. Wait up to 10 minutes.")
	default:
		c.say(message.BackupNotNow, "The database does not run yet, or it stops. Wait for the message MP201.")
	}
	return 1
}

var causes = map[control.Cause]string{
	control.CauseName:        "The image does not find the host name.",
	control.CausePrivate:     "The address is not on the public internet.",
	control.CauseConnect:     "The image cannot connect.",
	control.CauseCertificate: "The certificate is not valid.",
	control.CauseSlow:        "There was no answer in time.",
	control.CauseRedirect:    "The webhook sends a redirect. Use the final address.",
	control.CauseRefused:     "The webhook refuses the call. Look at the address and its token.",
	control.CauseBroken:      "The webhook reports a problem of its own.",
}

func (c console) webhook(w control.Webhook) (code int) {
	var details []string
	if w.State == control.WebhookFailed {
		text, known := causes[w.Cause]
		if !known {
			text = "The reason is not known."
		}
		details = append(details, text)
	}
	if w.Status != 0 {
		details = append(details, fmt.Sprintf("The answer was %d.", w.Status))
	}
	switch w.State {
	case control.WebhookDelivered:
		c.say(message.WebhookWorks, details...)
		return 0
	case control.WebhookOff:
		c.say(message.WebhookOff)
	default:
		c.say(message.WebhookFails, details...)
	}
	return 1
}

func moment(m control.Moment) string {
	if m.IsZero() {
		return "a time that is not known"
	}
	return m.UTC().Format(time.RFC3339)
}

const notKnown = "not known"

// or replaces a value that says nothing.
func or[T ~string](v T, words map[T]string) string {
	if text, ok := words[v]; ok {
		return text
	}
	return notKnown
}

// link describes the connection between a primary and its replica.
func link(connected *bool, behind *int64) (state, lag string) {
	state, lag = notKnown, notKnown
	if connected != nil {
		state = "not connected"
		if *connected {
			state = "connected"
		}
	}
	if behind != nil {
		lag = fmt.Sprintf("%d bytes", *behind)
		if *behind == 0 && connected != nil && *connected {
			lag = "current"
		}
	}
	return state, lag
}

func following(f *control.Following, line func(name, format string, args ...any)) {
	state, lag := link(f.Connected, f.Behind)
	if f.Outdated {
		state = "not connected. This replica needs a new copy. See MP527 in the log."
	}
	replayed := notKnown
	if !f.Replayed.IsZero() {
		replayed = moment(f.Replayed)
	}
	line("Primary", "%s", state)
	line("Replica lag", "%s", lag)
	line("Last replayed change", "%s", replayed)
}

func replication(r *control.Replication, line func(name, format string, args ...any)) {
	state, lag := link(r.Connected, r.Behind)
	confirmed, retained, limit := notKnown, notKnown, notKnown
	if !r.Confirmed.IsZero() {
		confirmed = moment(r.Confirmed)
	}
	if r.Retained != nil {
		retained = fmt.Sprintf("%d bytes", *r.Retained)
	}
	if r.Limit > 0 {
		limit = fmt.Sprintf("%d bytes", r.Limit)
	}
	line("Replica", "%s", state)
	line("Replica lag", "%s", lag)
	line("Last confirmation", "%s", confirmed)
	line("Retained WAL", "%s", retained)
	line("WAL limit", "%s", limit)
}

// status shows only what the image can prove. A missing part is "not known", and
// never looks like a good one.
func (c console) status(s control.Status) {
	w := tabwriter.NewWriter(c.out, 0, 0, 2, ' ', 0)
	defer w.Flush()
	line := func(name, format string, args ...any) {
		fmt.Fprintf(w, "%s\t%s\n", name, fmt.Sprintf(format, args...))
	}
	line("Time", "%s", moment(s.Taken))
	line("Database", "%s", or(s.Database, map[control.Database]string{
		control.DatabaseStarting: "starting", control.DatabaseRestoring: "restoring a backup",
		control.DatabaseRunning: "running", control.DatabaseStopping: "stopping",
	}))
	line("Postgres", "%s", known(s.Postgres))
	if s.Replica {
		line("Role", "read-only replica")
	}
	if len(s.Extensions) > 0 {
		line("Extensions", "%s", strings.Join(s.Extensions, ", "))
	}
	if s.Replication != nil {
		replication(s.Replication, line)
	}
	if s.Following != nil {
		following(s.Following, line)
	}
	risk := "AT RISK. Read the lines below, and the log."
	if s.History == control.HistoryWrong {
		risk = "AT RISK. See MP327 in the log. Read the lines below too."
	}
	off := "Backups are off. If you lose the volume, you lose all data. See MP302 in the log."
	if s.Replica {
		off = "A replica makes no backups. See the status of the primary."
	}
	line("Protection", "%s", or(s.Protection(), map[control.Protection]string{
		control.Protected:         "Protected. S3 has your changes, except those of the last BACKUP_INTERVAL.",
		control.AtRisk:            risk,
		control.ProtectionOff:     off,
		control.ProtectionUnknown: "not known, because a part of the evidence is missing",
	}))
	if s.Backups != control.BackupsOff {
		c.backups(s, line)
	}
	if s.Approval != control.ApprovalNone {
		line("Approval", "%s", or(s.Approval, map[control.Approval]string{
			control.ApprovalUnused: "in the settings, but without an effect. Remove RESTORE_APPROVAL.",
			control.ApprovalUsed:   "used at this start. It is no proof that the old instance stopped. Remove RESTORE_APPROVAL.",
		}))
	}
	switch s.Certificate.State {
	case control.CertificateNone:
		line("Certificate", "none")
	case control.CertificateSelfSigned, control.CertificatePublic, control.CertificatePrivate:
		line("Certificate", "%s, until %s", strings.ReplaceAll(string(s.Certificate.State), "_", " "), moment(s.Certificate.Ends))
		line("Fingerprint", "%s", known(s.Certificate.Fingerprint))
	default:
		line("Certificate", notKnown)
	}
	line("Owner", "%s", or(s.Owner, map[control.Owner]string{
		control.OwnerNone: "none", control.OwnerSelf: "this instance", control.OwnerOther: "a different instance",
	}))
}

func known(v string) string {
	if v == "" || v == "unknown" {
		return notKnown
	}
	return v
}

func (c console) backups(s control.Status, line func(name, format string, args ...any)) {
	line("Storage zone", "%s", known(s.Place.Zone))
	line("Backup ID", "%s", known(s.Place.BackupID))
	line("Encryption", "%s", or(s.Encryption, map[control.Encryption]string{
		control.EncryptionOn: "on", control.EncryptionOff: "off. See MP324 in the log.",
		control.EncryptionKnownName: "on, but the passphrase is the name of a secret. See MP325 in the log.",
	}))
	switch looked := moment(s.Storage.Looked); s.Storage.State {
	case control.StorageVerified:
		line("S3", "the image read the backups at %s", looked)
	case control.StorageStale:
		line("S3", "the last look is too old: %s", looked)
	case control.StorageUnreadable:
		line("S3", "the last look failed")
	default:
		line("S3", "the image did not read the backups yet")
	}
	switch s.Last.State {
	case control.LastGood:
		line("Last backup", "%s, from %s", s.Last.Backup, moment(s.Last.Ended))
	case control.LastNone:
		line("Last backup", "none")
	default:
		line("Last backup", notKnown)
	}
	job := or(s.Job.State, map[control.JobState]string{
		control.JobIdle: "waits", control.JobWaiting: "has a request", control.JobRunning: "works now", control.JobFailed: "waits",
	})
	if s.Job.Failed {
		job += ", and the last try failed"
	}
	if !s.Job.Next.IsZero() {
		job += ", next step at " + moment(s.Job.Next)
	}
	line("Schedule", "%s", job)
	switch q := s.Request; q.State {
	case control.RequestNone:
	case control.RequestWaiting:
		line("Your request", "waits since %s", moment(q.Asked))
	case control.RequestRunning:
		line("Your request", "the backup runs now")
	case control.RequestDone:
		line("Your request", "done at %s: %s", moment(q.Ended), q.Backup)
	case control.RequestFailed, control.RequestRefused, control.RequestCancelled, control.RequestStopped:
		line("Your request", "%s at %s. The log has the reason.", string(q.State), moment(q.Ended))
	default:
		line("Your request", notKnown)
	}
	switch s.Changes.State {
	case control.ChangesCurrent:
		line("Changes", "%d files wait for S3", s.Changes.Files)
	case control.ChangesLate:
		line("Changes", "%d files wait too long for S3, the oldest since %s", s.Changes.Files, moment(s.Changes.Oldest))
	default:
		line("Changes", notKnown)
	}
	line("Gaps", "%s", or(s.Gaps.State, map[control.GapsState]string{
		control.GapsNone: "none", control.GapsClosed: "closed. You cannot restore a moment inside a gap.",
		control.GapsOpen: "OPEN. If you lose the volume, you lose the changes since the gap.",
	}))
	if s.Gaps.More > 0 {
		line("", "%d older gaps", s.Gaps.More)
	}
	for _, g := range s.Gaps.List {
		state := "closed"
		if g.Open {
			state = "open"
		}
		line("", "%s: %s to %s, since %s", state, g.From, g.To, moment(g.Since))
	}
	switch s.Oldest.State {
	case control.OldestKnown:
		line("Oldest moment", "%s, with the backup %s", moment(s.Oldest.At), s.Oldest.Backup)
	case control.OldestNone:
		line("Oldest moment", "none")
	default:
		line("Oldest moment", notKnown)
	}
	line("Restore", "%s", or(s.Gates.Restore, map[control.Gate]string{control.GateOn: "on"}))
	days := notKnown
	if s.Gates.Days > 0 {
		days = strconv.Itoa(s.Gates.Days)
	}
	line("Deletion", "%s", or(s.Gates.Deletion, map[control.Gate]string{
		control.GateOn: "on, for backups older than BACKUP_DAYS (" + days + "). MP318 in the log tells if old ones stay.", control.GateOff: "off",
	}))
}
