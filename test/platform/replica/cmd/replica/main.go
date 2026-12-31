// Command replica tests a read-only replica on Magic Containers.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/replica"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "select setup, address, faults or cleanup")
		os.Exit(2)
	}
	var c replica.Config
	var cli base.Process
	flag.StringVar(&cli.Program, "cli", "", "absolute path of the Bunny CLI")
	flag.StringVar(&cli.Home, "home", "", "home folder of the CLI")
	flag.StringVar(&c.Profile, "profile", "", "CLI profile")
	flag.StringVar(&c.Repo, "repo", ".", "checkout with the replica guide")
	flag.StringVar(&c.Registry, "public-registry", "", "public Docker Hub registry")
	flag.StringVar(&c.Registry, "registry", "", "public Docker Hub registry")
	flag.StringVar(&c.Image, "image", "", platform.ImageForm)
	region := flag.String("region", "", platform.RegionHelp())
	other := flag.String("other-region", "", "second replica region for address")
	allowance := flag.Float64("allowance-usd", 0, "allowance of this run in USD")
	root := flag.String("root", "", "private folder for the run")
	flag.CommandLine.Parse(os.Args[2:])
	if flag.NArg() != 0 || *root == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := os.MkdirAll(*root, 0700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	c.Region = platform.Place(*region)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := replica.Execute(ctx, cli, *root, os.Args[1], c, platform.Place(*other), *allowance); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
