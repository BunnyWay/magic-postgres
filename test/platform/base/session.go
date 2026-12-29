package base

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Timing has all time limits of a run.
type Timing struct {
	// Poll is the time between two looks.
	Poll time.Duration
	// Work ends the test, if its configuration has no limit. Cleanup is an extra limit.
	Work, Cleanup time.Duration
	// Call is for one command, and Change for one that changes something.
	Call, Change time.Duration
	// Ready is for each start, stop, or backup. Gone is for each deletion.
	Ready, Gone time.Duration
	// Late is how long a resource can appear after a creation without an answer.
	Late time.Duration
	// Looks is how many looks one after the other prove a stop or an absence.
	Looks int
	// Write and Settle are only for the crash test: how long the orders run before the
	// crash, and the time between the two looks after it.
	Write, Settle time.Duration
}

// Normal has the limits for a real run. All of them are assumptions.
var Normal = Timing{
	Poll: 10 * time.Second, Work: 90 * time.Minute, Cleanup: 60 * time.Minute,
	Call: time.Minute, Change: 5 * time.Minute, Ready: 10 * time.Minute, Gone: 10 * time.Minute,
	Late: 15 * time.Minute, Looks: 3,
	// More than a minute counts, and the source uploads each 30 seconds.
	Write: 150 * time.Second, Settle: 90 * time.Second,
}

// Session is one run: its folder, its ledger, and its commands. The fields of the Runner,
// Book, Class, Time, and Shape are necessary.
type Session[C Setup] struct {
	Runner
	Book  *Ledger[C]
	Class string
	Time  Timing
	Shape Shape
	// Closing is true from the begin of the cleanup. Only then can Permit accept a deletion.
	Closing bool
	// Own is only for a tool with its own form of the record. Then Book has only its configuration.
	Own Own
	// Passed has the good steps, and Failed is the step that ended the test. The facts of
	// Failed can be incomplete.
	Passed []Step
	Failed *Step

	look Look // The last good list of Find.
}

// Own is the record of a tool with its own form of the ledger, for example with several apps. The
// cleanup sends no stop before the deletion of such an app.
type Own interface {
	Save() error
	// All returns the resources in the order of the cleanup.
	All() []*Resource
	// Before can read the app one last time, directly before its deletion.
	Before(ctx context.Context, r *Resource)
	// Closed is one more proof that the app is gone.
	Closed(ctx context.Context, r *Resource) error
}

// Step is one part of a test.
type Step struct {
	Name    string            `json:"name"`
	Ended   time.Time         `json:"ended_at"`
	Seconds float64           `json:"seconds"`
	Facts   map[string]string `json:"facts,omitempty"`
}

// Step runs one part. Its facts are evidence, so they come only from fields.
func (s *Session[C]) Step(name string, do func() (map[string]string, error)) error {
	s.Log("# " + name)
	begin := time.Now()
	facts, err := do()
	step := Step{name, time.Now().UTC(), time.Since(begin).Seconds(), facts}
	if err != nil {
		s.Failed = &step
		return fmt.Errorf("%s: %w", name, err)
	}
	s.Passed = append(s.Passed, step)
	return nil
}

// Leaked fails a run with a secret in its evidence.
const Leaked = platform.Plain("a secret is in the evidence, so nothing is saved")

// End is how a run ended.
type End struct {
	Result   string // pass or fail
	Cleanup  string // complete or incomplete
	Problems string
	At       time.Time
}

// Frame does the test of a new run, and always the cleanup, also after a panic. The end of ctx
// stops the test, but not the cleanup. Then it saves the evidence that summary returns.
func (s *Session[C]) Frame(ctx context.Context, limit time.Duration, file string, test func(context.Context) error, summary func(End) any) (err error) {
	s.Log("# Folder of the run: " + s.Dir)
	unlock, err := Lock(s.Dir, "a different process uses this run")
	if err != nil {
		return err
	}
	defer unlock()
	defer func() {
		left := s.clean(ctx)
		end := End{Result: "pass", Cleanup: "complete", At: time.Now().UTC()}
		if left != nil {
			end.Cleanup = "incomplete"
		}
		if err = errors.Join(err, left); err != nil {
			end.Result, end.Problems = "fail", err.Error()
		}
		result := summary(end)
		text, bad := json.Marshal(result)
		if bad == nil && s.Leaks(string(text)) {
			bad = Leaked
		}
		if bad == nil {
			bad = WriteJSON(filepath.Join(s.Dir, EvidenceDir, file), result)
		}
		err = errors.Join(err, bad)
	}()
	work, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err = errors.New("the test did not end") // For a panic.
	err = test(work)
	return err
}

