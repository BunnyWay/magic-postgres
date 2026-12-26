package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/docker"
	compare "github.com/BunnyWay/magic-postgres/test/tuning"
)

func try(t *testing.T, dsn, in string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(t.Context(), args, func(string) string { return dsn }, strings.NewReader(in), &out, io.Discard)
	return out.String(), err
}

func TestRefusesWrongOptions(t *testing.T) {
	for _, args := range [][]string{nil, {"other"}, {"local"}, {"local", "-image", "a"}, {"logs"}, {"logs", "-limit", "0"},
		{"logs", "-rows", "5000"}, {"workload"}, {"drain"}, {"summary", "file"}} {
		if _, err := try(t, "", "[]", args...); err == nil {
			t.Errorf("%v has no error", args)
		}
	}
}

func TestLogsPrintsOnlyNumbers(t *testing.T) {
	out, err := try(t, "", `[{"text": "max_wal_size hunter2", "hunter2": 1}]`, "logs", "-limit", "1")
	if err != nil || strings.Contains(out, "hunter2") || !strings.Contains(out, `"capped": true`) {
		t.Errorf("%s, %v", out, err)
	}
}

// The load must never run on a server that somebody uses.
func TestWorkloadNeedsANewServer(t *testing.T) {
	docker.Need(t)
	d := docker.Start(t, docker.Options{Image: "postgres:19-trixie",
		Env: map[string]string{"POSTGRES_PASSWORD": "test", "POSTGRES_INITDB_ARGS": "--wal-segsize=1"}})
	var dsn string
	var c *pgx.Conn
	var err error
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		var address string
		if address, err = d.Address(); err != nil {
			continue
		}
		dsn = "postgres://postgres:test@" + address + "/postgres?sslmode=disable"
		if c, err = pgx.Connect(t.Context(), dsn); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	small := []string{"workload", "-rows", "5000", "-updates", "50"}
	out, err := try(t, dsn, "", small...)
	if err != nil || !strings.Contains(out, `"wal_bytes"`) || strings.Contains(out, "postgres://") {
		t.Fatalf("%s, %v", out, err)
	}
	var result, progress bytes.Buffer
	err = run(t.Context(), append(small, "-part", "1"), func(string) string { return dsn }, strings.NewReader(""), &result, &progress)
	if err != nil || strings.Contains(result.String(), `"load"`) {
		t.Errorf("only updates: %s, %v", result.String(), err)
	}
	// A crash test needs the row of each confirmed update.
	rows := map[int]bool{}
	for line := range strings.Lines(progress.String()) {
		var n, row, changes int
		if _, err := fmt.Sscanf(line, "confirmed %d row %d\n", &n, &row); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if err := c.QueryRow(t.Context(), "select changes from tuning_item where id = $1", row).Scan(&changes); err != nil || changes != 1 {
			t.Errorf("row %d has %d changes, %v", row, changes, err)
		}
		rows[row] = true
	}
	if len(rows) != 50 {
		t.Errorf("%d rows are confirmed, want 50", len(rows))
	}
	if err := (compare.Workload{Rows: 5000}).Verify(t.Context(), dsn, 100); err != nil {
		t.Error(err)
	}
	if out, err := try(t, dsn, "", "drain"); err != nil || !strings.Contains(out, `"drain_seconds"`) {
		t.Errorf("drain: %s, %v", out, err)
	}
	// Now the server has a table. The load must refuse, and change nothing.
	if _, err := try(t, dsn, "", small...); err == nil || !strings.Contains(err.Error(), "not new") {
		t.Errorf("a server with a table: %v", err)
	}
	// It must also see the size of a different database.
	for _, sql := range []string{"drop table tuning_item", "create database other"} {
		if _, err := c.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	other, err := pgx.Connect(t.Context(), strings.Replace(dsn, "/postgres?", "/other?", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(context.Background())
	if _, err := other.Exec(t.Context(), "create table big as select repeat(md5(i::text), 30) from generate_series(1, 120000) i"); err != nil {
		t.Fatal(err)
	}
	if _, err := try(t, dsn, "", small...); err == nil || !strings.Contains(err.Error(), "not new") {
		t.Errorf("a server with a large second database: %v", err)
	}
}
