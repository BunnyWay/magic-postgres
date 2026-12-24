// Package reference is a plain Postgres with backups to the S3 stand-in.
//
// It exists only to test the test tools: it shows that they accept a database
// that works, and that they find a database that does not.
package reference

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const (
	data     = "/var/lib/postgresql/19/docker"
	password = "reference-password"
)

// Database is one running instance.
type Database struct {
	*docker.Container
	t *testing.T
}

// NewS3 starts an S3 stand-in for one test.
func NewS3(t *testing.T) *s3.Server {
	t.Helper()
	s, err := s3.Start("reference-zone", "reference-key", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// Start creates a new database and makes its first full copy.
func Start(t *testing.T, s *s3.Server) *Database {
	t.Helper()
	d := start(t, s, docker.Volume(t), true, `exec docker-entrypoint.sh "$@"`)
	d.Backup("full")
	return d
}

// Restore creates a copy from the backups, on a new and empty volume. The copy
// does not write to S3.
func Restore(t *testing.T, s *s3.Server) *Database {
	t.Helper()
	return restore(t, s, false)
}

// Takeover restores the database after a volume loss. The new instance
// continues the backups.
func Takeover(t *testing.T, s *s3.Server) *Database {
	t.Helper()
	return restore(t, s, true)
}

func restore(t *testing.T, s *s3.Server, archive bool) *Database {
	t.Helper()
	return start(t, s, docker.Volume(t), archive, `
		install -d -o postgres -g postgres -m 700 /var/lib/postgresql/19 `+data+`
		gosu postgres pgbackrest restore || exit 1
		exec docker-entrypoint.sh "$@"`)
}

func start(t *testing.T, s *s3.Server, volume string, archive bool, script string) *Database {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	mode := "off"
	if archive {
		mode = "on"
	}
	d := &Database{t: t}
	d.Container = docker.Start(t, docker.Options{
		Image:      docker.Build(t, filepath.Dir(file)),
		Volumes:    map[string]string{volume: "/var/lib/postgresql"},
		Files:      map[string][]byte{"/etc/s3-ca.pem": s.CA},
		Entrypoint: "bash",
		Args: []string{"-c", script, "start", "postgres",
			"-c", "archive_mode=" + mode, "-c", "archive_timeout=2",
			"-c", "archive_command=pgbackrest archive-push %p"},
		Env: map[string]string{
			"POSTGRES_PASSWORD": password,
			// Small change files, as in the plan.
			"POSTGRES_INITDB_ARGS":             "--wal-segsize=1",
			"PGBACKREST_STANZA":                "reference",
			"PGBACKREST_PG1_PATH":              data,
			"PGBACKREST_REPO1_TYPE":            "s3",
			"PGBACKREST_REPO1_PATH":            "/reference",
			"PGBACKREST_REPO1_S3_BUCKET":       s.Zone,
			"PGBACKREST_REPO1_S3_ENDPOINT":     "host.docker.internal",
			"PGBACKREST_REPO1_S3_REGION":       s3.Region,
			"PGBACKREST_REPO1_S3_URI_STYLE":    "path",
			"PGBACKREST_REPO1_S3_KEY":          s.Zone,
			"PGBACKREST_REPO1_S3_KEY_SECRET":   "reference-key",
			"PGBACKREST_REPO1_STORAGE_PORT":    fmt.Sprint(s.Port),
			"PGBACKREST_REPO1_STORAGE_CA_FILE": "/etc/s3-ca.pem",
			"PGBACKREST_REPO1_BUNDLE":          "y",
			"PGBACKREST_REPO1_RETENTION_FULL":  "1",
			"PGBACKREST_START_FAST":            "y",
			"PGBACKREST_LOG_LEVEL_FILE":        "off",
			"PGBACKREST_LOG_LEVEL_CONSOLE":     "warn",
		},
	})
	d.Wait()
	return d
}

// DSN returns the connection text for the database, from this computer.
func (d *Database) DSN() string {
	d.t.Helper()
	address, err := d.Address()
	if err != nil {
		d.t.Fatal(err)
	}
	return dsn(address)
}

func dsn(address string) string {
	return "postgres://postgres:" + password + "@" + address + "/postgres"
}

// Wait returns when the database accepts writes.
func (d *Database) Wait() {
	d.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		err := d.ready()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			d.t.Fatalf("the database does not start: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (d *Database) ready() error {
	address, err := d.Address()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, dsn(address))
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	var recovery bool
	if err := c.QueryRow(ctx, "select pg_is_in_recovery()").Scan(&recovery); err != nil {
		return err
	}
	if recovery {
		return fmt.Errorf("the restore is not complete")
	}
	return nil
}

// Backup makes a copy: "full", "diff", or "incr".
func (d *Database) Backup(kind string) {
	d.t.Helper()
	for _, args := range [][]string{{"pgbackrest", "stanza-create"}, {"pgbackrest", "--type=" + kind, "backup"}} {
		if out, err := d.Exec(args...); err != nil {
			d.t.Fatalf("%v\n%s", err, out)
		}
	}
}
