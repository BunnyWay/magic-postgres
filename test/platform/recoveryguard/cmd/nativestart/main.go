// Command nativestart proves the refusal of an empty volume with an existing backup, and
// the restore after an approval, in the own start of the platform. The guide is
// test/platform/recoveryguard/NATIVE.md.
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
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/recoveryguard"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

const usage = `nativestart plan -profile P -registry ID -image NAME:TAG@sha256:DIGEST -allowance-usd N -region R [-minutes 30]
      Dry run: shows the names, the searches, and the settings. Starts nothing.
nativestart run  (the same options) -root FOLDER -cli /PATH/bunny -home /HOME
      Creates one zone and two private apps, reads their logs, and removes everything.
      It never restores a backup, and never sets an approval.
nativestart restore-plan  (the options of plan) [-group G]
      Dry run of the restore cases.
nativestart restore  (the options of run) [-group G] [-files 900] [-repo .]
      Restores lost volumes with the approval from the log. The group load also restarts
      its source during writes. The group deletion lets the image delete old backups, and
      needs Docker. All groups run at the same time, each one in its own folder below the
      root folder.
      The allowance is for each group.
nativestart cleanup -root FOLDER -cli /PATH/bunny -home /HOME
      Removes what all dead runs below the root folder left. It leaves a run that works.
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
	if len(args) == 0 || !slices.Contains([]string{"plan", "run", "restore-plan", "restore", "cleanup"}, args[0]) {
		fmt.Fprint(problems, usage)
		return 2
	}
	restore, dry := strings.HasPrefix(args[0], "restore"), strings.HasSuffix(args[0], "plan")
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(problems)
	fail := func(err error) int {
		fmt.Fprintln(problems, "nativestart:", err)
		return 1
	}
	var c recoveryguard.Config
	var cli host.Process
	var root, group, repo string
	files, groups, minutes := 0, recoveryguard.GroupNames, 30
	if restore {
		minutes = 45
		flags.StringVar(&group, "group", "", "only this group: "+strings.Join(groups, ", "))
	}
	if args[0] == "restore" {
		flags.IntVar(&files, "files", recoveryguard.DefaultFiles, "change files for the interrupted restore")
		flags.StringVar(&repo, "repo", ".", "this repository, for the group deletion")
	}
	if args[0] != "cleanup" {
		flags.StringVar(&c.Profile, "profile", "", "profile of the CLI")
		flags.StringVar(&c.Image, "image", "", "image with a tag and a digest")
		flags.StringVar(&c.Registry, "registry", "", "ID of the registry")
		flags.StringVar((*string)(&c.Region), "region", "", platform.RegionHelp())
		flags.IntVar(&c.Minutes, "minutes", minutes, "time limit of the test, without the cleanup")
		flags.Float64Var(&c.Allowance, "allowance-usd", 0, "careful guess for this run, or for each group")
	}
	if !dry {
		flags.StringVar(&cli.Program, "cli", "", "absolute path of the Bunny CLI")
		flags.StringVar(&cli.Home, "home", "", "absolute path of the home folder with the login of the CLI")
		flags.StringVar(&root, "root", "", "folder for all runs, with an absolute path and the mode 700")
	}
	if flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
		return 2
	}
	if group != "" {
		if !slices.Contains(groups, group) {
			return fail(errors.New("-group must be one of " + strings.Join(groups, ", ")))
		}
		groups = []string{group}
	}
	if dry {
		text, err := recoveryguard.NativePlan(c)
		if restore {
			text, err = recoveryguard.RestorePlan(c, groups)
		}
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
	driver := func(prefix string, time host.Timing) *recoveryguard.Driver {
		return &recoveryguard.Driver{CLI: cli, Class: reliability.ClassPlatform, Time: time,
			Log: func(s string) { fmt.Fprintln(out, prefix+s) }}
	}
	switch args[0] {
	case "cleanup":
		if err := driver("", host.Normal).CleanupAll(ctx, root); err != nil {
			return fail(err)
		}
		fmt.Fprintln(out, "cleanup=complete")
		return 0
	case "restore":
		fine := host.Normal
		fine.Poll = 5 * time.Second // The times to the first query depend on it.
		results, err := recoveryguard.RunGroups(ctx, root, c, groups, func(group string) *recoveryguard.Restore {
			return &recoveryguard.Restore{Driver: driver("["+group+"] ", fine), Group: group, Files: files, Repo: repo}
		})
		for _, s := range results {
			fmt.Fprintf(out, "group=%s result=%s class=%s times=%v fencing=%s cleanup=%s\n", s.Group, s.Result, s.Class, s.Times, s.Fencing, s.Cleanup)
		}
		if err != nil {
			return fail(err)
		}
		return 0
	}
	s, err := recoveryguard.Native{Driver: driver("", host.Normal)}.Run(ctx, root, c)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(out, "result=%s class=%s native_refusal=%s database=%s restore=%s fencing=%s cleanup=%s\n",
		s.Result, s.Class, s.Refusal, s.Database, s.Restore, s.Fencing, s.Cleanup)
	return 0
}
