// Command retention tests the deletion of old backups on Bunny Storage. The guide is
// test/platform/retention/README.md.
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

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/retention"
)

const usage = `retention plan -spec FILE
      Checks all inputs, and shows the plan. Starts nothing.
retention run -dir NEW_FOLDER -cli /PATH/bunny -home /HOME -profile P -region R [-image NAME@sha256:DIGEST] [-passphrase] [-repo .]
      Creates one storage zone, does the test in it with local containers, and removes it.
      Without -image, it builds the project. With -passphrase, the backups are encrypted.
retention cleanup -dir FOLDER -cli /PATH/bunny -home /HOME -profile P
      Removes the zone of a run that died. It creates nothing.
The code is 0 for a correct result, 1 for a problem, and 2 for a wrong command.
`

func main() {
	syscall.Umask(0o077)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, problems io.Writer) int {
	wrong := func() int {
		fmt.Fprint(problems, usage)
		return 2
	}
	if len(args) == 0 {
		return wrong()
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(problems)
	fail := func(err error) int {
		fmt.Fprintln(problems, "retention:", err)
		return 1
	}
	var cli base.Process
	var dir, profile string
	zone := func() {
		flags.StringVar(&dir, "dir", "", "folder of the run, with an absolute path")
		flags.StringVar(&cli.Program, "cli", "", "absolute path of the Bunny CLI")
		flags.StringVar(&cli.Home, "home", "", "absolute path of the home folder with the login of the CLI")
		flags.StringVar(&profile, "profile", "", "profile of the CLI")
	}
	parsed := func() bool { return flags.Parse(args[1:]) == nil && flags.NArg() == 0 }
	// The signals stay caught during the cleanup.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	switch args[0] {
	case "plan":
		spec := flags.String("spec", "", "file with the specification")
		if !parsed() || *spec == "" {
			return wrong()
		}
		text, err := retention.Plan(*spec, time.Now())
		if err != nil {
			return fail(err)
		}
		fmt.Fprint(out, text)
		return 0
	case "run":
		zone()
		l := live{out: out, connect: retention.Bunny, pause: 2 * time.Second}
		var region base.Place
		flags.StringVar((*string)(&region), "region", "", platform.RegionHelp())
		flags.StringVar(&l.image, "image", "", "image with a digest")
		flags.BoolVar(&l.encrypted, "passphrase", false, "encrypt the backups")
		flags.StringVar(&l.repo, "repo", ".", "this repository")
		if !parsed() {
			return wrong()
		}
		l.sandbox = sandbox(cli, profile, dir, out)
		l.sandbox.Region = region
		err := l.run(ctx)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(out, "result=pass evidence="+filepath.Join(dir, base.EvidenceDir, "summary.json"))
		return 0
	case "cleanup":
		if zone(); !parsed() {
			return wrong()
		}
		s := sandbox(cli, profile, dir, out)
		if err := s.Load(); err != nil {
			return fail(err)
		}
		if err := s.Remove(ctx); err != nil {
			return fail(err)
		}
		fmt.Fprintln(out, "cleanup=complete")
		return 0
	}
	return wrong()
}
