package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
)

// errRestoreStopped means that somebody stopped the container before the
// restored database got its name.
var errRestoreStopped = errors.New("the container stopped during the restore")

// notReady lists the settings that have no effect. The ones of a restore work
// only with an owner.
func (s *supervisor) notReady() []string {
	return slices.DeleteFunc(s.values.NotReady(), func(name string) bool {
		return s.owner != nil && (name == settings.AutoRestore || name == settings.RestoreFrom || name == settings.RestoreTo)
	})
}

// request translates the settings.
func request(v settings.Values, own restore.Place) (r restore.Request) {
	if v.IsSet(settings.RestoreFrom) {
		source := own
		source.Name = v.Get(settings.RestoreFrom)
		r.Source = &source
	}
	if v.IsSet(settings.RestoreTo) {
		// The settings already checked the format.
		r.Target, _ = time.Parse(time.RFC3339, v.Get(settings.RestoreTo))
	}
	return r
}

// engine connects the restore with the other parts. Without backups, it can
// only look at a database that is on the volume.
func (s *supervisor) engine(major string) *restore.Engine {
	e := &restore.Engine{
		Volume: restore.Volume{Root: root, Data: s.data, Own: s.server.Own}, Major: major,
		AutoRestore: s.values.Get(settings.AutoRestore) == "on", Owner: s.owner,
	}
	if s.backup != nil {
		e.Receipts = s.backup.Receipts()
	}
	return e
}

// fresh refuses an empty database in a place that already had a restore.
func (s *supervisor) fresh(ctx context.Context, major string) error {
	err := s.engine(major).Fresh(ctx)
	var p *restore.Problem
	switch {
	case err == nil:
		return nil
	case errors.As(err, &p) && p.Reason == restore.ReasonConflict:
		return because(message.PlaceRestored, err)
	}
	return because(message.BackupUnreadable, err)
}

// settle looks at a database on the volume before Postgres runs. If it came
// from a restore, the record of this restore must be complete.
func (s *supervisor) settle(ctx context.Context, major string) error {
	status, err := s.engine(major).Settle(ctx)
	if err != nil {
		return because(message.RestoreUnsettled, err)
	}
	s.hold(status)
	return nil
}

// hold keeps the scheduled jobs of a copy off.
func (s *supervisor) hold(status restore.Status) {
	if status.Held {
		s.server.Held = restore.HeldOptions()
		s.say(message.CopyHeld, "The ID of the copy is "+status.Copy+".")
	}
}

// restore brings the database back to an empty volume. The engine reads S3
// again, and makes its own decision.
func (s *supervisor) restore(ctx context.Context, major string) error {
	// A wrong configuration must not appear after hours.
	if err := s.server.Check(ctx, ""); err != nil {
		return because(message.ConfigurationWrong, err)
	}
	e := s.engine(major)
	own, err := s.backup.Source("")
	if err != nil {
		return because(message.RestoreFailed, err)
	}
	e.Own = own
	r, by := request(s.values, own.Place()), &planned{s: s, places: []*backup.Source{own}}
	if r.Source != nil && *r.Source != own.Place() {
		source, err := s.backup.Source(r.Source.Name)
		if err != nil {
			return because(message.RestoreFailed, err)
		}
		e.Source, by.places = source, append(by.places, source)
	}
	e.Tool, e.Postgres = by, by
	e.Report, e.Every = s.progress, 30*time.Second
	e.OnGap = func(g restore.Gap) { s.say(message.RestoreWaits, gapFacts(g)...) }

	asked := []string{"The own place is " + own.Place().String() + "."}
	if r.Source != nil {
		asked = append(asked, "The settings name the place "+r.Source.String()+".")
	}
	if !r.Target.IsZero() {
		asked = append(asked, "The settings name the moment "+r.Target.UTC().Format(time.RFC3339)+".")
	}
	s.say(message.Restoring, asked...)
	result, err := e.Run(ctx, r)
	var p *restore.Problem
	switch {
	case err != nil && ctx.Err() != nil && !(errors.As(err, &p) && p.Published):
		return errRestoreStopped
	case err != nil:
		return notRestored(err)
	}
	s.say(message.Restored, results(result, by.last)...)
	s.hold(result.Status)
	if err := s.server.Check(ctx, s.data); err != nil {
		return because(message.ConfigurationWrong, err)
	}
	return nil
}

