// Package control lets the administrator ask the running image from the console
// of the container: for the status, for a backup now, and for a test of the
// webhook.
//
// It uses a Unix socket that only the user of the image can reach, which is
// root. Postgres and the users of the database cannot. The package makes no
// backup and no call itself: a Service does the work.
//
// It does not know the other parts of the image, and it has no text for the
// customer.
package control

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// Service does the work. All methods can run in parallel, and must end when
// their context ends. Their errors go only to Server.Failed.
type Service interface {
	// Status returns a copy that nobody changes later. It must use what the image
	// already knows, and must not look at S3.
	Status(context.Context) (Status, error)
	// RequestBackup gives the request to the schedule, and does not wait for the
	// backup. After BackupAccepted, the end of the context changes nothing.
	RequestBackup(context.Context) (Backup, error)
	// TestWebhook makes one call. The server never runs two at the same time.
	TestWebhook(context.Context) (Webhook, error)
}

// Command is the complete text that the administrator writes.
type Command string

const (
	CommandStatus  Command = "status"
	CommandBackup  Command = "backup now"
	CommandWebhook Command = "test webhook"
)

// Parse finds the command in the arguments of the program.
func Parse(args []string) (Command, bool) {
	c := Command(strings.Join(args, " "))
	return c, slices.Contains([]Command{CommandStatus, CommandBackup, CommandWebhook}, c)
}

// Backup is the answer to a request for a backup.
type Backup string

const (
	// BackupAccepted means that the schedule has the request. It says nothing
	// about the result of the backup: see Status.Request.
	BackupAccepted Backup = "accepted"
	// BackupWaiting means that an earlier request waits, so this one adds nothing.
	BackupWaiting Backup = "already_waiting"
	BackupRunning Backup = "already_running"
	BackupOff     Backup = "backups_off"
	// BackupReplica means that only the primary makes backups.
	BackupReplica Backup = "replica"
	// BackupTooSoon means that the last request ended a short time ago.
	BackupTooSoon Backup = "too_soon"
	// BackupNotReady means that no schedule works now, for example before the
	// database runs.
	BackupNotReady Backup = "not_ready"
)

var backups = []Backup{BackupAccepted, BackupWaiting, BackupRunning, BackupOff, BackupReplica, BackupTooSoon, BackupNotReady}

// Webhook is the result of one test call. It never has the address, or a text
// from the target.
type Webhook struct {
	State WebhookState `json:"state"`
	// Cause is only for WebhookFailed.
	Cause Cause `json:"cause,omitempty"`
	// Status is the HTTP status, if there was an answer.
	Status int `json:"status,omitempty"`
}

type WebhookState string

const (
	// WebhookOff means that there is no address.
	WebhookOff       WebhookState = "off"
	WebhookDelivered WebhookState = "delivered"
	WebhookFailed    WebhookState = "failed"
)

// Cause tells why a test call failed.
type Cause string

const (
	CauseName        Cause = "name_not_found"
	CausePrivate     Cause = "address_not_public"
	CauseConnect     Cause = "no_connection"
	CauseCertificate Cause = "certificate_not_valid"
	CauseSlow        Cause = "no_answer_in_time"
	CauseRedirect    Cause = "redirect"
	CauseRefused     Cause = "refused"
	CauseBroken      Cause = "problem_of_the_target"
	CauseOther       Cause = "other"
)

var causes = []Cause{CauseName, CausePrivate, CauseConnect, CauseCertificate, CauseSlow, CauseRedirect, CauseRefused, CauseBroken, CauseOther}

// Problem is the reason for an answer without a result.
type Problem string

const (
	ProblemRequest Problem = "wrong_request"
	// ProblemBusy means that nothing happened.
	ProblemBusy Problem = "busy"
	// ProblemTimeout and ProblemStopping do not tell if the command had an effect.
	ProblemTimeout  Problem = "timeout"
	ProblemStopping Problem = "stopping"
	// ProblemFailed means that the image has the reason, but does not send it.
	ProblemFailed Problem = "failed"
)

func (p Problem) Error() string { return "control: the image answers: " + string(p) }

// Answer has one part: the one of the command, or a problem.
type Answer struct {
	Problem Problem  `json:"problem,omitempty"`
	Status  *Status  `json:"status,omitempty"`
	Backup  Backup   `json:"backup,omitempty"`
	Webhook *Webhook `json:"webhook,omitempty"`
}

var errAnswer = errors.New("control: the answer is not correct")

func (w Webhook) check() error {
	delivered := w.Status >= 200 && w.Status < 300
	if w == (Webhook{State: WebhookOff}) || w == (Webhook{State: WebhookDelivered, Status: w.Status}) && delivered ||
		w.State == WebhookFailed && slices.Contains(causes, w.Cause) && !delivered && (w.Status == 0 || w.Status >= 100 && w.Status < 600) {
		return nil
	}
	return errAnswer
}

// check runs on both ends. The result of a command must be the only part.
func (a Answer) check(c Command) error {
	switch {
	case a.Problem != "":
		return nil
	case c == CommandStatus && a == (Answer{Status: a.Status}) && a.Status != nil:
		return a.Status.settle()
	case c == CommandBackup && a == (Answer{Backup: a.Backup}) && slices.Contains(backups, a.Backup):
		return nil
	case c == CommandWebhook && a == (Answer{Webhook: a.Webhook}) && a.Webhook != nil:
		return a.Webhook.check()
	}
	return errAnswer
}
