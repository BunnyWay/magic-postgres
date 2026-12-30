// Command reliability runs one isolated test on Magic Containers. The guide is
// test/platform/reliability/README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

const usage = `reliability plan -track T -profile P -registry ID -image NAME:TAG@sha256:DIGEST -allowance-usd N -region R [-case C] [-minutes 45] [-load-minutes N]
      Dry run: shows the names and the settings. Starts nothing.
reliability run  (the same options) -root FOLDER -cli /PATH/bunny -home /HOME [-cleanup-minutes 60] [-repo FOLDER]
      Creates the resources of one test, and removes them.
reliability cleanup -dir FOLDER/RUN -cli /PATH/bunny -home /HOME [-cleanup-minutes 60]
      Removes what a dead run left. It creates nothing.
T is persistence, s3-outage, sidecar, soak, no-volume, wrong-folder, events, or moves. Only the soak needs -load-minutes, and only events and moves -public-registry.
C is public-port for sidecar, database or files for wrong-folder, and after-restore, after-interruption, or lost-file for events.
Only these three need -repo, the folder of this repository, and Docker.
`

func main() {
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
		fmt.Fprintln(problems, "reliability:", err)
		return 1
	}
	var c reliability.Config
	config := func() {
		flags.StringVar((*string)(&c.Track), "track", "", "persistence, s3-outage, sidecar, soak, no-volume, wrong-folder, events, or moves")
		flags.StringVar((*string)(&c.Case), "case", "", "public-port for sidecar, database or files for wrong-folder, and after-restore, after-interruption, or lost-file for events")
		flags.StringVar(&c.Profile, "profile", "", "profile of the CLI")
		flags.StringVar(&c.Image, "image", "", "image with a tag and a digest")
		flags.StringVar(&c.Registry, "registry", "", "ID of the registry")
		flags.StringVar(&c.PublicRegistry, "public-registry", "", "ID of the registry for Docker Hub, only for events and moves")
		flags.StringVar((*string)(&c.Region), "region", "", platform.RegionHelp())
		flags.IntVar(&c.Minutes, "minutes", 45, "time limit of the test, without the cleanup")
		flags.IntVar(&c.Load, "load-minutes", 0, "how long the soak writes, as a part of -minutes")
		flags.Float64Var(&c.Allowance, "allowance-usd", 0, "careful guess for this run")
	}
	var cli base.Process
	limits := base.Normal
	program := func() {
		flags.StringVar(&cli.Program, "cli", "", "absolute path of the Bunny CLI")
		flags.StringVar(&cli.Home, "home", "", "absolute path of the home folder with the login of the CLI")
		flags.Func("cleanup-minutes", "time limit of the cleanup, from 1 to 600 (default 60)", func(s string) error {
			minutes, err := strconv.Atoi(s)
			if limits.Cleanup = time.Duration(minutes) * time.Minute; err != nil || minutes < 1 || minutes > 600 {
				return errors.New("from 1 to 600 minutes")
			}
			return nil
		})
	}
	parsed := func() bool { return flags.Parse(args[1:]) == nil && flags.NArg() == 0 }
	driver := func() *reliability.Driver {
		return &reliability.Driver{CLI: cli, Class: reliability.ClassPlatform, Time: limits, Shape: base.Recorded,
			Log: func(s string) { fmt.Fprintln(out, s) }}
	}
	// The signals stay caught during the cleanup.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	switch args[0] {
	case "plan":
		if config(); !parsed() {
			return 2
		}
		text, err := reliability.Plan(c)
		if err != nil {
			return fail(err)
		}
		fmt.Fprint(out, text)
		return 0
	case "run":
		config()
		program()
		root := flags.String("root", "", "folder for all runs, with an absolute path and the mode 700")
		repo := flags.String("repo", "", "folder of this repository, only for the cases after-restore, after-interruption, and lost-file")
		if !parsed() {
			return 2
		}
		d := driver()
		d.Repo = *repo
		s, err := d.Run(ctx, *root, c)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(out, "result=%s track=%s class=%s automatic_takeover=not-implemented fencing=%s cleanup=%s\n", s.Result, s.Track, s.Class, s.Fencing, s.Cleanup)
		return 0
	case "cleanup":
		program()
		dir := flags.String("dir", "", "folder of the run, with an absolute path")
		if !parsed() {
			return 2
		}
		if err := driver().Cleanup(ctx, *dir); err != nil {
			return fail(err)
		}
		fmt.Fprintln(out, "cleanup=complete")
		return 0
	}
	fmt.Fprint(problems, usage)
	return 2
}