// notRestored selects the message for a restore that gave no open database.
func notRestored(err error) error {
	var p *restore.Problem
	switch {
	case errors.As(err, &p) && p.Published:
		return because(message.RestoreUnsettled, err)
	case p != nil && p.Gap != nil:
		// The engine finds a gap before it changes anything.
		return &problem{message.RestoreGap, gapFacts(*p.Gap)}
	}
	return because(message.RestoreFailed, err)
}

// gapFacts tells what is missing, and what is still safe.
func gapFacts(g restore.Gap) []string {
	facts := []string{"The first missing change file is " + g.Missing + ".", "A later backup or timeline proves later changes."}
	if g.Later > 0 {
		facts[1] = fmt.Sprintf("From there on, S3 has %d change files, up to %s.", g.Later, g.Last)
	}
	if g.Safe == "" {
		return append(facts, "The backup before the gap is not complete, so there is no safe point.")
	}
	return append(facts, "The last known safe point is the end of "+g.Safe+". S3 received this file at "+g.Received.UTC().Format(time.RFC3339)+". The changes in it are older.")
}

// planned gives the engine the tool for the place in its plan. The settings can
// name a source that the plan does not use, because a request runs one time.
type planned struct {
	s      *supervisor
	places []*backup.Source
	// last is the last change file.
	last string
}

func (a *planned) tool(p restore.Plan) (restore.Backrest, error) {
	for _, from := range a.places {
		if from.Place() == p.Source {
			return from.Backrest(), nil
		}
	}
	return restore.Backrest{}, errors.New("there is no access to the place in the plan")
}

func (a *planned) Restore(ctx context.Context, p restore.Plan, folder string, report func(done, total int64)) error {
	tool, err := a.tool(p)
	if err != nil {
		return err
	}
	return tool.Restore(ctx, p, folder, report)
}

func (a *planned) Replay(ctx context.Context, p restore.Plan, folder string, report func(done, total int64)) (restore.Evidence, error) {
	tool, err := a.tool(p)
	if err != nil {
		return restore.Evidence{}, err
	}
	private := restore.Private{Tool: tool, Own: a.s.server.Own, User: a.s.values.Get(settings.User), Run: server.Folder,
		Patience: backup.RestoreTime, Log: os.Stderr, OnFile: func(name string) { a.last = name }}
	return private.Replay(ctx, p, folder, report)
}

// results are the facts about a restore that ended well.
func results(r restore.Result, last string) []string {
	p := r.Plan
	details := []string{"The data is from " + p.Source.String() + ".", fmt.Sprintf("The backup is %s, and the last change file is %s. The new timeline is %d.", p.Backup, last, r.Timeline)}
	if r.Consumed {
		details = append(details, "The restore in the settings already ran one time, so this is the newest data.")
	}
	if !p.Target.IsZero() {
		details = append(details, "The database has the state of "+p.Target.UTC().Format(time.RFC3339Nano)+".")
	}
	if p.Gap != nil {
		details = append(details, "The change file "+p.Gap.Missing+" is missing in S3. The moment is before it.")
	}
	if r.Subscriptions > 0 {
		details = append(details, fmt.Sprintf("The database has %d logical subscriptions. They can miss changes.", r.Subscriptions))
	}
	return details
}

// progress shows what the restore did until now.
func (s *supervisor) progress(p restore.Progress) {
	if p.Elapsed == 0 {
		return
	}
	text := fmt.Sprintf("Postgres repeated %d of %d change files.", p.Done, p.Total)
	switch {
	case p.Phase == restore.Download:
		text = fmt.Sprintf("The volume has %d of %d MB of the backup.", p.Done>>20, p.Total>>20)
	case p.Total == 0:
		text = fmt.Sprintf("Postgres repeated %d change files.", p.Done)
	}
	if p.Left > 0 {
		text += " This part ends in about " + p.Left.Round(time.Second).String() + "."
	}
	s.say(message.RestoreContinues, text)
}
