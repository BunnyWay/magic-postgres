// Command tuning shows a profile, and compares it with a running Postgres. It
// is a tool for tests and benchmarks. It never changes a database.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/tuning"
	"github.com/BunnyWay/magic-postgres/internal/tuning/capture"
)

const usage = `usage:
  tuning render  [-memory 1GB] [-cpu 1] [-volume 20GB] [-segment 1MB]
  tuning capture [-memory 1GB] [-cpu 1] [-volume 20GB]

render shows the settings for an amount of memory and CPU. capture connects with TUNING_DSN, and
writes the settings in effect as JSON.`

// dsn is the variable with the connection text. An option is visible to all
// users of the computer, so there is none.
const dsn = "TUNING_DSN"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, env func(string) string, out io.Writer) error {
	if len(args) == 0 || args[0] != "render" && args[0] != "capture" {
		return errors.New(usage)
	}
	var in tuning.Input
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Func("memory", "", bytes(&in.Memory))
	flags.Func("volume", "", bytes(&in.Volume))
	flags.Func("cpu", "", func(text string) error {
		n, err := strconv.ParseFloat(text, 64)
		if err != nil || !(n >= 0.001 && n <= 1024) {
			return errors.New("must be a number of CPUs, for example 1.5")
		}
		in.CPU = int64(math.Round(n * 1000))
		return nil
	})
	if args[0] == "render" {
		flags.Func("segment", "", bytes(&in.Segment))
	}
	if err := flags.Parse(args[1:]); err != nil {
		return fmt.Errorf("%w\n%s", err, usage)
	}
	if flags.NArg() > 0 {
		return errors.New(usage)
	}
	if args[0] == "render" {
		p, err := tuning.Resolve(in)
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, p.Render())
		return err
	}
	return compare(ctx, in, env(dsn), out)
}

func compare(ctx context.Context, in tuning.Input, address string, out io.Writer) error {
	if address == "" {
		return errors.New("set " + dsn + " to the connection text")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, address)
	if err != nil {
		return err // pgx removes the password.
	}
	defer c.Close(context.WithoutCancel(ctx))
	s, err := capture.Capture(ctx, c)
	if err != nil {
		return err
	}
	e, err := capture.NewEvidence(s, in)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(e); err != nil {
		return err
	}
	if len(e.Unsafe) > 0 {
		return errors.New("do not measure this database, because these settings are not on: " + strings.Join(e.Unsafe, ", "))
	}
	return nil
}

// bytes reads an amount as Postgres does: 1 GB is 1024 MB.
func bytes(to *int64) func(string) error {
	return func(text string) error {
		for unit, size := range map[string]int64{"MB": 1 << 20, "GB": 1 << 30} {
			if number, ok := strings.CutSuffix(text, unit); ok {
				n, err := strconv.ParseInt(number, 10, 64)
				if err != nil || n <= 0 || n > math.MaxInt64/size {
					break
				}
				*to = n * size
				return nil
			}
		}
		return errors.New("must be a whole number with MB or GB, for example 512MB")
	}
}
