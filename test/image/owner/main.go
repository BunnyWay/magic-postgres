// Command owner is the program of the image with an owner for the tests.
//
// The image cannot prove yet that it is the only instance, so its own program
// never restores. Here, the file OWNER decides. Never put this program into an
// image that somebody uses.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/supervisor"
)

func main() {
	args := os.Args[1:]
	if len(args) == 3 && args[0] == "archive" {
		if err := backup.Archive(context.Background(), args[1], args[2], os.Environ()); err != nil {
			fmt.Fprintln(os.Stderr, "TEST archive:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) > 0 && args[0] == "postgres" {
		args = args[1:]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	os.Exit(supervisor.RunAs(ctx, owner{}, os.Environ(), args, os.Stderr))
}

// owner agrees as long as the file exists. So a test can take the place away.
type owner struct{}

func (owner) Check(context.Context) error {
	_, err := os.Stat("/test/owner")
	return err
}
