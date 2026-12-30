// Command tls tests public TLS and ALLOWED_IPS on Magic Containers. The guide is
// test/platform/tls/README.md.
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

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/tls"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

const usage = `tls plan    -spec FILE
      Checks all inputs, and shows the plan. Starts nothing.
tls run     -spec FILE -root FOLDER -cli /PATH/bunny -home /HOME
      Creates one app, OPENS ITS PORT 5432 TO THE INTERNET, and removes both.
      MAGIC_POSTGRES_TLS_CASE=port-6432 opens port 6432 instead and checks the default policy first.
tls acme    -case staging|domain|production|no-port-80|web|renewal|production-renewal -spec FILE -root FOLDER -cli /PATH/bunny -home /HOME
      Creates one app, OPENS ITS PORTS 80 AND 5432 TO THE INTERNET, and removes all. The
      image orders one certificate, and ACCEPTS THE TERMS OF LET'S ENCRYPT. Only the case
      production uses the production directory, and its specification needs the result of
      a passed case staging. production also has no ALLOWED_IPS, so its app IS OPEN TO
      EVERYBODY WITH THE PASSWORD, and it needs a second computer. no-port-80 opens only 5432, and orders nothing.
      web runs NGINX on port 80 with automatic certificates off. renewal has a
      test authority in a second app, and OPENS ITS PORTS 14000 AND 14001.
      production-renewal is production, and then waits about 4 days for the renewal. After
      an interruption its APP STAYS, and the same command continues it.
tls cleanup -dir FOLDER/RUN -cli /PATH/bunny -home /HOME
      Removes what a dead run left. It creates nothing. It also ends production-renewal
      early: stop the tool first.
The code is 0 for a pass, 3 for a partial result, and 1 for a failure.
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
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(problems)
	fail := func(err error) int {
		fmt.Fprintln(problems, "tls:", err)
		return 1
	}
	var cli base.Process
	program := func() {
		flags.StringVar(&cli.Program, "cli", "", "absolute path of the Bunny CLI")
		flags.StringVar(&cli.Home, "home", "", "absolute path of the home folder with the login of the CLI")
	}
	parsed := func() bool { return flags.Parse(args[1:]) == nil && flags.NArg() == 0 }
	usable := func() error {
		if !filepath.IsAbs(cli.Program) || !filepath.IsAbs(cli.Home) {
			return fmt.Errorf("-cli and -home need absolute paths")
		}
		return nil
	}
	driver := func() *tls.Driver {
		return &tls.Driver{CLI: cli, Class: base.ClassPlatform, Time: base.Normal, Dial: witness.Direct,
			Log: func(s string) { fmt.Fprintln(out, time.Now().UTC().Format(time.TimeOnly), s) }}
	}
	// The signals stay caught during the cleanup.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	switch args[0] {
	case "plan", "run", "acme":
		file := flags.String("spec", "", "JSON file, see the README")
		var root, flow string
		if args[0] != "plan" {
			program()
			flags.StringVar(&root, "root", "", "folder for all runs, with an absolute path and the mode 700")
		}
		if args[0] == "acme" {
			flags.StringVar(&flow, "case", "", "staging, domain, production, no-port-80, web, renewal, or production-renewal")
		}
		if !parsed() {
			return 2
		}
		spec, err := tls.Load(*file)
		if err != nil {
			return fail(err)
		}
		if args[0] != "acme" {
			flow = os.Getenv("MAGIC_POSTGRES_TLS_CASE")
			if flow != "" && flow != string(tls.Port6432) {
				return fail(fmt.Errorf("unknown MAGIC_POSTGRES_TLS_CASE"))
			}
		}
		if args[0] == "plan" {
			if flow != "" {
				return fail(fmt.Errorf("for port 6432, use live plan with -only tls/port-6432"))
			}
			text, err := spec.Plan()
			if err != nil {
				return fail(err)
			}
			fmt.Fprint(out, text)
			return 0
		}
		if err := usable(); err != nil {
			return fail(err)
		}
		d := driver()
		d.Case = tls.Case(flow)
		if args[0] == "acme" && (flow == "" || d.Case == tls.Port6432) {
			return fail(fmt.Errorf("acme needs -case with an automatic certificate"))
		}
		s, err := d.Run(ctx, root, spec)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(out, "result=%s class=%s denial=%s endpoint=%s cleanup=%s\n", s.Result, s.Class, s.Denial, s.Endpoint, s.Cleanup)
		for _, m := range s.Missing {
			fmt.Fprintln(out, "missing:", m)
		}
		if s.Result != tls.Pass {
			return 3
		}
		return 0
	case "cleanup":
		program()
		dir := flags.String("dir", "", "folder of the run, with an absolute path")
		if !parsed() {
			return 2
		}
		if err := usable(); err != nil {
			return fail(err)
		}
		if err := driver().Cleanup(ctx, *dir); err != nil {
			return fail(err)
		}
		fmt.Fprintln(out, "cleanup=complete")
		return 0
	}
	fmt.Fprint(problems, usage)
	return 2
}
