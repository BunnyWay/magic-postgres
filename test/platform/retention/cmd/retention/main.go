// Command retention checks a test of the deletion of old backups. It cannot connect to
// anything. The guide is test/platform/retention/README.md.
package main

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/retention"
)

const usage = `retention plan -spec FILE
      Checks all inputs, and shows the plan. Starts nothing.
retention run
      Always refuses, and shows what is missing for bunny.net.
The code is 0 for a correct plan, 1 for a problem, 2 for a wrong command, and 3 for blocked.
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, problems io.Writer) int {
	switch {
	case len(args) == 3 && args[0] == "plan" && args[1] == "-spec":
		text, err := retention.Plan(args[2], time.Now())
		if err != nil {
			fmt.Fprintln(problems, "retention:", err)
			return 1
		}
		fmt.Fprint(out, text)
		return 0
	case len(args) > 0 && args[0] == "run":
		fmt.Fprint(problems, retention.Blocked())
		return 3
	}
	fmt.Fprint(problems, usage)
	return 2
}
