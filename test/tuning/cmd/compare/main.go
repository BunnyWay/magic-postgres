// Command compare measures limits for the change files. See the README of
// test/tuning.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/tuning/capture"
	compare "github.com/BunnyWay/magic-postgres/test/tuning"
)

const usage = `usage:
  compare local    -image IMAGE -out FILE [-rounds 3] [-device /dev/DISK] [-rate 10mb] [load options]
  compare summary  < FILE
  compare workload [-part N] [load options]
  compare drain
  compare logs     -limit 20 < ANSWER

local compares disposable containers on this computer. workload runs the same
load once on the new, empty server in TUNING_DSN. With -part 1 or more, it only
updates other rows, and shows each confirmed update. drain waits there until the
archive has all change files. logs prints only numbers.
The load options are -rows, -updates, -updates-per-second, and -clients.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, env func(string) string, in io.Reader, out, log io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	w := compare.Workload{Rows: 900_000, Updates: 2000, Rate: 50, Clients: 8}
	var m compare.Machine
	var file string
	var rounds, limit, part int
	switch args[0] {
	case "local":
		flags.StringVar(&m.Image, "image", "", "")
		flags.StringVar(&m.Memory, "memory", "1g", "")
		flags.StringVar(&m.CPUs, "cpus", "1", "")
		flags.StringVar(&m.Device, "device", "", "")
		flags.StringVar(&m.Rate, "rate", "10mb", "")
		flags.StringVar(&file, "out", "", "")
		flags.IntVar(&rounds, "rounds", 3, "")
		fallthrough
	case "workload":
		if args[0] == "workload" {
			flags.IntVar(&part, "part", 0, "")
		}
		flags.IntVar(&w.Rows, "rows", w.Rows, "")
		flags.IntVar(&w.Updates, "updates", w.Updates, "")
		flags.IntVar(&w.Rate, "updates-per-second", w.Rate, "")
		flags.IntVar(&w.Clients, "clients", w.Clients, "")
	case "logs":
		flags.IntVar(&limit, "limit", 0, "")
	case "summary", "drain":
	default:
		return errors.New(usage)
	}
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() > 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "logs":
		if limit < 1 {
			return errors.New("give -limit with the limit of the request")
		}
		h, err := compare.CountAnswer(in, limit)
		if err != nil {
			return err
		}
		return write(out, h)
	case "summary":
		var r compare.Report
		if err := json.NewDecoder(in).Decode(&r); err != nil {
			return err
		}
		_, err := io.WriteString(out, r.Summary())
		return err
	case "workload":
		if part > 0 {
			w.Progress = log
		}
		return workload(ctx, env("TUNING_DSN"), w, part, out)
	case "drain":
		if env("TUNING_DSN") == "" {
			return errors.New("set TUNING_DSN to the connection text of the test server")
		}
		seconds, settled, err := compare.Drain(ctx, env("TUNING_DSN"))
		if err != nil {
			return err
		}
		return write(out, map[string]any{"drain_seconds": seconds, "settled_wal_bytes": settled})
	}
	if m.Image == "" || file == "" || rounds < 1 {
		return errors.New(usage)
	}
	if m.Device == "" {
		m.Rate = ""
	}
	r, err := compare.Compare(ctx, m, w, rounds, func(r compare.Report) error {
		f, err := os.Create(file)
		if err != nil {
			return err
		}
		return errors.Join(write(f, r), f.Close())
	}, log)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, r.Summary())
	return err
}

// workload measures one server. It cannot kill or stop it.
func workload(ctx context.Context, dsn string, w compare.Workload, part int, out io.Writer) error {
	if dsn == "" {
		return errors.New("set TUNING_DSN to the connection text of a new, empty server")
	}
	if err := w.Check(); err != nil {
		return err
	}
	if part > 0 {
		p, err := w.Update(ctx, dsn, "update", part)
		if err != nil {
			return err
		}
		return write(out, p)
	}
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err // pgx removes the password.
	}
	defer c.Close(context.WithoutCancel(ctx))
	if err := compare.Empty(ctx, c); err != nil {
		return err
	}
	s, err := capture.Capture(ctx, c)
	if err != nil {
		return err
	}
	if unsafe := s.Unsafe(); len(unsafe) > 0 {
		return fmt.Errorf("these settings are not on: %v", unsafe)
	}
	load, err := w.Load(ctx, dsn)
	if err != nil {
		return err
	}
	update, err := w.Update(ctx, dsn, "update", 0)
	if err != nil {
		return err
	}
	if err := w.Verify(ctx, dsn, w.Updates); err != nil {
		return err
	}
	return write(out, map[string]any{"workload": w, "settings": s, "load": load, "update": update})
}

func write(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
