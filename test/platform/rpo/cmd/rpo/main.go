// Command rpo checks the evidence of one crash test. The guide is
// test/platform/rpo/README.md. It never starts a program and never uses the network.
package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
)

const usage = `rpo blockers
      Shows what prevents a run on the platform. Ends with 3 while something does.
rpo check -dir FOLDER
      Checks the files of one run, and prints the verdict.
Codes: 0 pass, 1 fail, 2 wrong use, 3 no proof for the platform.
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, problems io.Writer) int {
	flags := flag.NewFlagSet("rpo", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("dir", "", "")
	if len(args) == 0 || flags.Parse(args[1:]) != nil || flags.NArg() > 0 || (args[0] == "check") != (*dir != "") {
		fmt.Fprint(problems, usage)
		return 2
	}
	switch args[0] {
	case "blockers":
		for _, b := range rpo.Blockers {
			fmt.Fprintln(out, "- "+b)
		}
		if len(rpo.Blockers) > 0 {
			return 3
		}
		return 0
	case "check":
		v, err := rpo.Check(*dir)
		if err != nil {
			fmt.Fprintln(problems, "rpo:", err)
			return 1
		}
		text, err := json.Marshal(v, jsontext.WithIndent("  "))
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
	fmt.Fprint(problems, usage)
	return 2
}
