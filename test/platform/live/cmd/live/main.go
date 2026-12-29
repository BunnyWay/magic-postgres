// Command live runs all live tests of a release on one image. The guide is
// test/platform/README.md.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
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
live evidence OPTIONS [-root FOLDER]...  Writes the release record. Starts nothing.
live record OPTIONS -only TEST/RUN -result pass|fail -evidence FILE -gone FILE [-value NAME=NUMBER]...
                      Saves the result of a test by hand.
OPTIONS: -image NAME:TAG@sha256:DIGEST -commit COMMIT -root FOLDER
         -profile NAME -registry ID -public-registry ID [-previous NAME:TAG@sha256:DIGEST]
         [-restore-80gb "yes: REASON" or "no: REASON"]
         [-regions R,R] [-only TEST[/RUN],...] [-parallel 4] [-cli PATH] [-home PATH] [-repo .]
An image is bunnyway/magic-postgres:TAG@sha256:DIGEST. -previous is the last release. Only the runs with an update need it.
The release excludes runs over 120 minutes. Use -only TEST/RUN with a separate root for one long run.
-only restore-size/80gb needs -restore-80gb "yes: REASON". The reason is a public text.
The runs use the regions of the setting in test/platform/region.go in turn. -regions selects some of them. The root folder keeps them.
With -only TEST/RUN and one region, this run gets a new attempt in that region. The setting also has the region of each storage zone.
-registry and -public-registry are the same ID: Docker Hub without a login.
The code is 0 if the verdict is pass, 1 for a failure, 2 for a wrong command, and 3 if a result is missing.
`

func main() {
	syscall.Umask(0o077)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, problems io.Writer) int {
	if len(args) == 0 || !slices.Contains([]string{"plan", "run", "table", "evidence", "record"}, args[0]) {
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
	var roots []string
	flags.Func("root", "", func(root string) error {
		c.Root = root
		roots = append(roots, root)
		return nil
	})
	flags.StringVar(&c.Profile, "profile", "", "")
	flags.StringVar(&c.Registry, "registry", "", "")
	flags.StringVar(&c.PublicRegistry, "public-registry", "", "")
	flags.IntVar(&c.Parallel, "parallel", 4, "")
	flags.StringVar(&c.CLI, "cli", "", "")
	flags.StringVar(&c.Home, "home", os.Getenv("HOME"), "")
	flags.StringVar(&c.Repo, "repo", ".", "")
	flags.Func("only", "", func(s string) error { c.Only = append(c.Only, strings.Split(s, ",")...); return nil })
	flags.Func("restore-80gb", "", func(s string) (err error) { c.Restore80GB, err = live.ParseAnswer(s); return err })
	flags.Func("regions", "", func(s string) (err error) { c.Regions, err = live.ParseRegions(s); return err })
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
	if args[0] == "evidence" && len(c.Only) != 0 {
		return fail(errors.New("evidence needs the complete release list"))
	}
	runs, err = c.Round(runs)
	if err != nil {
		return fail(err)
	}
	var report live.Report
	switch args[0] {
	case "evidence":
		text, err := c.Evidence(runs, roots)
		if err != nil {
			return fail(err)
		}
		if _, err := io.WriteString(out, text); err != nil {
			return fail(err)
		}
		return 0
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
		if err != nil || !filepath.IsAbs(c.CLI) || !filepath.IsAbs(c.Home) {
			return fail(errors.New("-cli and -home need absolute paths"))
		}
		report, err = c.Run(runs)
	}
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(out, "%s\nverdict=%s\n", report.Text(), report.Verdict())
	return map[string]int{"pass": 0, "fail": 1}[report.Verdict()] + map[bool]int{true: 3}[report.Verdict() == "open"]
}
