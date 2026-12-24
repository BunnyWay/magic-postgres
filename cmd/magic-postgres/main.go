// Command magic-postgres is the first program in the container. It starts and
// watches Postgres.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/BunnyWay/magic-postgres/internal/supervisor"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "postgres" {
		args = args[1:]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	os.Exit(supervisor.Run(ctx, os.Environ(), args, os.Stderr))
}
