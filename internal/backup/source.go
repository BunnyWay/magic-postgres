package backup

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/restore"
)

// Source is one place in S3, for a restore. It only reads.
type Source struct {
	service *Service
	config  Config
	tool    Tool
	// closed means that nobody knows the passphrase of this place yet.
	closed bool
	// last is why the newest question has no answer.
	last Failure
}

// Source returns the place of a database in the same zone. An empty name means
// the own place. Call Look of the service first. A different place can have a
// different passphrase, if the setting has only the name of a secret. So call Look
// of the source first.
func (s *Service) Source(name string) (*Source, error) {
	from := &Source{service: s, config: s.config, tool: s.tool}
	if name == "" || name == s.config.Name {
		return from, nil
	}
	// The programs that write get the file of the own place, and never this one.
	from.config.Name, from.closed = name, s.PassphraseIsName()
	from.tool.Config = filepath.Join(filepath.Dir(s.tool.Config), "source.conf")
	return from, from.config.Write(from.tool.Config, s.group)
}

// Place returns where the backups are.
func (s *Source) Place() restore.Place {
	return restore.Place{Endpoint: s.config.Endpoint, Bucket: s.config.Bucket, Name: s.config.Name}
}

// Backrest returns the tool that writes a backup of this place to the volume.
func (s *Source) Backrest() restore.Backrest {
	return restore.Backrest{Config: s.tool.Config, Stanza: Stanza, Command: s.tool.Command}
}

// Look reads what the place holds. It waits while S3 does not answer.
func (s *Source) Look(ctx context.Context) (a restore.Archive, err error) {
	return a, s.wait(ctx, func() error {
		if !s.closed {
			a, err = s.catalog().Look(ctx)
			return err
		}
		var answer error
		_, err := s.service.open(&s.config, s.tool.Config, func() Repository {
			s.last = FailureUnknown
			if a, answer = s.catalog().Look(ctx); answer != nil {
				return Repository{Failure: s.last}
			}
			if a.State == restore.Empty {
				return Repository{State: Empty}
			}
			return Repository{State: Usable}
		})
		if err == nil {
			err = answer
		}
		s.closed = err != nil
		return err
	})
}

// Describe gives the details of one backup. It waits while S3 does not answer.
func (s *Source) Describe(ctx context.Context, label string) (c restore.Contents, err error) {
	return c, s.wait(ctx, func() error {
		c, err = s.catalog().Describe(ctx, label)
		return err
	})
}

func (s *Source) catalog() restore.Catalog {
	return restore.Catalog{Where: s.Place(), Stanza: Stanza, Judge: s.judge, Run: func(ctx context.Context, args ...string) restore.Answer {
		o := s.run(ctx, args...)
		return restore.Answer{Exit: o.Exit, Stdout: o.Stdout, Stderr: o.Stderr}
	}}
}

func (s *Source) run(ctx context.Context, args ...string) Output {
	o := s.tool.Run(ctx, append(args, answerTimeout)...)
	if o.failed() {
		s.last = classify(string(o.Stderr))
	}
	return o
}

// judge uses the same rules as the backups. A good backup there is a good one
// here.
func (s *Source) judge(info, files restore.Answer) (restore.State, map[string]bool) {
	output := func(a restore.Answer) Output { return Output{Exit: a.Exit, Stdout: a.Stdout, Stderr: a.Stderr} }
	r := Inspect(output(info), "", output(files), Want{Major: s.service.major})
	switch r.State {
	case Empty:
		return restore.Empty, nil
	case Usable:
		good := map[string]bool{}
		for _, b := range r.Backups {
			good[b.Label] = b.Good()
		}
		return restore.Usable, good
	case Incomplete, Foreign, OtherMajor:
		return restore.Unclear, nil
	}
	s.last = r.Failure
	return restore.Unknown, nil
}

// wait asks again as long as only time can help.
func (s *Source) wait(ctx context.Context, ask func() error) error {
	for waits := false; ; {
		s.last = FailureUnknown
		err := ask()
		if err == nil || ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		if !s.last.Retry() {
			if s.last != FailureUnknown {
				return &restore.Problem{Reason: restore.ReasonUnreadable, Detail: s.last.String(), Err: err}
			}
			return err
		}
		if !waits {
			waits = true
			s.service.report(message.BackupWaiting)
		}
		if err := pause(ctx); err != nil {
			return err
		}
	}
}

// RestoreTime is how long Postgres waits for one change file during a restore
// while S3 does not answer.
const RestoreTime = 10 * time.Minute
