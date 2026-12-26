// Command quickstart does the quick start of the README on Magic Containers. The guide is
// test/platform/quickstart/README.md.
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

	"github.com/BunnyWay/magic-postgres/test/platform/quickstart"
)

const usage = `quickstart run -dir FOLDER -cli /PATH/bunny -home /HOME -profile P -image NAME:TAG@sha256:DIGEST
               -registry ID -public-registry ID [-template sidecar|standalone] [-region DE] [-repo .]
      Creates one zone and one app for each template, and removes them. This costs money.
quickstart cleanup -dir FOLDER -cli /PATH/bunny -home /HOME -profile P
      Removes what a dead run left. It creates nothing.
-registry can read the private candidate. The public image of Docker Hub needs only -public-registry.
`

func main() {
	syscall.Umask(0o077)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, problems io.Writer) int {
	if len(args) == 0 || args[0] != "run" && args[0] != "cleanup" {
		fmt.Fprint(problems, usage)
		return 2
	}
	c := quickstart.Config{Log: out, Time: quickstart.Normal}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(problems)
	flags.Usage = func() { fmt.Fprint(problems, usage) }
	flags.StringVar(&c.Dir, "dir", "", "")
	flags.StringVar(&c.CLI, "cli", "", "")
	flags.StringVar(&c.Home, "home", "", "")
	flags.StringVar(&c.Profile, "profile", "", "")
	template := ""
	if args[0] == "run" {
		flags.StringVar(&c.Image, "image", "", "")
		flags.StringVar(&c.Registry, "registry", "", "")
		flags.StringVar(&c.PublicRegistry, "public-registry", "", "")
		flags.StringVar(&c.Region, "region", "DE", "")
		flags.StringVar(&c.Repo, "repo", ".", "")
		flags.StringVar(&template, "template", quickstart.Sidecar+","+quickstart.Standalone, "")
	}
	if flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
		return 2
	}
	c.Templates = strings.Split(template, ",")
	// The signals stay caught during the cleanup.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	var err error
	if args[0] == "cleanup" {
		err = quickstart.Cleanup(ctx, c)
	} else if c.Repo, err = filepath.Abs(c.Repo); err == nil {
		_, err = quickstart.Run(ctx, c)
	}
	if err != nil {
		fmt.Fprintln(problems, "quickstart:", err)
		return 1
	}
	fmt.Fprintln(out, "result=pass cleanup=complete")
	return 0
}
