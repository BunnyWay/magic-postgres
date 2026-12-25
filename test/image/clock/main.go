// Command clock makes one step of the backup schedule at a different time. The
// tests copy it into the image, because the schedule needs days. It deletes old
// backups, and the program of the image does not.
//
//	clock DAYS_LATER DAYS_TO_KEEP
//
// It prints one line for each event.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/message"
)

func main() {
	later, err1 := strconv.Atoi(os.Args[1])
	days, err2 := strconv.Atoi(os.Args[2])
	// The program of the image writes this file for the archive command.
	content, err3 := os.ReadFile("/run/magic-postgres/pgbackrest-archive.json")
	var setup struct {
		Config, WAL string
		Journal     backup.Store
	}
	err4 := json.Unmarshal(content, &setup)
	for _, err := range []error{err1, err2, err3, err4} {
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
	}
	r := &backup.Runner{
		Tool:  backup.Tool{Config: setup.Config, Command: exec.CommandContext},
		Store: setup.Journal, WAL: setup.WAL, Days: days, DeleteOld: true,
		Want:   backup.Want{SystemID: setup.Journal.SystemID, Major: "19", SegmentSize: setup.Journal.SegmentSize},
		Report: func(m message.Message, details ...string) { fmt.Println(m.Code, details) },
		Now:    func() time.Time { return time.Now().Add(time.Duration(later) * 24 * time.Hour) },
		Every:  time.Second, Arrival: time.Minute,
	}
	r.Step(context.Background())
}
