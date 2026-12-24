// Command platform plans and records a validation run on Magic Containers. It
// never uses the network, and never starts a program. The README of the package
// platform explains the steps.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/fake"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

const usage = `usage: platform <command> -dir <folder of all runs> [options]

  dry-run   checks a specification, and shows all steps and the cost
  simulate  does a complete run with a stand-in in memory
  start     checks a specification, and starts a run

  spend     records the cost of the test runs, measured or allocated
  image     compares the manifest from the registry with the digest
  list      records a list of the platform, and compares it with the run
  facts     records what the platform says about an app
  case      records the result of a case

  plan      saves the name of a new app or zone
  config    compares a completed template with the plan of an app
  begin     checks all limits, and records that a creation starts now
  delete    checks ID and name, and records that a deletion starts now
  pause     stops new creations. The cost and the time limit continue
  resume    continues, after new checks
  close     ends the run, if nothing is left

  status    shows the run
  handoff   shows the steps of the scale test
  evidence  prints all observations, and fails if something is missing
  run       is off. It shows the work that is missing for it`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	c := command{in: in, out: out}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&c.folder.Dir, "dir", "", "folder of all runs, outside of a repository")

	var action func(*platform.Session) error
	// These commands need no open run.
	var alone func() error
	switch args[0] {
	case "dry-run", "start":
		spec := flags.String("spec", "", "file with the specification")
		spend := spendFlags(flags)
		alone = func() error { return c.start(*spec, *spend, args[0] == "dry-run") }
	case "simulate":
		template := flags.String("template", string(platform.Sidecar), "sidecar, standalone, or scale")
		measured := flags.Bool("measured", false, "with prices and a bill, and not with an allowance")
		alone = func() error { return c.simulate(ctx, platform.Template(*template), *measured) }
	case "run":
		alone = func() error {
			return fmt.Errorf("this tool only plans and records. Before a real run, this work is necessary:\n- %s",
				strings.Join(platform.Unknown(), "\n- "))
		}
	case "status", "evidence":
		alone = func() error {
			s, err := c.folder.Last()
			if err != nil {
				return err
			}
			if args[0] == "status" {
				return c.status(s)
			}
			return c.evidence(s)
		}
	case "spend":
		spend := spendFlags(flags)
		// The last measurement comes after the end of the run.
		alone = func() error {
			s, err := c.folder.Last()
			if err != nil {
				return err
			}
			return s.RecordSpend(*spend)
		}
	case "image":
		manifest := flags.String("manifest", "", "file with the exact bytes from the registry")
		status := flags.Int("anonymous-status", 0, "HTTP status of the registry for a reader without a login")
		source := flags.String("source", "", "where both come from")
		action = func(s *platform.Session) error { return c.image(ctx, s, *manifest, *status, *source) }
	case "list":
		file := flags.String("file", "", "JSON file, see the README")
		action = func(s *platform.Session) error {
			var l platform.Listing
			if err := c.read(*file, &l); err != nil {
				return err
			}
			return s.Observe(l)
		}
	case "facts":
		file := flags.String("file", "", "JSON file, see the README")
		action = func(s *platform.Session) error {
			var f platform.Facts
			if err := c.read(*file, &f); err != nil {
				return err
			}
			return s.RecordFacts(f)
		}
	case "case":
		var r platform.Case
		flags.StringVar(&r.Name, "name", "", "name of the case")
		flags.StringVar(&r.App, "app", "", "ID of the app")
		flags.StringVar(&r.Source, "source", "", "who measured it")
		timeFlag(flags, &r.At, "at", "when the case ran")
		result := flags.String("result", "", "pass or fail")
		output := flags.String("output", "", "file with the output. The run keeps only its sum")
		action = func(s *platform.Session) error {
			if *result != "pass" && *result != "fail" {
				return errors.New("case: the result must be pass or fail")
			}
			text, err := c.open(*output)
			if err != nil {
				return err
			}
			r.Pass = *result == "pass"
			return s.RecordCase(r, text)
		}
	case "plan":
		kind := flags.String("kind", "", "app or zone")
		role := flags.String("role", "", "short name, for example db")
		action = func(s *platform.Session) error {
			name, err := s.Plan(platform.Kind(*kind), *role)
			if err == nil {
				fmt.Fprintln(out, name)
			}
			return err
		}
	case "config":
		name := flags.String("name", "", "name from the plan")
		file := flags.String("file", "", "completed bunny.jsonc")
		action = func(s *platform.Session) error {
			text, err := c.open(*file)
			if err != nil {
				return err
			}
			if err := s.CheckConfig(*name, text); err != nil {
				return err
			}
			fmt.Fprintln(out, "The file fits the plan, and begin checks it again. Now run templates/check.sh too, because it checks the secrets.")
			return nil
		}
	case "begin":
		kind := flags.String("kind", "", "app or zone")
		name := flags.String("name", "", "name from the plan")
		file := flags.String("file", "", "completed bunny.jsonc, only for an app")
		action = func(s *platform.Session) error {
			var text []byte
			if *file != "" {
				var err error
				if text, err = c.open(*file); err != nil {
					return err
				}
			}
			call, err := s.Begin(platform.Kind(*kind), *name, text)
			return c.show(call, err)
		}
	case "delete":
		kind := flags.String("kind", "", "app, zone, or volume")
		id := flags.String("id", "", "ID on the platform")
		action = func(s *platform.Session) error {
			call, err := s.BeginDelete(platform.Kind(*kind), *id)
			return c.show(call, err)
		}
	case "pause":
		reason := flags.String("reason", "", "why")
		action = func(s *platform.Session) error { return s.Pause(*reason) }
	case "resume":
		action = (*platform.Session).Resume
	case "close":
		action = (*platform.Session).Close
	case "handoff":
		action = c.handoff
	default:
		return errors.New(usage)
	}

	if err := flags.Parse(args[1:]); err != nil {
		return fmt.Errorf("%s: %w", args[0], err)
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("%s: unknown argument %q", args[0], flags.Arg(0))
	}
	if c.folder.Dir == "" {
		return fmt.Errorf("%s: -dir is not set", args[0])
	}
	if alone != nil {
		return alone()
	}
	s, err := c.folder.Open()
	if err != nil {
		return err
	}
	return action(s)
}

