// Package operations connects the commands of the administrator with the parts
// that do the work: the schedule of the backups, and the webhook.
//
// It is the only part that knows both sides. It decides nothing about a backup,
// and it reads no secret.
package operations

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/alerts"
	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/control"
)

// Config has the parts of the image.
type Config struct {
	// Backups is the desk of the schedule. It is nil if backups are off.
	Backups *backup.Desk
	// Replica tells that only the primary makes backups.
	Replica bool
	// Webhook makes one test call: the method Test of the dispatcher. It is nil
	// if there is no address.
	Webhook func(context.Context) (status int, err error)
	// Base gives the parts of the status that are not about backups. It can be
	// nil, and a part that it does not know stays empty. It can run in parallel.
	Base func(context.Context) control.Status
}

// Service does the work for the control server.
type Service struct{ config Config }

var _ control.Service = (*Service)(nil)

func New(c Config) *Service { return &Service{c} }

// Status never looks at S3. The control server removes each claim that has no
// evidence, or only old evidence.
func (s *Service) Status(ctx context.Context) (control.Status, error) {
	var known, all control.Status
	if s.config.Base != nil {
		known = s.config.Base(ctx)
	}
	all = control.Status{
		Taken: control.Moment{Time: time.Now()}, Database: known.Database, Postgres: known.Postgres, Replica: known.Replica,
		Extensions: slices.Clone(known.Extensions), Owner: known.Owner, Certificate: known.Certificate,
		Gates: known.Gates, Approval: known.Approval, Place: known.Place, Encryption: known.Encryption, History: known.History,
		Backups: control.BackupsOff, Replication: known.Replication, Following: known.Following,
	}
	if s.config.Backups != nil {
		fill(&all, s.config.Backups.Snapshot())
	}
	return all, ctx.Err()
}

// RequestBackup does not wait for the backup. The result is in the status.
func (s *Service) RequestBackup(ctx context.Context) (control.Backup, error) {
	if s.config.Replica {
		return control.BackupReplica, nil
	}
	if s.config.Backups == nil {
		return control.BackupOff, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	asked, _ := s.config.Backups.Ask()
	switch asked {
	case backup.Accepted:
		return control.BackupAccepted, nil
	case backup.AlreadyWaiting:
		return control.BackupWaiting, nil
	case backup.AlreadyRunning:
		return control.BackupRunning, nil
	case backup.TooSoon:
		return control.BackupTooSoon, nil
	}
	return control.BackupNotReady, nil
}

// CancelBackup takes back the request that waits. It is false if there is none,
// or if its backup started. No command uses it yet.
func (s *Service) CancelBackup() bool {
	d := s.config.Backups
	return d != nil && d.Cancel(d.Snapshot().Request.ID)
}

// TestWebhook makes one call, and never tries again.
func (s *Service) TestWebhook(ctx context.Context) (control.Webhook, error) {
	if s.config.Webhook == nil {
		return control.Webhook{State: control.WebhookOff}, nil
	}
	status, err := s.config.Webhook(ctx)
	switch {
	case ctx.Err() != nil:
		return control.Webhook{}, ctx.Err()
	case err == nil:
		return control.Webhook{State: control.WebhookDelivered, Status: status}, nil
	}
	if status < 100 || status > 599 {
		// The target sent a number that is not a status.
		status = 0
	}
	return control.Webhook{State: control.WebhookFailed, Cause: cause(err), Status: status}, nil
}

// cause never uses the text of an error.
func cause(err error) control.Cause {
	var r alerts.Reason
	errors.As(err, &r)
	switch r {
	case alerts.ReasonName:
		return control.CauseName
	case alerts.ReasonPrivate:
		return control.CausePrivate
	case alerts.ReasonConnect:
		return control.CauseConnect
	case alerts.ReasonCertificate:
		return control.CauseCertificate
	case alerts.ReasonSlow:
		return control.CauseSlow
	case alerts.ReasonRedirect:
		return control.CauseRedirect
	case alerts.ReasonRefused:
		return control.CauseRefused
	case alerts.ReasonBroken:
		return control.CauseBroken
	}
	return control.CauseOther
}
