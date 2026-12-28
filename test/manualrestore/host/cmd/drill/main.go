// Command drill plans, rehearses, and runs the manual recovery drill. The guide is
// test/manualrestore/host/README.md.
package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

const usage = `drill plan -profile P -image NAME:TAG@sha256:DIGEST -registry ID -region R [-gb 2]
      Dry run: shows the names and the settings. Starts nothing.
drill rehearse -dir NEW_FOLDER [-repo .] [-spec FILE]
      Does a complete run with a stand-in on this computer.
drill run -dir NEW_FOLDER -cli /PATH/bunny -home /HOME -profile P -image NAME:TAG@sha256:DIGEST -registry ID -region R [-gb 2] [-repo .]
      Creates one zone and two private apps, does the drill, and removes them.
      If something blocks a real run, it only shows this, and ends with 1.
      For the large run, plan and run take -spec FILE instead of -image, -region, and -gb.
drill continue -dir FOLDER -cli /PATH/bunny -home /HOME [-repo .]
      Continues a large run after the death of its driver, with the saved progress.
      It proves the run, the image, and the resources first, and then does the rest.
drill cleanup -dir FOLDER -cli /PATH/bunny -home /HOME
      Removes what a run left, for example after SIGKILL. It creates nothing.
`

// kept is the exit code if a large run stopped and kept its resources.
const kept = 3

// limits is a variable for the tests.
var limits = base.Normal

func main() {
	if code, ok := fake.Main(); ok {
		syscall.Exit(code) // With -race, os.Exit sleeps for a second.
	}
	syscall.Umask(0o077)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, problems io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(problems, usage)
		return 2
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(problems)
	fail := func(err error) int {
		fmt.Fprintln(problems, "drill:", err)
		if errors.Is(err, host.Suspended) {
			return kept
		}
		return 1
	}
	var c host.Config
	var spec string
	specification := func() { flags.StringVar(&spec, "spec", "", "file with the specification of the large run") }
	config := func() {
		flags.StringVar(&c.Profile, "profile", "", "profile of the CLI")
		flags.StringVar(&c.Image, "image", "", "image with a tag and a digest")
		flags.StringVar(&c.Registry, "registry", "", "ID of the registry")
		flags.StringVar((*string)(&c.Region), "region", "", platform.RegionHelp())
		flags.IntVar(&c.GB, "gb", 2, "size of each volume")
		specification()
	}
	// large reads the specification, if there is one.
	large := func() error {
		if spec == "" {
			return nil
		}
		both := false
		flags.Visit(func(f *flag.Flag) { both = both || f.Name == "image" || f.Name == "gb" || f.Name == "region" })
		if both {
			return errors.New("the specification has the image, the region, and the size, so do not use -image, -region, and -gb")
		}
		text, err := os.ReadFile(spec)
		if err != nil {
			return err
		}
		var s scale.Spec
		if err := json.Unmarshal(text, &s, json.RejectUnknownMembers(true)); err != nil {
			return fmt.Errorf("%s: %w", spec, err)
		}
		c = host.ScaleConfig(c.Profile, c.Registry, s)
		return nil
	}
	var cli base.Process
	program := func() {
		flags.StringVar(&cli.Program, "cli", "", "absolute path of the Bunny CLI")
		flags.StringVar(&cli.Home, "home", "", "absolute path of the home folder with the login of the CLI")
	}
	log := func(s string) { fmt.Fprintln(out, s) }
	switch args[0] {
	case "plan":
		config()
		if flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
			return 2
		}
		if err := large(); err != nil {
			return fail(err)
		}
		text, err := host.Plan(c)
		if err != nil {
			return fail(err)
		}
		fmt.Fprint(out, text)
		return 0

	case "rehearse":
		dir := flags.String("dir", "", "new folder, with an absolute path")
		repo := flags.String("repo", ".", "this repository")
		specification()
		if flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
			return 2
		}
		c = fake.Config
		if err := large(); err != nil {
			return fail(err)
		}
		p, err := fake.Start()
		if err != nil {
			return fail(err)
		}
		defer p.Close()
		// The signals stay caught during the cleanup.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		fast := base.Normal
		fast.Poll, fast.Late = time.Millisecond, time.Second
		d := host.Driver{CLI: p.CLI(), Config: c, Dir: *dir, Repo: *repo, Shape: fake.Shape, Time: fast,
			Class: fake.Class, Simulated: true, Log: log}
		s, err := d.Run(ctx)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(out, "SIMULATED result=%s modes=%v cleanup=%s left=%v\n", s.Result, s.Passed, s.Cleanup, p.Left())
		return 0

	case "run", "continue":
		if len(host.Blockers) > 0 {
			fmt.Fprint(problems, "A real run is not possible.\n\n"+host.GapText())
			return 1
		}
		about, begin := "new folder", (*host.Driver).Run
		if args[0] == "continue" { // The folder has the configuration.
			about, begin = "folder of the run", (*host.Driver).Continue
		} else {
			config()
		}
		program()
		dir := flags.String("dir", "", about+", with an absolute path")
		repo := flags.String("repo", ".", "this repository")
		if flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
			return 2
		}
		if err := large(); err != nil {
			return fail(err)
		}
		// The signals stay caught during the cleanup.
		ctx, stop := host.Signals()
		defer stop()
		rest := fmt.Sprintf("-dir %q -cli %q -home %q", *dir, cli.Program, cli.Home)
		if c.Scale != nil || args[0] == "continue" {
			fmt.Fprintf(out, "If this process dies, its resources stay, and cost money. Continue: drill continue %s -repo %q\n", rest, *repo)
		}
		fmt.Fprintf(out, "If this process dies: drill cleanup %s\n", rest)
		d := host.Driver{CLI: cli, Config: c, Dir: *dir, Repo: *repo, Shape: base.Recorded, Time: limits,
			Class: host.RealClass, Log: log}
		s, err := begin(&d, ctx)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(out, "result=%s class=%s automatic_failover=%s modes=%v cleanup=%s\n", s.Result, s.Class, s.Failover, s.Passed, s.Cleanup)
		if s.Scale != nil {
			fmt.Fprintf(out, "data=%v integrity=%s rpo=%s continued=%d\n", s.Scale.Data, s.Scale.Integrity, s.Scale.RPO, s.Scale.Continued)
		}
		return 0

	case "cleanup":
		// No blocker applies here: a resource that exists must always be removable.
		program()
		dir := flags.String("dir", "", "folder of the run, with an absolute path")
		if flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
			return 2
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		d := host.Driver{CLI: cli, Dir: *dir, Time: limits, Log: log}
		if err := d.Cleanup(ctx); err != nil {
			return fail(err)
		}
		fmt.Fprintln(out, "cleanup=complete")
		return 0
	}
	fmt.Fprint(problems, usage)
	return 2
}
