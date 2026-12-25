// Command nativestart proves the refusal of an empty volume with an existing backup in
// the own start of the platform. The guide is test/platform/recoveryguard/NATIVE.md.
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

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform/recoveryguard"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

const usage = `nativestart plan -profile P -registry ID -image NAME:TAG@sha256:DIGEST -allowance-usd N -outside-usd N [-minutes 30]
      Dry run: shows the names, the searches, and the settings. Starts nothing.
nativestart run  (the same options) -root FOLDER -cli /PATH/bunny -home /HOME
      Creates one zone and two private apps, reads their logs, and removes everything.
To clean up after a dead run: recoveryguard cleanup, with both folders of the run.
It never restores a backup, and never sets an approval.
`

func main() {
	syscall.Umask(0o077)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, problems io.Writer) int {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(out, usage)
		return 0
	}
	if len(args) == 0 || args[0] != "plan" && args[0] != "run" {
		fmt.Fprint(problems, usage)
		return 2
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(problems)
	fail := func(err error) int {
		fmt.Fprintln(problems, "nativestart:", err)
		return 1
	}
	var c recoveryguard.Config
	var cli host.Process
	var root string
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
	if args[0] == "run" {
		flags.StringVar(&cli.Program, "cli", "", "absolute path of the Bunny CLI")
		flags.StringVar(&cli.Home, "home", "", "absolute path of the home folder with the login of the CLI")
		flags.StringVar(&root, "root", "", "folder for all runs, with an absolute path and the mode 700")
	}
	if flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
		return 2
	}
	if args[0] == "plan" {
		text, err := recoveryguard.NativePlan(c)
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
	n := recoveryguard.Native{Driver: &recoveryguard.Driver{CLI: cli, Class: reliability.ClassPlatform, Time: host.Normal,
		Log: func(s string) { fmt.Fprintln(out, s) }}}
	s, err := n.Run(ctx, root, c)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(out, "result=%s class=%s native_refusal=%s database=%s restore=%s fencing=%s cleanup=%s\n",
		s.Result, s.Class, s.Refusal, s.Database, s.Restore, s.Fencing, s.Cleanup)
	return 0
}
