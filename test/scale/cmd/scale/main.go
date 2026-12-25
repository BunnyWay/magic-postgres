// Command scale runs the steps of a backup and restore test with a large
// database. The README of the package scale explains the order.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/scale"
)

const usage = `usage: scale <command> -dir <folder of the run> [options]

  preflight  checks the specification and starts a run
  load       writes the data. Run it again to continue
  verify     compares the source or the restored copy with the manifest
  archived   waits until the change files of the load are in the archive
  write      writes orders like an application
  lost       records the moment of the volume loss
  ready      waits until the restored database accepts writes
  log        reads transfer and replay from the Postgres log on stdin
  phase      records a phase that a different tool measured
  plan       records the name of a resource, before its creation
  own        records the ID of a planned resource, after its creation
  found      records a resource of this run that has no plan
  cleanup    lists the resources to delete, and deletes nothing
  report     shows the result, and fails if something is missing

SCALE_DSN has the connection text.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv("SCALE_DSN"), os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, dsn string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	c := command{dsn: dsn, in: in, out: out}
	flags.StringVar(&c.dir, "dir", "", "folder of the run")

	var action func(context.Context) error
	// A command that uses the database or leads to a new resource stops at the
	// time limit of the run. The cleanup and the report never do.
	needsDatabase, limited := false, false
	switch args[0] {
	case "preflight":
		spec := flags.String("spec", "", "file with the specification")
		action = func(context.Context) error { return c.preflight(*spec) }
	case "load":
		needsDatabase = true
		workers := flags.Int("workers", 2, "number of connections")
		action = func(ctx context.Context) error { return c.load(ctx, *workers) }
	case "verify":
		needsDatabase = true
		side := flags.String("as", "", "source or restored")
		action = func(ctx context.Context) error { return c.verify(ctx, *side) }
	case "archived":
		needsDatabase = true
		limit := flags.Duration("limit", 24*time.Hour, "how long to wait")
		action = func(ctx context.Context) error { return c.archived(ctx, *limit) }
	case "write":
		needsDatabase = true
		length := flags.Duration("for", time.Minute, "how long")
		var o scale.WriteOptions
		flags.IntVar(&o.Workers, "workers", 4, "number of connections")
		flags.IntVar(&o.Rate, "rate", 50, "orders per second")
		action = func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, *length)
			defer cancel()
			return scale.Write(ctx, c.dsn, c.path(journalFile), o)
		}
	case "lost":
		at := flags.String("at", "", "the moment, if it is not now")
		action = func(context.Context) error {
			moment, err := parseTime(*at, time.Now())
			if err != nil {
				return err
			}
			return scale.MarkLost(c.path(journalFile), moment)
		}
	case "ready":
		needsDatabase = true
		limit := flags.Duration("limit", 24*time.Hour, "how long to wait")
		action = func(ctx context.Context) error { return c.ready(ctx, *limit) }
	case "log":
		start := flags.String("start", "", "start of the restore, if it is not the volume loss")
		action = func(context.Context) error { return c.log(*start) }
	case "phase":
		var p scale.Phase
		name := flags.String("name", "", "name of the phase")
		start := flags.String("start", "", "for example 2026-12-24T10:00:00Z")
		end := flags.String("end", "", "the end, if it is not now")
		flags.StringVar(&p.Source, "source", "", "where the times come from")
		flags.TextVar(&p.Bytes, "bytes", scale.Bytes(0), "size of the data")
		skip := flags.String("skip", "", "the reason why there are no times")
		action = func(context.Context) error {
			p.Name = scale.PhaseName(*name)
			return c.phase(p, *start, *end, *skip)
		}
	case "plan":
		limited = true
		kind := flags.String("kind", "", "for example app")
		name := flags.String("name", "", "name, with the run as prefix")
		action = func(context.Context) error { return c.report.Plan(*kind, *name) }
	case "own":
		var r scale.Resource
		flags.StringVar(&r.Kind, "kind", "", "for example app")
		flags.StringVar(&r.ID, "id", "", "ID on the platform")
		flags.StringVar(&r.Name, "name", "", "name, with the run as prefix")
		action = func(context.Context) error { return c.report.Own(r) }
	case "found":
		var r scale.Resource
		flags.StringVar(&r.Kind, "kind", "", "for example app")
		flags.StringVar(&r.ID, "id", "", "ID on the platform")
		flags.StringVar(&r.Name, "name", "", "name, with the run as prefix")
		reason := flags.String("reason", "", "why it belongs to this run")
		action = func(context.Context) error { return c.report.Found(r, *reason) }
	case "cleanup":
		action = func(context.Context) error { return c.cleanup() }
	case "report":
		action = func(context.Context) error { return c.show() }
	default:
		return errors.New(usage)
	}

	if err := flags.Parse(args[1:]); err != nil {
		return fmt.Errorf("%s: %w", args[0], err)
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("%s: unknown argument %q", args[0], flags.Arg(0))
	}
	if c.dir == "" {
		return fmt.Errorf("%s: -dir is not set", args[0])
	}
	if args[0] != "preflight" {
		var err error
		if c.report, err = scale.OpenReport(c.dir); err != nil {
			return fmt.Errorf("run preflight first: %w", err)
		}
	}
	if needsDatabase && dsn == "" {
		return errors.New("SCALE_DSN is not set")
	}
	if needsDatabase && c.report.Spec.LocalOnly() {
		if err := scale.CheckLocal(dsn); err != nil {
			return err
		}
	}
	if !limited && !needsDatabase {
		return action(ctx)
	}
	expired := fmt.Errorf("the time limit of the run ended at %v. Start the cleanup", c.report.Expires.Format(time.RFC3339))
	if !time.Now().Before(c.report.Expires) {
		return expired
	}
	ctx, cancel := context.WithDeadlineCause(ctx, c.report.Expires, expired)
	defer cancel()
	err := action(ctx)
	if context.Cause(ctx) == expired {
		err = errors.Join(expired, err)
	}
	return err
}

const (
	manifestFile = "manifest.json"
	journalFile  = "journal.jsonl"
	clock        = "runner clock"
)

type command struct {
	dir, dsn string
	in       io.Reader
	out      io.Writer
	report   *scale.Report
}

func (c *command) path(file string) string { return filepath.Join(c.dir, file) }

func (c *command) preflight(file string) (err error) {
	spec := scale.DefaultSpec()
	if file != "" {
		text, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		d := json.NewDecoder(bytes.NewReader(text))
		d.DisallowUnknownFields()
		// A large run takes nothing from the defaults, except the seed.
		spec = scale.Spec{Seed: spec.Seed}
		if err := d.Decode(&spec); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if _, err := d.Token(); err != io.EOF {
			return fmt.Errorf("%s has more than one value", file)
		}
	}
	if spec.Full != nil {
		return errors.New("full_volume: these commands do not watch the free space. Use the host driver in test/manualrestore/host")
	}
	if c.report, err = scale.NewReport(c.dir, spec); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "run %s, until %v\n", c.report.Run, c.report.Expires.Format(time.RFC3339))
	fmt.Fprintf(c.out, "expected size %v in %d chunks\n", spec.Layout().Size(), spec.Layout().Chunks)
	fmt.Fprintf(c.out, "estimate %.1f hours at %v per second%s\n", c.report.Estimate.Hours, spec.VolumeSpeed, c.label())
	c.costs()
	return nil
}

func (c *command) costs() {
	for _, line := range c.report.Costs() {
		fmt.Fprintln(c.out, line)
	}
}

// label marks a run that says nothing about the platform or its cost.
func (c *command) label() string {
	if c.report.Estimate.Checked {
		return ""
	}
	return " (local only, cost not checked)"
}

// attempt measures one phase. The attempt starts before the work, so an error
// removes the result of an earlier attempt.
func (c *command) attempt(name scale.PhaseName, work func(*scale.Phase) (evidence func(*scale.Report), err error)) error {
	number, err := c.report.Begin(name)
	if err != nil {
		return err
	}
	p := scale.Phase{Name: name, Start: time.Now(), Source: clock}
	evidence, err := work(&p)
	if p.End.IsZero() {
		p.End = time.Now()
	}
	if err != nil {
		if p.Start.IsZero() || p.Source == "" {
			return err // The attempt is already without a result.
		}
		p.Incomplete, evidence = true, nil
	}
	c.print(p)
	return errors.Join(err, c.report.Finish(number, p, evidence))
}

func (c *command) load(ctx context.Context, workers int) error {
	return c.attempt(scale.PhaseLoad, func(p *scale.Phase) (func(*scale.Report), error) {
		before, err := scale.Measure(ctx, c.dsn)
		if err != nil {
			return nil, err
		}
		p.Start = time.Now()
		m, err := scale.Load(ctx, c.dsn, c.report.Spec.Layout(), workers, c.progress("load"))
		p.End = time.Now()
		if err != nil {
			return nil, err
		}
		after, err := scale.Measure(ctx, c.dsn)
		if err != nil {
			return nil, err
		}
		// Only the new data, so that a load that continues has the correct speed.
		p.Bytes, p.WAL = max(0, after.Data-before.Data), after.WAL-before.WAL
		m.Run = c.report.Run
		if err := m.Check(c.report.Run, c.report.Spec); err != nil {
			return nil, err
		}
		if err := scale.WriteManifest(c.path(manifestFile), m); err != nil {
			return nil, err
		}
		fmt.Fprintf(c.out, "measured size %v\n", m.Data)
		return func(r *scale.Report) { r.Manifest = m.Sum() }, nil
	})
}

func (c *command) verify(ctx context.Context, side string) error {
	name, ok := map[string]scale.PhaseName{"source": scale.PhaseVerifySource, "restored": scale.PhaseVerifyRestored}[side]
	if !ok {
		return errors.New("verify: -as must be source or restored")
	}
	var found []string
	err := c.attempt(name, func(p *scale.Phase) (func(*scale.Report), error) {
		if name == scale.PhaseVerifyRestored {
			// An order during the verification changes the copy and the journal.
			release, err := scale.HoldWrites(c.path(journalFile))
			if err != nil {
				return nil, err
			}
			defer release()
		}
		m, err := scale.ReadManifest(c.path(manifestFile))
		if err != nil {
			return nil, err
		}
		if err := m.Check(c.report.Run, c.report.Spec); err != nil {
			return nil, err
		}
		if m.Sum() != c.report.Manifest {
			return nil, errors.New("this is not the manifest of the newest load")
		}
		var source *scale.Result
		if name == scale.PhaseVerifyRestored {
			if source, err = c.source(); err != nil {
				return nil, err
			}
		}
		p.Start = time.Now()
		r, err := scale.Verify(ctx, c.dsn, m, source, c.progress(string(name)))
		p.End, p.Bytes = time.Now(), r.Size
		if err != nil {
			return nil, err
		}
		if err := c.report.Spec.CheckSize(r.Data); err != nil {
			r.Problems = append(r.Problems, err.Error())
		}
		found = r.Problems
		if source == nil {
			return func(report *scale.Report) { report.Source = &r }, nil
		}
		j, err := scale.ReadJournal(c.path(journalFile))
		if err != nil {
			return nil, err
		}
		backup, _ := c.report.Measured(scale.PhaseBackup)
		l, err := scale.VerifyWrites(ctx, c.dsn, j, backup.End)
		if err != nil {
			return nil, err
		}
		found = append(found, l.Gate()...)
		return func(report *scale.Report) { report.Restored, report.Loss = &r, &l }, nil
	})
	if err == nil && len(found) > 0 {
		err = fmt.Errorf("%s:\n- %s", name, strings.Join(found, "\n- "))
	}
	return err
}

// source returns the good result that a restored copy is compared with.
func (c *command) source() (*scale.Result, error) {
	if s := c.report.Source; s != nil && len(s.Problems) == 0 {
		return s, nil
	}
	return nil, errors.New("the source is not verified, so there is nothing to compare the copy with")
}

func (c *command) ready(ctx context.Context, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return c.attempt(scale.PhaseReady, func(p *scale.Phase) (_ func(*scale.Report), err error) {
		if p.Start, err = c.lost(); err != nil {
			return nil, err
		}
		source, err := c.source()
		if err != nil {
			return nil, err
		}
		server, err := scale.WaitReady(ctx, c.dsn, source.Server)
		if err != nil {
			return nil, err
		}
		return func(r *scale.Report) { r.Ready = &server }, nil
	})
}

func (c *command) archived(ctx context.Context, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	number, err := c.report.Begin(scale.PhaseArchive)
	if err != nil {
		return err
	}
	p := scale.Phase{Name: scale.PhaseArchive, Start: time.Now(), Source: clock}
	on, err := scale.WaitArchived(ctx, c.dsn)
	if err != nil {
		return err // The attempt stays without a result.
	}
	if !on {
		return c.report.Skip(number, p.Name, "the archive was off during the load")
	}
	p.End = time.Now()
	c.print(p)
	return c.report.Finish(number, p, nil)
}

func (c *command) lost() (time.Time, error) {
	j, err := scale.ReadJournal(c.path(journalFile))
	if err == nil && j.Lost.IsZero() {
		err = errors.New("the journal has no volume loss. Run the command lost first")
	}
	return j.Lost, err
}

func (c *command) log(start string) error {
	// One log has both phases, so both fail together.
	names := []scale.PhaseName{scale.PhaseTransfer, scale.PhaseReplay}
	numbers := map[scale.PhaseName]int{}
	for _, name := range names {
		number, err := c.report.Begin(name)
		if err != nil {
			return err
		}
		numbers[name] = number
	}
	started, err := parseTime(start, time.Time{})
	if err != nil {
		return err
	}
	if started.IsZero() {
		if started, err = c.lost(); err != nil {
			return err
		}
	}
	text, err := io.ReadAll(c.in)
	if err != nil {
		return err
	}
	list, err := scale.PhasesFromLog(string(text), started)
	if err != nil {
		return err
	}
	for _, p := range list {
		c.print(p)
		if err := c.report.Finish(numbers[p.Name], p, nil); err != nil {
			return err
		}
	}
	return nil
}

func (c *command) phase(p scale.Phase, start, end, skip string) error {
	if skip != "" {
		return c.report.Skip(0, p.Name, skip)
	}
	return c.attempt(p.Name, func(measured *scale.Phase) (_ func(*scale.Report), err error) {
		now := time.Now()
		*measured = p
		if measured.Start, err = parseTime(start, time.Time{}); err != nil {
			return nil, err
		}
		measured.End, err = parseTime(end, now)
		return nil, err
	})
}

func (c *command) cleanup() error {
	owned, unknown, err := c.report.Cleanup()
	for _, r := range owned {
		note := ""
		if reason := c.report.Reason(r); reason != "" {
			note = fmt.Sprintf("\tfound without a plan: %q", reason)
		}
		fmt.Fprintf(c.out, "%s\t%s\t%s%s\n", r.Kind, r.ID, r.Name, note)
	}
	for _, r := range unknown {
		fmt.Fprintf(c.out, "%s\t?\t%s\tplanned, and has no ID. Search for this exact name\n", r.Kind, r.Name)
	}
	return err
}

func (c *command) show() error {
	r := c.report
	fmt.Fprintf(c.out, "\n%s: %v, %s, %s%s\n", r.Run, r.Spec.Size, r.Spec.Region, r.Spec.Runtime, c.label())
	c.costs()
	for _, p := range r.Phases {
		c.print(p)
	}
	for name, reason := range r.Skipped {
		fmt.Fprintf(c.out, "%-16s not measured: %s\n", name, reason)
	}
	if l := r.Loss; l != nil {
		fmt.Fprintf(c.out, "writes: %d confirmed, %d uncertain, %d lost, loss window %v, longest write %v\n",
			l.Confirmed, l.Uncertain, l.Missing, l.Window.Round(time.Millisecond), l.Longest.Round(time.Millisecond))
		fmt.Fprintf(c.out, "after the backup: %v of writes until the loss, %d orders survived\n", l.Active.Round(time.Millisecond), l.AfterBackup)
	}
	if missing := r.Missing(); len(missing) > 0 {
		return fmt.Errorf("the run is not complete, or it failed:\n- %s", strings.Join(missing, "\n- "))
	}
	fmt.Fprintln(c.out, "complete, and no problem found")
	return nil
}

func (c *command) print(p scale.Phase) {
	fmt.Fprintf(c.out, "%-16s %9.1f s", p.Name, p.Seconds())
	if p.Bytes > 0 {
		fmt.Fprintf(c.out, "  %v, %.1f MB/s", p.Bytes, p.Speed()/1e6)
	}
	if p.WAL > 0 {
		fmt.Fprintf(c.out, ", %v of change files", p.WAL)
	}
	if p.Incomplete {
		fmt.Fprint(c.out, "  incomplete")
	}
	fmt.Fprintf(c.out, "  (%s)\n", p.Source)
}

// progress prints a line for each percent.
func (c *command) progress(name string) func(done, all int) {
	start, first, last := time.Now(), 0, -1
	return func(done, all int) {
		if first == 0 {
			first = done
		}
		percent := done * 100 / all
		if percent == last {
			return
		}
		last = percent
		// The first call of a continued load includes the chunks of the earlier
		// one, so only the later calls count.
		rest := ""
		if done > first {
			left := time.Since(start) / time.Duration(done-first+1) * time.Duration(all-done)
			rest = fmt.Sprintf(", about %v left", left.Round(time.Second))
		}
		fmt.Fprintf(c.out, "%s: %d of %d chunks%s\n", name, done, all, rest)
	}
}

func parseTime(text string, missing time.Time) (time.Time, error) {
	if text == "" {
		return missing, nil
	}
	return time.Parse(time.RFC3339, text)
}
