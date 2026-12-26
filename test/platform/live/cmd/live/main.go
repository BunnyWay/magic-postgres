// Command live runs all live tests of a release on one image. The guide is
// test/platform/README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/live"
)

const usage = `live plan   OPTIONS   Shows the tests, their order, time and cost. Starts nothing.
live run    OPTIONS   Starts all tests that did not pass yet. This costs money, and opens public ports for a short time.
live table  OPTIONS   Shows the results. Starts nothing.
live record OPTIONS -only TEST/RUN -result pass|fail -evidence FILE -gone FILE [-value NAME=NUMBER]...
                      Saves the result of a test by hand.
OPTIONS: -image NAME:TAG@sha256:DIGEST -previous NAME:TAG@sha256:DIGEST -commit COMMIT -root FOLDER
         -profile NAME -registry ID -public-registry ID
         [-only TEST[/RUN],...] [-parallel 4] [-accept-staging-terms] [-cli PATH] [-readme-cli PATH] [-home PATH] [-repo .]
-image can also be bunnyway/magic-postgres:TAG@sha256:DIGEST, but only with -only quick-start,retention/default-days.
-readme-cli is the CLI with the version that the README names. The runs with its commands need it.
The code is 0 if the verdict is pass, 1 for a failure, 2 for a wrong command, and 3 if a result is missing.
`

func main() {
	syscall.Umask(0o077)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, problems io.Writer) int {
	if len(args) == 0 || !slices.Contains([]string{"plan", "run", "table", "record"}, args[0]) {
		fmt.Fprint(problems, usage)
		return 2
	}
	c := live.Config{Out: out, Poll: 5 * time.Second}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(problems)
	flags.Usage = func() { fmt.Fprint(problems, usage) }
	flags.StringVar(&c.Image, "image", "", "")
	flags.StringVar(&c.Previous, "previous", "", "")
	flags.StringVar(&c.Commit, "commit", "", "")
	flags.StringVar(&c.Root, "root", "", "")
	flags.StringVar(&c.Profile, "profile", "", "")
	flags.StringVar(&c.Registry, "registry", "", "")
	flags.StringVar(&c.PublicRegistry, "public-registry", "", "")
	flags.IntVar(&c.Parallel, "parallel", 4, "")
	flags.StringVar(&c.CLI, "cli", "", "")
	flags.StringVar(&c.ReadmeCLI, "readme-cli", "", "")
	flags.StringVar(&c.Home, "home", os.Getenv("HOME"), "")
	flags.StringVar(&c.Repo, "repo", ".", "")
	flags.Func("only", "", func(s string) error { c.Only = append(c.Only, strings.Split(s, ",")...); return nil })
	staging := flags.Bool("accept-staging-terms", false, "")
	var result, evidence, gone string
	var values []live.Measured
	if args[0] == "record" {
		flags.StringVar(&result, "result", "", "")
		flags.StringVar(&evidence, "evidence", "", "")
		flags.StringVar(&gone, "gone", "", "")
		flags.Func("value", "", func(s string) error {
			name, text, _ := strings.Cut(s, "=")
			number, err := strconv.ParseFloat(text, 64)
			values = append(values, live.Measured{Name: name, Value: number})
			return err
		})
	}
	if flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(problems, "live:", err)
		return 1
	}
	if *staging {
		c.Options = append(c.Options, "accept-staging-terms")
	}
	if c.ReadmeCLI != "" {
		c.Options = append(c.Options, "readme-cli")
	}
	runs, err := live.List()
	if err != nil {
		return fail(err)
	}
	if c.Repo, err = filepath.Abs(c.Repo); err != nil {
		return fail(err)
	}
	if err := c.Check(); err != nil {
		return fail(err)
	}
	// The signals stay caught during the cleanup of the tools.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	var report live.Report
	switch args[0] {
	case "plan":
		text, err := c.Plan(runs)
		if err != nil {
			return fail(err)
		}
		fmt.Fprint(out, text)
		return 0
	case "record":
		if len(c.Only) != 1 {
			return fail(errors.New("record needs -only with one run"))
		}
		if err := c.Record(runs, c.Only[0], result, values, evidence, gone); err != nil {
			return fail(err)
		}
		report, err = c.Table(runs)
	case "table":
		report, err = c.Table(runs)
	case "run":
		if c.CLI == "" {
			c.CLI, err = exec.LookPath("bunny")
		}
		if err != nil || !filepath.IsAbs(c.CLI) || !filepath.IsAbs(c.Home) || c.ReadmeCLI != "" && !filepath.IsAbs(c.ReadmeCLI) {
			return fail(errors.New("-cli, -readme-cli and -home need absolute paths"))
		}
		report, err = c.Start(ctx, runs)
	}
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(out, "%s\nverdict=%s\n", report.Text(), report.Verdict())
	return map[string]int{"pass": 0, "fail": 1}[report.Verdict()] + map[bool]int{true: 3}[report.Verdict() == "open"]
}
