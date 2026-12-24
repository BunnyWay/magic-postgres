package reference

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

func connect(t *testing.T, d *Database) *pgx.Conn {
	t.Helper()
	c, err := pgx.Connect(t.Context(), d.DSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}

func run(t *testing.T, d *Database, sql string) {
	t.Helper()
	if _, err := connect(t, d).Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func query(t *testing.T, d *Database, sql string) (out string) {
	t.Helper()
	if err := connect(t, d).QueryRow(t.Context(), sql).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestBackupTool shows that the real backup tool works with the stand-in:
// upload, full copy, small copy, retention, and restore.
func TestBackupTool(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := NewS3(t)
	d := Start(t, s)
	run(t, d, "create table a as select n, md5(n::text) from generate_series(1, 200000) n")
	d.Backup("incr")
	d.Backup("full")
	run(t, d, "insert into a values (0, 'after the copy')")
	// "check" switches the change file and waits until it is in S3.
	if out, err := d.Exec("pgbackrest", "check"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	full := map[string]bool{}
	marker := false
	for key := range s.Objects() {
		if rest, ok := strings.CutPrefix(key, "reference/backup/reference/2"); ok {
			name, _, _ := strings.Cut(rest, "/")
			if strings.HasSuffix(key, "/") {
				marker = true
			} else {
				full[name] = true
			}
		}
	}
	if len(full) != 1 || !marker {
		t.Errorf("retention: copies %v, empty folder of the old copy: %v", full, marker)
	}

	restored := Restore(t, s)
	if got := query(t, restored, "select count(*)::text from a"); got != "200001" {
		t.Errorf("restored rows: %s", got)
	}
}

// TestBackupToolWithFailures shows that the backup tool continues after the
// failures that the stand-in imitates.
func TestBackupToolWithFailures(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := NewS3(t)
	d := Start(t, s)

	s.SetFaults(s3.CutUploads(5), s3.Failing(7, 503))
	run(t, d, "create table a as select n from generate_series(1, 100000) n")
	if out, err := d.Exec("pgbackrest", "check"); err != nil {
		t.Fatalf("with some failures: %v\n%s", err, out)
	}
	if n := s.Affected(); n < 2 {
		t.Fatalf("only %d requests failed, so this test proves nothing", n)
	}

	s.SetFaults(s3.Outage())
	if _, err := d.Exec("pgbackrest", "--archive-timeout=3", "--io-timeout=3", "check"); err == nil {
		t.Fatal("the backup tool works during an outage")
	}
	run(t, d, "insert into a values (0)")

	s.SetFaults()
	if out, err := d.Exec("pgbackrest", "check"); err != nil {
		t.Fatalf("after the outage: %v\n%s", err, out)
	}
	if got := query(t, Restore(t, s), "select count(*)::text from a"); got != "100001" {
		t.Errorf("restored rows: %s", got)
	}
}
