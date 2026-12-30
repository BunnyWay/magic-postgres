// Command update tests an update and a rollback on Magic Containers. The guide is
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
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/update"
)

const usage = `update plan [-case CASE] -spec FILE
      Checks the proofs of both images, and shows the plan. Starts nothing.
update run  [-case CASE] -spec FILE -root FOLDER -cli /PATH/bunny -home /HOME
      Updates a private app and removes all resources.
      CASE is plain, backups, legacy, outage, crash, first-update, or first-rollback.
      All except plain, the default, have a zone and an app in the same pod.
      The cases legacy, outage and first-update stop without a rollback.
      The legacy case restores to a second app. Use nativestart cleanup -root FOLDER for both apps.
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
	name := flags.String("case", update.Plain, "one of "+strings.Join(update.Cases, ", "))
	var cli base.Process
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
	spec.Case = *name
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
	d := update.Driver{CLI: cli, Class: base.ClassPlatform, Time: base.Normal, Log: func(s string) { fmt.Fprintln(out, s) }}
	s, err := d.Run(ctx, root, spec)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(out, "result=%s case=%s class=%s cleanup=%s\n", s.Result, s.Case, s.Class, s.Cleanup)
	return 0
}
