// Command inside runs in a disposable local container, as the user postgres. It uses
// the schedule and the deletion of the product.
//
//	inside prepare DATA          writes the configuration and the setup of the archive
//	inside step DATA OFFSET      one step of the schedule, OFFSET from now. Never deletes.
//	inside expire DATA PHRASE    one step now, WITH the deletion. Needs the exact phrase.
//
// It is not a part of the image. The image always has the deletion on.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/settings"
)

const (
	folder = "/run/magic-postgres"
	// The tool makes a backup only if the archive command has the word pgbackrest.
	setupPath = folder + "/pgbackrest-archive.json"
	job       = "/job.json"
)

// setup is the file that "magic-postgres archive" reads.
type setup struct {
	Config, Stopping, WAL string
	Journal               backup.Store
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Println("inside:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) < 2 {
		return errors.New("the command is not complete")
	}
	var j struct {
		Endpoint, Zone, Key, Name, Phrase, Passphrase string
		SystemID                                      uint64 `json:",string"`
		SegmentSize                                   int64
		Days                                          int
	}
	text, err := os.ReadFile(job)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(text, &j); err != nil {
		return err
	}
	data := args[1]
	c := backup.Config{Endpoint: j.Endpoint, Region: backup.Region(j.Endpoint), Bucket: j.Zone, SecretKey: backup.Secret(j.Key),
		Passphrase: backup.Secret(j.Passphrase), Name: j.Name, Days: j.Days, Data: data, Spool: data + ".backup/spool", Socket: "/var/run/postgresql", Port: "5432", User: "postgres"}
	s := setup{Config: folder + "/backup.conf", Stopping: folder + "/stopping", WAL: filepath.Join(data, "pg_wal"),
		Journal: backup.Store{Path: data + ".backup/journal.json", SystemID: j.SystemID, SegmentSize: j.SegmentSize}}
	environ := settings.Strip(os.Environ())
	r := &backup.Runner{
		Tool: backup.Tool{Config: s.Config, Command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Env = environ
			return cmd
		}},
		Store: s.Journal, WAL: s.WAL, Days: j.Days,
		Want:   backup.Want{SystemID: j.SystemID, Major: "19", SegmentSize: j.SegmentSize},
		Report: func(m message.Message, details ...string) { fmt.Println(m.Code, details) },
		Now:    time.Now, Every: time.Second, Arrival: time.Minute,
	}
	switch {
	case args[0] == "prepare" && len(args) == 2:
		if err := c.Write(s.Config, os.Getgid()); err != nil {
			return err
		}
		content, err := json.Marshal(s)
		if err != nil {
			return err
		}
		return os.WriteFile(setupPath, content, 0o600)
	case args[0] == "step" && len(args) == 3:
		offset, err := time.ParseDuration(args[2])
		if err != nil {
			return err
		}
		r.Now = func() time.Time { return time.Now().Add(offset) }
	case args[0] == "expire" && len(args) == 3:
		if j.Phrase == "" || args[2] != j.Phrase || j.Name == "" || j.Zone == "" {
			return errors.New("the deletion needs the exact phrase")
		}
		if os.Getenv("LD_PRELOAD") != "" || os.Getenv("FAKETIME_TIMESTAMP_FILE") != "" {
			return errors.New("the deletion needs the correct clock")
		}
		r.DeleteOld = true
	default:
		return errors.New("nobody knows this command")
	}
	r.Step(context.Background())
	return nil
}
