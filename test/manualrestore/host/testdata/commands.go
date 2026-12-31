// The tests start the simulated programs without the full test package.
package main

import (
	"syscall"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake/command"
)

func main() {
	code, ok := command.Main()
	if !ok {
		panic("unknown command")
	}
	syscall.Exit(code) // With -race, os.Exit sleeps for a second.
}
