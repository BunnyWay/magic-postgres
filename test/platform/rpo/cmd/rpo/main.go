// Command rpo runs the crash test, and checks its evidence. The guide is
// test/platform/rpo/README.md.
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

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
)

const usage = `rpo plan -profile P -registry ID -image NAME:TAG@sha256:DIGEST -allowance-usd N -region R [-minutes 60] [-cleanup-minutes 60] [-pause-ms 200] [-hold-seconds 0]
      Dry run: shows the names and the settings. Starts nothing.
rpo run  (the same options) -dir NEW_FOLDER -cli /PATH/bunny -home /HOME [-repo .]
      Creates one zone and two private apps, measures the loss of a crash, removes
      everything, and prints the verdict.
rpo cleanup -dir FOLDER -cli /PATH/bunny -home /HOME
      Removes what a dead run left. It creates nothing.
rpo check -dir FOLDER/evidence
      Checks the files of one run, and prints the verdict. Starts nothing.
rpo blockers
      Shows what prevents a run on the platform. Ends with 3 while something does.
Codes: 0 pass, 1 fail, 2 wrong use, 3 no proof for the platform.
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
	flags := flag.NewFlagSet("rpo", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	fail := func(err error) int {
		fmt.Fprintln(problems, "rpo:", err)
		return 1
	}
	s := rpo.Spec{Class: rpo.Platform}
	var dir string
	var cli base.Process
	repo := "."
	options := map[string]func(){
		"spec": func() {
			flags.StringVar(&s.Profile, "profile", "", "")
			flags.StringVar(&s.Registry, "registry", "", "")
			flags.StringVar(&s.Image, "image", "", "")
			flags.StringVar((*string)(&s.Region), "region", "", platform.RegionHelp())
			flags.IntVar(&s.Minutes, "minutes", 60, "")
			flags.IntVar(&s.Cleanup, "cleanup-minutes", 60, "")
			flags.IntVar(&s.PauseMS, "pause-ms", 200, "")
			flags.IntVar(&s.HoldS, "hold-seconds", 0, "")
			flags.Float64Var(&s.Allowance, "allowance-usd", 0, "")
		},
		"dir": func() { flags.StringVar(&dir, "dir", "", "") },
		"cli": func() {
			flags.StringVar(&cli.Program, "cli", "", "")
			flags.StringVar(&cli.Home, "home", "", "")
		},
		"repo": func() { flags.StringVar(&repo, "repo", repo, "") },
	}
	sets := map[string][]string{"plan": {"spec"}, "run": {"spec", "dir", "cli", "repo"}, "cleanup": {"dir", "cli"}, "check": {"dir"}, "blockers": {}}
	set, known := sets[args[0]]
	for _, name := range set {
		options[name]()
	}
	needsDir := flags.Lookup("dir") != nil
	if !known || flags.Parse(args[1:]) != nil || flags.NArg() > 0 || needsDir && dir == "" {
		fmt.Fprint(problems, usage)
		return 2
	}
	// The signals stay caught during the cleanup.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	driver := host.Driver{CLI: cli, Dir: dir, Repo: repo, Shape: base.Recorded, Time: base.Normal, Class: host.RealClass,
		Log: func(text string) { fmt.Fprintln(out, text) }}

	switch args[0] {
	case "plan":
		text, err := host.Plan(host.LossConfig(s))
		if err != nil {
			return fail(err)
		}
		fmt.Fprint(out, text)
		return 0
	case "run":
		driver.Config = host.LossConfig(s)
		fmt.Fprintf(out, "If this process dies: rpo cleanup -dir %q -cli %q -home %q\n", dir, cli.Program, cli.Home)
		if _, err := driver.Run(ctx); err != nil {
			return fail(err)
		}
		return check(filepath.Join(dir, "evidence"), out, problems)
	case "cleanup":
		if err := driver.Cleanup(ctx); err != nil {
			return fail(err)
		}
		fmt.Fprintln(out, "cleanup=complete")
		return 0
	case "check":
		return check(dir, out, problems)
	}
	if len(rpo.Blockers) == 0 {
		fmt.Fprintln(out, "Nothing blocks a run on the platform.")
		return 0
	}
	for _, b := range rpo.Blockers {
		fmt.Fprintln(out, "- "+b)
	}
	return 3
}

func check(dir string, out, problems io.Writer) int {
	v, err := rpo.Check(dir)
	var text []byte
	if err == nil {
		text, err = v.Text()
	}
	if err != nil {
		fmt.Fprintln(problems, "rpo:", err)
		return 1
	}
	fmt.Fprintf(out, "%s\n", text)
	switch v.Result {
	case rpo.Pass:
		return 0
	case rpo.Fail:
		return 1
	}
	return 3
}