type command struct {
	folder platform.Folder
	in     io.Reader
	out    io.Writer
}

func timeFlag(flags *flag.FlagSet, into *time.Time, name, help string) {
	flags.Func(name, help+", for example 2026-12-24T10:00:00Z", func(text string) (err error) {
		*into, err = time.Parse(time.RFC3339, text)
		return err
	})
}

// spendFlags leaves the cost unknown if somebody forgets it.
func spendFlags(flags *flag.FlagSet) *platform.Spend {
	s := &platform.Spend{}
	flags.Func("usd", "cost of the test runs since the first one", func(text string) error {
		v, err := strconv.ParseFloat(text, 64)
		s.USD = &v
		return err
	})
	flags.Func("basis", "measured: the bill of all runs. allocated: the sum of the estimates of all other runs", func(text string) error {
		s.Basis = scale.SpentBasis(text)
		return nil
	})
	timeFlag(flags, &s.At, "at", "when it was measured or added up")
	flags.StringVar(&s.Source, "source", "", "where the number comes from")
	return s
}

func (c command) open(file string) ([]byte, error) {
	if file == "" {
		return nil, errors.New("the file is not set. Use - for stdin")
	}
	if file == "-" {
		return io.ReadAll(c.in)
	}
	return os.ReadFile(file)
}

func (c command) read(file string, into any) error {
	text, err := c.open(file)
	if err != nil {
		return err
	}
	return platform.Decode(text, into)
}

func (c command) start(file string, spend platform.Spend, dry bool) error {
	var spec platform.Spec
	if err := c.read(file, &spec); err != nil {
		return fmt.Errorf("specification: %w", err)
	}
	if !dry {
		s, err := c.folder.Start(spec, spend, false)
		if err != nil {
			return err
		}
		return c.status(s)
	}
	problems, err := c.folder.Preflight(spec, spend)
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, "DRY RUN. Nothing starts, and nothing is saved.")
	for i, step := range spec.Steps() {
		fmt.Fprintf(c.out, "%d. %s\n", i+1, step)
	}
	if cost, ok := spec.Cost(spec.WorkHours + spec.CleanupHours); ok {
		fmt.Fprintf(c.out, "\nat most %.2f USD, %s\n", cost, spec.Origin())
		fmt.Fprintf(c.out, "%g hours of work, and %g hours with %.2f USD for the cleanup\n", spec.WorkHours, spec.CleanupHours, spec.Reserve())
	} else {
		fmt.Fprintln(c.out, "\nthe cost is unknown")
	}
	for _, u := range platform.Unknown() {
		fmt.Fprintf(c.out, "unknown: %s\n", u)
	}
	if len(problems) > 0 {
		return fmt.Errorf("a start would refuse:\n- %s", strings.Join(problems, "\n- "))
	}
	return nil
}

