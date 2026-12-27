package plan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// ErrPaused means that the run waits for a person, and keeps its resources.
var ErrPaused = errors.New("the run is paused. Its resources still cost money")

// Meter reads the bill of the account. A run that started without a bill does not
// need it.
type Meter interface {
	Spent(ctx context.Context) (Spend, error)
}

// Checker runs one case on an app. An error means that there is no result.
type Checker interface {
	Check(ctx context.Context, name string, app platform.Resource) (pass bool, output []byte, err error)
}

// Deps is everything outside of this package.
type Deps struct {
	CLI      platform.CLI
	Registry Registry
	Meter    Meter
	Checker  Checker
	// Config returns the completed template for the app with this name. A real run
	// needs it, and a simulation does not.
	Config func(name string) ([]byte, error)
	// Source names the origin of the answers in the evidence.
	Source string
	// Wait waits, or returns the error of the context. Nil is a normal timer.
	Wait func(context.Context, time.Duration) error
	// Log gets one line for each command, without its output.
	Log io.Writer
}

func (d Deps) logf(format string, args ...any) {
	if d.Log != nil {
		fmt.Fprintf(d.Log, format+"\n", args...)
	}
}

func (d Deps) source() string {
	if d.Source == "" {
		return "platform runner"
	}
	return d.Source
}

func (d Deps) wait(ctx context.Context, length time.Duration) error {
	d.logf("wait %v", length)
	if d.Wait != nil {
		return d.Wait(ctx, length)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(length):
		return nil
	}
}

// limited runs a function with a time limit, also if the function ignores it.
func limited[T any](ctx context.Context, f func(context.Context) (T, error)) (T, error) {
	type result struct {
		value T
		err   error
		panic any
	}
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	done := make(chan result, 1)
	go func() {
		var r result
		defer func() {
			r.panic = recover()
			done <- r
		}()
		r.value, r.err = f(ctx)
	}()
	var r result
	select {
	case r = <-done:
	case <-ctx.Done():
		select {
		case r = <-done:
		default:
			r.err = ctx.Err()
		}
	}
	if r.panic != nil {
		panic(r.panic)
	}
	return r.value, r.err
}

// hidden returns an error without the text of the other program, because the
// text can have a secret. It shows only an error with our own text.
func hidden(what string, err error) error {
	if own, ok := errors.AsType[platform.Plain](err); ok {
		return fmt.Errorf("%s: %w", what, own)
	}
	for _, known := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			return fmt.Errorf("%s: %w", what, known)
		}
	}
	return fmt.Errorf("%s: failed. The text is not shown, because it can have a secret", what)
}

func (d Deps) call(ctx context.Context, c platform.Command) (platform.Answer, error) {
	a, err := limited(ctx, func(ctx context.Context) (platform.Answer, error) { return d.CLI.Run(ctx, c) })
	if err != nil {
		err = hidden(string(c.Op()), err)
		d.logf("%v", err)
		return platform.Answer{}, err
	}
	d.logf("%s: done", c.Op())
	return a, nil
}

// list asks the platform, and records the answer.
func (s *Session) list(ctx context.Context, d Deps, kind platform.Kind, app string) error {
	r, err := s.Read()
	if err != nil {
		return err
	}
	c, err := r.Spec.form().Command(map[platform.Kind]platform.Op{platform.App: platform.ListApps, platform.Zone: platform.ListZones, platform.Volume: platform.ListVolumes}[kind], platform.Resource{App: app})
	if err != nil {
		return err
	}
	at := s.now()
	a, err := d.call(ctx, c)
	if err != nil {
		return err
	}
	return s.Observe(Listing{Kind: kind, App: app, At: at, Complete: a.Complete, Unknown: a.Unknown, Source: d.source(), Resources: a.Resources})
}

// listAll lists the account, and the volumes of each app of the run.
func (s *Session) listAll(ctx context.Context, d Deps) error {
	err := errors.Join(s.list(ctx, d, platform.App, ""), s.list(ctx, d, platform.Zone, ""))
	r, readErr := s.Read()
	if readErr != nil {
		return errors.Join(err, readErr)
	}
	for _, e := range r.Entries {
		if e.Kind == platform.App && e.ID != "" && e.State != Gone {
			err = errors.Join(err, s.list(ctx, d, platform.Volume, e.ID))
		}
	}
	return err
}

func (s *Session) measure(ctx context.Context, d Deps) error {
	r, err := s.Read()
	if err != nil || r.bill() == nil {
		return err
	}
	if d.Meter == nil {
		return errors.New("cost: the run started with a bill, and nobody can read it now")
	}
	spend, err := limited(ctx, d.Meter.Spent)
	if err != nil {
		return hidden("cost", err)
	}
	return s.RecordSpend(spend)
}

