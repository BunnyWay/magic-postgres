package backup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// archiveCase runs the command of Postgres for one file. The backup tool is a
// script.
type archiveCase struct {
	t       *testing.T
	a       archiving
	space   Space
	environ []string
}

func newArchiveCase(t *testing.T, script string) *archiveCase {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pgbackrest"), []byte("#!/bin/sh\necho x >> "+bin+"/calls\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	c := &archiveCase{t: t, a: archiving{Config: "/unused", Stopping: filepath.Join(bin, "stopping"), WAL: bin, Journal: testStore(t)}}
	c.environ = os.Environ()
	if _, err := c.a.Journal.Record(Push{File: at(1, 5).String(), At: now}); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *archiveCase) run(n uint64) error {
	c.t.Helper()
	content, err := json.Marshal(c.a)
	if err != nil {
		c.t.Fatal(err)
	}
	setup := filepath.Join(c.a.WAL, "setup.json")
	if err := os.WriteFile(setup, content, 0o600); err != nil {
		c.t.Fatal(err)
	}
	return archiveFile(context.Background(), setup, "pg_wal/"+at(1, n).String(), c.environ, func(string, int64) (Space, error) { return c.space, nil })
}

func (c *archiveCase) calls() int {
	content, _ := os.ReadFile(filepath.Join(c.a.WAL, "calls"))
	return strings.Count(string(content), "x")
}

// almostFull has a queue from file 6 to file 200.
var almostFull = Space{Total: 1 << 30, Free: 10 * mb, Queue: Queue{Files: 195, Bytes: 195 * mb, First: at(1, 6), Last: at(1, 200)}}

func TestArchiveGivesUpOnlyOnFullVolume(t *testing.T) {
	c := newArchiveCase(t, "echo 'ERROR: [082]: unexpected eof while reading line' >&2; exit 82")
	c.space = almostFull
	c.space.Free = 500 * mb
	if err := c.run(6); err == nil || c.a.Journal.mustRead(t).text() != "1:5 1:5 []" {
		t.Fatalf("a volume with space gives up changes: %v", err)
	}
	c.space = almostFull
	if err := c.run(6); err != nil || c.a.Journal.mustRead(t).text() != "1:5 1:200 [dropped 1:6-1:200]" {
		t.Fatalf("%v, %s", err, c.a.Journal.mustRead(t).text())
	}
	// The record has the other files too, so the tool does not run for them.
	before := c.calls()
	for n := uint64(7); n <= 200; n += 50 {
		if err := c.run(n); err != nil {
			t.Fatal(err)
		}
	}
	if c.calls() != before {
		t.Error("the tool runs for a file in the gap")
	}
	// A newer file is not in the decision.
	c.space.Queue = Queue{Files: 1, Bytes: mb, First: at(1, 201), Last: at(1, 201)}
	if err := c.run(201); err == nil || c.calls() == before {
		t.Errorf("the next file has no try: %v", err)
	}
}

// TestArchiveKeepsGoodUpload has a full volume, but S3 works.
func TestArchiveKeepsGoodUpload(t *testing.T) {
	c := newArchiveCase(t, "sleep 1")
	c.space = almostFull
	c.space.Free = 200 * mb
	if err := c.run(6); err != nil || c.a.Journal.mustRead(t).text() != "1:5 1:6 []" {
		t.Errorf("%v, %s", err, c.a.Journal.mustRead(t).text())
	}
}

// TestArchiveDoesNotWaitOnFullVolume ends an upload that has no end.
func TestArchiveDoesNotWaitOnFullVolume(t *testing.T) {
	c := newArchiveCase(t, "exec sleep 60")
	c.space = almostFull
	begin := time.Now()
	if err := c.run(6); err != nil || time.Since(begin) > 5*time.Second {
		t.Errorf("%v after %v", err, time.Since(begin))
	}
	if got := c.a.Journal.mustRead(t).text(); got != "1:5 1:200 [dropped 1:6-1:200]" {
		t.Error(got)
	}
}

// TestArchiveWithoutRecord cannot write. Postgres must keep the file.
func TestArchiveWithoutRecord(t *testing.T) {
	c := newArchiveCase(t, "exit 82")
	c.space = almostFull
	os.Remove(c.a.Journal.Path)
	if err := os.MkdirAll(filepath.Join(c.a.Journal.Path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := c.run(6); err == nil || !strings.Contains(err.Error(), "cannot record") {
		t.Errorf("%v", err)
	}
}

// TestArchiveDuringStop ends the upload because the container stops. This is
// not an outage of S3, and not a reason for a gap.
func TestArchiveDuringStop(t *testing.T) {
	c := newArchiveCase(t, "exec sleep 60")
	c.space = almostFull
	c.space.Free = 200 * mb
	if err := os.WriteFile(c.a.Stopping, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)
	if err := os.Chtimes(c.a.Stopping, past, past); err != nil {
		t.Fatal(err)
	}
	if err := c.run(6); err == nil || !strings.Contains(err.Error(), "stops") {
		t.Errorf("%v", err)
	}
	if j := c.a.Journal.mustRead(t); j.text() != "1:5 1:5 []" || !j.Outage.Since.IsZero() {
		t.Errorf("%+v", j)
	}
}
