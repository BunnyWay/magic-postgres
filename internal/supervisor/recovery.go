package supervisor

import (
	"context"
	"errors"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/internal/settings"
)

// approvalLimits are the guarantees that an approval does not give. Each one must have
// a different proof before the product can have an owner.
var approvalLimits = []string{
	"An approval is no proof that the old instance stopped. The image cannot stop it.",
	"Two empty volumes with one approval each, or a copy of this volume, can both begin. S3 cannot prevent this.",
	"The ID of the app is from " + settings.AppID + ". The image cannot prove that the platform set it.",
}

// asked returns the request in the settings, and an engine that can read its
// places. The engine has no tool and no Postgres, so it cannot restore.
func (s *supervisor) asked(major string) (e *restore.Engine, r restore.Request, places []*backup.Source, err error) {
	own, err := s.backup.Source("")
	if err != nil {
		return nil, r, nil, err
	}
	e, places = s.engine(major), []*backup.Source{own}
	e.Own = own
	e.OnGap = func(g restore.Gap) { s.say(message.RestoreWaits, gapFacts(g)...) }
	r = request(s.values, own.Place())
	if r.Source != nil && *r.Source != own.Place() {
		source, err := s.backup.Source(r.Source.Name)
		if err != nil {
			return nil, r, nil, err
		}
		e.Source, places = source, append(places, source)
	}
	return e, r, places, nil
}

// unapproved ends a start that needs a restore, but has no approval. The answer
// is always a refusal, also with an owner.
func (s *supervisor) unapproved(ctx context.Context, e *restore.Engine, r restore.Request, reason message.Message, details []string) error {
	more, err := s.offer(ctx, e, r)
	var p *restore.Problem
	if s.owner != nil && errors.As(err, &p) && p.Gap != nil {
		// No approval helps here. The customer needs the facts about the gap.
		return notRestored(err)
	}
	return &problem{reason, append(details, more...)}
}

// unowned ends a start with an approval, but without an owner. The answer is
// always a refusal.
func (s *supervisor) unowned(ctx context.Context, e *restore.Engine, r restore.Request, details []string) error {
	err := e.Verify(ctx, r)
	switch {
	case err == nil:
		return &problem{message.ApprovalNotReady, append(details, approvalLimits...)}
	case approvalWrong(err):
		return &problem{message.ApprovalWrong, append(details, "The reason: "+err.Error()+".")}
	}
	return &problem{message.RestoreNotReady, append(details, "The image could not check the approval: "+err.Error()+".")}
}

// offer shows the approval that an operator can give for the empty volume. It
// is only a help next to a refusal. If there is none, the details tell why.
func (s *supervisor) offer(ctx context.Context, e *restore.Engine, r restore.Request) (details []string, err error) {
	none := func(reason string) []string {
		return []string{"There is no approval for this volume, because " + reason + "."}
	}
	switch {
	case s.app == "":
		return none(settings.AppID + " does not name one app"), nil
	case s.volume == "":
		return none("no volume is attached"), nil
	}
	// Nobody can give up an open attempt here: its instance can still run.
	a, consumed, err := e.Offer(ctx, r)
	if err != nil {
		return none(err.Error()), err
	}
	details = []string{
		"The setting is " + settings.RestoreApproval + "=" + a.String(),
		"It is only for this volume, the app " + a.App + ", and the place " + e.Own.Place().String() + ". It works one time.",
	}
	if consumed {
		details = append(details, "The restore in the settings already ran one time, so this approval is for the newest data.")
	} else {
		details = append(details, wanted(r)...)
	}
	if s.owner == nil {
		details = append(details, "This version only checks the approval. It cannot restore.")
	}
	s.say(message.ApprovalOffered, details...)
	return nil, nil
}

// wanted tells what the settings ask for, besides the newest data.
func wanted(r restore.Request) (details []string) {
	if r.Source != nil {
		details = append(details, "The settings name the place "+r.Source.String()+".")
	}
	if !r.Target.IsZero() {
		details = append(details, "The settings name the moment "+r.Target.UTC().Format(time.RFC3339)+".")
	}
	return details
}

// approvalWrong tells if the approval itself is the problem. The engine finds
// this before it changes anything.
func approvalWrong(err error) bool {
	var p *restore.Problem
	return errors.As(err, &p) && !p.Published && (p.Reason == restore.ReasonApproval || p.Reason == restore.ReasonApprovalEnd)
}