// Refresh observes everything again. Each creation and Resume need it.
func (s *Session) Refresh(ctx context.Context, d Deps) error {
	return errors.Join(s.measure(ctx, d), s.VerifyImage(ctx, d.Registry, d.source()), s.listAll(ctx, d))
}

// working is a check between two steps.
func (s *Session) working(ctx context.Context) (*Run, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r, err := s.Read()
	if err != nil {
		return nil, err
	}
	return r, r.working(s.now())
}

// ensure returns the only resource of a kind, and creates it if it does not
// exist. A repeated call continues after a stop.
func (s *Session) ensure(ctx context.Context, d Deps, kind platform.Kind, role string) (platform.Resource, error) {
	var none platform.Resource
	live := func() (*Entry, error) {
		r, err := s.working(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range r.Entries {
			if e.Kind == kind && e.State != Gone {
				return e, nil
			}
		}
		return nil, nil
	}
	e, err := live()
	if err != nil {
		return none, err
	}
	if e != nil && e.State == Sent {
		if err := s.listAll(ctx, d); err != nil {
			return none, err
		}
		if e, err = live(); err != nil {
			return none, err
		}
	}
	if e == nil {
		if _, err := s.Plan(kind, role); err != nil {
			return none, err
		}
		if e, err = live(); err != nil {
			return none, err
		}
	}
	if e.State == Planned {
		var file []byte
		if kind == platform.App && d.Config != nil {
			if file, err = d.Config(e.Name); err != nil {
				return none, hidden("config", err)
			}
		}
		if err := s.Refresh(ctx, d); err != nil {
			return none, err
		}
		c, err := s.Begin(kind, e.Name, file)
		if err != nil {
			return none, err
		}
		a, callErr := d.call(ctx, c)
		if callErr == nil {
			callErr = s.created(kind, e.Name, a)
		}
		// The list is the proof, and not the answer of the creation.
		if err := s.listAll(ctx, d); err != nil {
			return none, errors.Join(callErr, err)
		}
		r, err := s.Read()
		if err != nil {
			return none, err
		}
		if e = r.find(kind, e.Name); e.State != Owned {
			return none, errors.Join(callErr, fmt.Errorf("the creation of the %s %s is uncertain", kind, e.Name))
		}
	}
	if e.State != Owned {
		return none, fmt.Errorf("the %s %s is %s", kind, e.Name, e.State)
	}
	return e.Resource, nil
}

// Work creates the resources, and runs the cases. It deletes nothing. For the
// scale test, it ends before the cases. See Handoff.
func (s *Session) Work(ctx context.Context, d Deps) error {
	r, err := s.working(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, r.WorkUntil.Sub(s.now()), errors.New("the time limit of the run"))
	defer cancel()
	if _, err := s.ensure(ctx, d, platform.Zone, "backup"); err != nil {
		return err
	}
	app, err := s.ensure(ctx, d, platform.App, "db")
	if err != nil {
		return err
	}

	if r, err = s.working(ctx); err != nil {
		return err
	}
	if len(r.factProblems(app.ID)) > 0 {
		c, err := r.Spec.form().Command(platform.ShowApp, app)
		if err != nil {
			return err
		}
		at := s.now()
		a, err := d.call(ctx, c)
		if err != nil {
			return err
		}
		f := a.Facts
		f.App, f.At, f.Source = app.ID, at, d.source()
		if err := s.RecordFacts(f); err != nil {
			return err
		}
		if r, err = s.Read(); err != nil {
			return err
		}
		if problems := r.factProblems(app.ID); len(problems) > 0 {
			return fmt.Errorf("the app is not the wanted one:\n- %s", strings.Join(problems, "\n- "))
		}
	}

	var failed error
	for _, name := range Cases(r.Spec.Template) {
		if r, err = s.working(ctx); err != nil {
			return errors.Join(failed, err)
		}
		// Nobody repeats a case until it passes.
		if i := slices.IndexFunc(r.Cases, func(c Case) bool { return c.Name == name }); i >= 0 {
			if !r.Cases[i].Pass {
				failed = errors.Join(failed, fmt.Errorf("case %s: failed", name))
			}
			continue
		}
		type result struct {
			pass   bool
			output []byte
		}
		at := s.now()
		c, err := limited(ctx, func(ctx context.Context) (c result, err error) {
			c.pass, c.output, err = d.Checker.Check(ctx, name, app)
			return c, err
		})
		if err != nil {
			failed = errors.Join(failed, hidden("case "+name, err))
			continue
		}
		d.logf("case %s: pass=%v", name, c.pass)
		if err := s.RecordCase(Case{Name: name, App: app.ID, Pass: c.pass, At: at, Source: d.source()}, c.output); err != nil {
			return errors.Join(failed, err)
		}
		if !c.pass {
			failed = errors.Join(failed, fmt.Errorf("case %s: failed", name))
		}
	}
	return failed
}

// Canary works, and then always cleans up. The only exception is a pause, until
// the time limit.
func (s *Session) Canary(ctx context.Context, d Deps) error {
	r, err := s.Read()
	if err != nil {
		return err
	}
	if r.Spec.Template == Scale {
		return errors.New("a scale run needs a person: use Work, then the scale test, then Cleanup")
	}
	work := s.Work(ctx, d)
	if r, err = s.Read(); err != nil {
		return errors.Join(work, err)
	}
	if r.paused() && s.now().Before(r.WorkUntil) {
		return errors.Join(work, ErrPaused)
	}
	// A stop signal must not stop the cleanup.
	return errors.Join(work, s.Cleanup(context.WithoutCancel(ctx), d))
}

// Cleanup deletes everything that the run owns, and closes the run only with a
// proof. It ignores all limits and pauses. A repeated call continues.
func (s *Session) Cleanup(ctx context.Context, d Deps) error {
	r, err := s.Read()
	if err != nil {
		return err
	}
	if !r.Closed.IsZero() {
		return nil
	}
	// All pauses together are longer than settle, so an uncertain creation gets
	// its answer.
	for pause := time.Minute; ; pause *= 2 {
		err := s.clean(ctx, d)
		left, readErr := s.left()
		if readErr != nil {
			return errors.Join(err, readErr)
		}
		if len(left) == 0 {
			break
		}
		if pause > 16*time.Minute {
			return errors.Join(fmt.Errorf("not deleted, and it still costs money:\n- %s", strings.Join(left, "\n- ")), err)
		}
		if err := d.wait(ctx, pause); err != nil {
			return err
		}
	}
	if r, err = s.Read(); err != nil {
		return err
	}
	if slices.ContainsFunc(r.Entries, func(e *Entry) bool { return !e.SentAt.IsZero() }) {
		if err := d.wait(ctx, settle+time.Minute); err != nil {
			return err
		}
		if err := s.listAll(ctx, d); err != nil {
			return err
		}
	}
	// A missing cost does not prevent the end. The evidence shows it.
	if err := s.measure(ctx, d); err != nil {
		d.logf("%v", err)
	}
	return s.Close()
}

func (s *Session) left() (left []string, _ error) {
	r, err := s.Read()
	if err != nil {
		return nil, err
	}
	for _, e := range r.Entries {
		if e.State != Gone && e.State != Planned {
			left = append(left, fmt.Sprintf("%s %s %q: %s", e.Kind, e.Name, e.ID, e.State))
		}
	}
	return left, nil
}

// clean tries to delete each resource once. An error with one resource does not
// stop the others.
func (s *Session) clean(ctx context.Context, d Deps) (failed error) {
	try := func(err error) bool {
		failed = errors.Join(failed, err)
		return err == nil
	}
	remove := func(kind platform.Kind, id string) {
		if c, err := s.BeginDelete(kind, id); try(err) {
			_, err := d.call(ctx, c)
			try(err)
		}
	}
	// owned returns the IDs of a kind, the newest first.
	owned := func(kind platform.Kind, app string) (list []*Entry) {
		r, err := s.Read()
		if !try(err) {
			return nil
		}
		for _, e := range slices.Backward(r.Entries) {
			if e.Kind == kind && e.App == app && (e.State == Owned || e.State == Deleting) {
				list = append(list, e)
			}
		}
		return list
	}

	try(s.list(ctx, d, platform.App, ""))
	for _, app := range owned(platform.App, "") {
		if app.State == Owned {
			// If the stop fails, then the deletion can still work.
			if c, err := s.BeginStop(app.ID); try(err) {
				_, err := d.call(ctx, c)
				try(err)
			}
		}
		if !try(s.list(ctx, d, platform.Volume, app.ID)) {
			continue
		}
		for _, v := range owned(platform.Volume, app.ID) {
			remove(platform.Volume, v.ID)
		}
		if try(s.list(ctx, d, platform.Volume, app.ID)) && try(s.list(ctx, d, platform.App, "")) {
			remove(platform.App, app.ID)
		}
	}
	try(s.list(ctx, d, platform.App, ""))
	try(s.list(ctx, d, platform.Zone, ""))
	if zones := owned(platform.Zone, ""); len(zones) > 0 {
		for _, z := range zones {
			remove(platform.Zone, z.ID)
		}
		try(s.list(ctx, d, platform.Zone, ""))
	}
	return failed
}