func (c command) simulate(ctx context.Context, template platform.Template, measured bool) error {
	fmt.Fprintln(c.out, "SIMULATED. All answers, IDs, and prices are invented. This says nothing about the platform.")
	p := fake.New(time.Now())
	c.folder.Now = p.Now
	d := platform.Deps{CLI: p, Registry: p, Checker: p, Source: fake.Source, Wait: p.Wait, Log: c.out}
	spec, spend, err := p.Practical(template)
	if measured {
		d.Meter = p
		if spec, err = p.Spec(template); err == nil {
			spend, err = p.Spent(ctx)
		}
	}
	if err != nil {
		return err
	}
	s, err := c.folder.Start(spec, spend, true)
	if err != nil {
		return err
	}
	if template == platform.Scale {
		err = s.Work(ctx, d)
		if err == nil {
			err = c.handoff(s)
		}
		err = errors.Join(err, s.Cleanup(context.WithoutCancel(ctx), d))
	} else {
		err = s.Canary(ctx, d)
	}
	if err != nil {
		return err
	}
	e, err := s.Evidence()
	if err != nil {
		return err
	}
	return c.json(e)
}

// manifestFile is a registry that a person already asked.
type manifestFile struct {
	text   []byte
	status int
}

func (m manifestFile) Manifest(context.Context, string) ([]byte, error) { return m.text, nil }

func (m manifestFile) Anonymous(context.Context, string) (bool, error) {
	switch m.status {
	case 200:
		return true, nil
	case 401, 403:
		return false, nil
	}
	return false, errors.New("no clear answer")
}

func (c command) image(ctx context.Context, s *platform.Session, file string, status int, source string) error {
	text, err := c.open(file)
	if err != nil {
		return err
	}
	return s.VerifyImage(ctx, manifestFile{text, status}, source)
}

// show prints a command for a person.
func (c command) show(call platform.Command, err error) error {
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "recorded. This tool does not run it:\n    %s\n", call.Line())
	for _, gap := range call.Op().Gaps() {
		fmt.Fprintf(c.out, "unknown: %s\n", gap)
	}
	fmt.Fprintln(c.out, "Then record a new list. Never repeat a creation.")
	return nil
}

func (c command) handoff(s *platform.Session) error {
	steps, err := s.Handoff()
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, strings.Join(steps, "\n"))
	return nil
}

func (c command) json(value any) error {
	e := json.NewEncoder(c.out)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	return e.Encode(value)
}

func (c command) evidence(s *platform.Session) error {
	e, err := s.Evidence()
	if err != nil {
		return err
	}
	if err := c.json(e); err != nil {
		return err
	}
	if e.Verdict == platform.VerdictIncomplete {
		return fmt.Errorf("the evidence is not complete: %d parts are missing, and %d problems", len(e.Missing), len(e.Problems))
	}
	return nil
}

func (c command) status(s *platform.Session) error {
	r, err := s.Read()
	if err != nil {
		return err
	}
	costs, err := s.Costs()
	if err != nil {
		return err
	}
	state := "open"
	if !r.Closed.IsZero() {
		state = "closed"
	} else if n := len(r.Pauses); n > 0 && r.Pauses[n-1].Resumed.IsZero() {
		state = "PAUSED, and its resources still cost money"
	}
	if r.Simulated {
		state += ", SIMULATED"
	}
	when := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	fmt.Fprintf(c.out, "%s: %s\n", r.ID, state)
	fmt.Fprintf(c.out, "work until %s, cleanup until %s\n", when(r.WorkUntil), when(r.CleanupUntil))
	fmt.Fprintln(c.out, strings.Join(costs, "\n"))
	for _, e := range r.Entries {
		fmt.Fprintf(c.out, "%s\t%s\t%q\t%s\n", e.Kind, e.State, e.ID, e.Name)
	}
	for _, i := range r.Inventories {
		for _, u := range i.Unplanned {
			fmt.Fprintf(c.out, "not planned: %s %q %q. A person must look at it\n", i.Kind, u.ID, u.Name)
		}
	}
	for _, p := range r.Problems {
		fmt.Fprintf(c.out, "problem: %s\n", p.Text)
	}
	return nil
}