// Save writes the ledger.
func (s *Session[C]) Save() error {
	if s.Own != nil {
		return s.Own.Save()
	}
	return s.Book.Save(s.Dir)
}

func (s *Session[C]) all() []*Resource {
	if s.Own != nil {
		return s.Own.All()
	}
	return s.Book.All()
}

// Until looks again until the step is done. The error is the one of the last look. A Fatal
// ends it at once.
func (s *Session[C]) Until(ctx context.Context, limit time.Duration, what string, look func() (bool, error)) error {
	for end := time.Now().Add(limit); ; {
		done, err := look()
		if f, ok := errors.AsType[Fatal](err); ok {
			return f
		}
		if ctx.Err() != nil {
			return errors.Join(platform.Plain("no "+what+" before the time limit or a stop"), ctx.Err())
		}
		if done && err == nil {
			return nil
		}
		if err != nil {
			s.Log("# " + err.Error())
		}
		if time.Now().After(end) {
			return errors.Join(platform.Plain("no "+what+" in "+limit.String()), err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(s.Time.Poll):
		}
	}
}

// Several needs some good looks one after the other: Timing.Looks. A failed look never counts.
func (s *Session[C]) Several(ctx context.Context, limit time.Duration, what string, look func() error) error {
	looks := 0
	return s.Until(ctx, limit, what, func() (bool, error) {
		looks++
		if err := look(); err != nil {
			looks = 0
			return false, err
		}
		return looks >= s.Time.Looks, nil
	})
}

// Command returns the arguments of a command for one resource.
func (s *Session[C]) Command(op platform.Op, r *Resource) ([]string, error) {
	c, err := platform.Spec{Profile: s.Book.Config.Account(), StorageRegion: string(r.Region), StorageTier: Tier}.
		Command(op, platform.Resource{ID: r.ID, Name: r.Name, App: r.ID})
	if err != nil {
		return nil, Fatal{Err: err}
	}
	return c.Args(), nil
}

// Read returns the output of a command that changes nothing.
func (s *Session[C]) Read(ctx context.Context, op platform.Op, r *Resource) (Reply, error) {
	args, err := s.Command(op, r)
	if err != nil {
		return Reply{}, err
	}
	reply, err := s.Call(ctx, EmptyDir, s.Time.Call, args, strings.Join(args, " "))
	if err == nil && reply.Code != 0 && op != platform.GetApp {
		err = platform.Plain(fmt.Sprintf("%s: the CLI ended with the code %d", op, reply.Code))
	}
	return reply, err
}

// change is Change with the limit of the run.
func (s *Session[C]) change(ctx context.Context, dir string, args []string) error {
	return s.Change(ctx, dir, s.Time.Change, args)
}

// Version refuses a CLI with a different version: nobody recorded its answers.
func (s *Session[C]) Version(ctx context.Context) error {
	reply, err := s.Call(ctx, EmptyDir, s.Time.Call, []string{"--version"}, "--version")
	if err != nil {
		return err
	}
	line, _, _ := bytes.Cut(reply.Out, []byte("\n"))
	if words := strings.Fields(string(line)); reply.Code != 0 || len(words) != 2 || words[0] != platform.HelpVersion {
		return platform.Plain("the CLI does not have the version " + platform.HelpVersion)
	}
	return nil
}

// plain is a value that each reader of .env reads as the same text, without quotes. It can be the
// address of a webhook, also with IPv6. IsPassword permits no colon and no brackets.
var plain = regexp.MustCompile(`^[][A-Za-z0-9._~+/=:-]{8,400}\z`)

// Private writes bunny.jsonc and .env in a new folder. The CLI starts there, so no secret is
// an argument. A secret that is not known gets a random value.
func (s *Session[C]) Private(dir string, settings []byte, names []string, known map[string]string) error {
	path := filepath.Join(s.Dir, dir)
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	var env strings.Builder
	for _, name := range names {
		value := known[name]
		if value == "" {
			value = RandomHex(24)
		} else if !plain.MatchString(value) {
			return Stop("a secret has a character that .env cannot have")
		}
		s.Hide(value)
		fmt.Fprintf(&env, "%s=%s\n", name, value)
	}
	if s.Leaks(string(settings)) {
		return Stop("a secret must not be in bunny.jsonc")
	}
	return errors.Join(os.WriteFile(filepath.Join(path, "bunny.jsonc"), settings, 0o600),
		os.WriteFile(filepath.Join(path, ".env"), []byte(env.String()), 0o600))
}
