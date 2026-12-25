// Command update tests one update and one rollback on Magic Containers. The guide is
// test/platform/update/README.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
	"github.com/BunnyWay/magic-postgres/test/platform/update"
)

const usage = `update plan [-backups] -spec FILE
      Checks the proofs of both images, and shows the plan. Starts nothing.
update run  [-backups] -spec FILE -root FOLDER -cli /PATH/bunny -home /HOME
      Creates one private app, updates it, goes back, and removes it.
      With -backups, it also has a zone, and an app in the same pod.
After a dead run, also for its zone: reliability cleanup -dir FOLDER/RUN -cli /PATH/bunny -home /HOME
`

func main() {
	syscall.Umask(0o077)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, problems io.Writer) int {
	if len(args) == 0 || args[0] != "plan" && args[0] != "run" {
		fmt.Fprint(problems, usage)
		return 2
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(problems)
	file := flags.String("spec", "", "JSON file, see the README")
	backups := flags.Bool("backups", false, "the case with backups in an own zone, and with an app in the same pod")
	var cli host.Process
	var root string
	if args[0] == "run" {
		flags.StringVar(&root, "root", "", "folder for all runs, with an absolute path and the mode 700")
		flags.StringVar(&cli.Program, "cli", "", "absolute path of the Bunny CLI")
		flags.StringVar(&cli.Home, "home", "", "absolute path of the home folder with the login of the CLI")
	}
	if flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(problems, "update:", err)
		return 1
	}
	spec, err := update.Load(*file)
	if err != nil {
		return fail(err)
	}
	spec.Backups = *backups
	if args[0] == "plan" {
		text, err := spec.Plan(time.Now())
		if err != nil {
			return fail(err)
		}
		fmt.Fprint(out, text)
		return 0
	}
	if !filepath.IsAbs(cli.Program) || !filepath.IsAbs(cli.Home) {
		return fail(fmt.Errorf("-cli and -home need absolute paths"))
	}
	// The signals stay caught during the cleanup.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	d := update.Driver{CLI: cli, Class: reliability.ClassPlatform, Time: host.Normal, Log: func(s string) { fmt.Fprintln(out, s) }}
	s, err := d.Run(ctx, root, spec)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(out, "result=%s case=%s class=%s cleanup=%s\n", s.Result, s.Case, s.Class, s.Cleanup)
	return 0
}
