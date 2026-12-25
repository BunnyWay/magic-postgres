// Command recoveryguard proves that the image refuses an empty volume with an existing
// backup. The guide is test/platform/recoveryguard/README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform/recoveryguard"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

const usage = `recoveryguard plan -profile P -registry ID -image NAME:TAG@sha256:DIGEST -allowance-usd N -outside-usd N [-minutes 30]
      Dry run: shows the names, the cases, and the settings. Starts nothing.
recoveryguard run  (the same options) -root FOLDER -cli /PATH/bunny -home /HOME
      Creates one zone and two private apps, tests the refusal, and removes everything.
recoveryguard cleanup -dir FOLDER/RUN [-dir FOLDER/RUN] -cli /PATH/bunny -home /HOME
      Removes what a dead run left. It creates nothing. The run shows both folders.
It never restores a backup, and never sets an approval.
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
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(out, usage)
		return 0
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(problems)
	fail := func(err error) int {
		fmt.Fprintln(problems, "recoveryguard:", err)
		return 1
	}
	var c recoveryguard.Config
	var cli host.Process
	var root string
	var dirs []string
	switch args[0] {
	case "plan", "run":
		flags.StringVar(&c.Profile, "profile", "", "profile of the CLI")
		flags.StringVar(&c.Image, "image", "", "private image with a tag and a digest")
		flags.StringVar(&c.Registry, "registry", "", "ID of the registry")
		flags.IntVar(&c.Minutes, "minutes", 30, "time limit of the test, without the cleanup")
		flags.Float64Var(&c.Allowance, "allowance-usd", 0, "careful guess for this run")
		flags.Func("outside-usd", "sum for all runs outside of the root folder, also the open ones", func(s string) error {
			var usd float64
			if _, err := fmt.Sscan(s, &usd); err != nil {
				return err
			}
			c.Outside = &usd
			return nil
		})
	case "cleanup":
		flags.Func("dir", "folder of the run, with an absolute path. Use it two times for both folders", func(s string) error {
			dirs = append(dirs, s)
			return nil
		})
	default:
		fmt.Fprint(problems, usage)
		return 2
	}
	if args[0] != "plan" {
		flags.StringVar(&cli.Program, "cli", "", "absolute path of the Bunny CLI")
		flags.StringVar(&cli.Home, "home", "", "absolute path of the home folder with the login of the CLI")
	}
	if args[0] == "run" {
		flags.StringVar(&root, "root", "", "folder for all runs, with an absolute path and the mode 700")
	}
	if flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
		return 2
	}
	if args[0] == "plan" {
		text, err := recoveryguard.Plan(c)
		if err != nil {
			return fail(err)
		}
		fmt.Fprint(out, text)
		return 0
	}
	if !filepath.IsAbs(cli.Program) || !filepath.IsAbs(cli.Home) {
		return fail(errors.New("-cli and -home need absolute paths"))
	}
	// The signals stay caught during the cleanup.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	limits := host.Normal
	limits.Ready = 5 * time.Minute // Everything here is small.
	d := recoveryguard.Driver{CLI: cli, Class: reliability.ClassPlatform, Time: limits, Log: func(s string) { fmt.Fprintln(out, s) }}
	if args[0] == "cleanup" {
		if len(dirs) == 0 {
			return fail(errors.New("-dir is necessary"))
		}
		var err error
		for _, dir := range dirs {
			err = errors.Join(err, d.Cleanup(ctx, dir))
		}
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(out, "cleanup=complete")
		return 0
	}
	s, err := d.Run(ctx, root, c)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(out, "result=%s class=%s refusal=%s restore=%s fencing=%s cleanup=%s\n", s.Result, s.Class, s.Refusal, s.Restore, s.Fencing, s.Cleanup)
	return 0
}
