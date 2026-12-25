// Command magic-postgres is the first program in the container. It starts and
// watches Postgres.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/control"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/supervisor"
)

func main() {
	args := os.Args[1:]
	// Postgres runs this for each change file: archive SETUP FILE
	if len(args) == 3 && args[0] == "archive" {
		if err := backup.Archive(context.Background(), args[1], args[2], os.Environ()); err != nil {
			fmt.Fprintf(os.Stderr, "%s A change file is not in S3 yet: %v.\n", message.Mark, err)
			os.Exit(1)
		}
		return
	}
	if code, ok := (console{os.Stdout, control.Ask}).run(context.Background(), args); ok {
		os.Exit(code)
	}
	if len(args) > 0 && args[0] == "postgres" {
		args = args[1:]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	os.Exit(supervisor.Run(ctx, os.Environ(), args, os.Stderr))
}
