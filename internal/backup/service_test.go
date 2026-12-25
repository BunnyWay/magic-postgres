package backup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/settings"
)

const data = "/var/lib/postgresql/19/docker"

var s3Settings = []string{"S3_ENDPOINT=de-s3.storage.bunnycdn.com", "S3_BUCKET=a-zone", "S3_SECRET_KEY=" + testKey}

func service(t *testing.T, more ...string) (*Service, []string) {
	t.Helper()
	environ := append(slices.Clone(s3Settings), more...)
	v, problems, _ := settings.Load(environ)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	return New(v, environ, data)
}

func TestNewService(t *testing.T) {
	if s, problems := service(t, "BACKUPS=off"); s != nil || problems != nil {
		t.Errorf("backups are off, but: %v", problems)
	}
	for name, more := range map[string][]string{
		"shop":  {"BACKUP_NAME=shop", "BUNNYNET_MC_APPID=app-7"},
		"app-7": {"BUNNYNET_MC_APPID=app-7"},
	} {
		s, problems := service(t, more...)
		if len(problems) > 0 || s.Place() != "/magic-postgres/"+name+"/repo" {
			t.Errorf("%s: %v", name, problems)
			continue
		}
		// The volume of the customer has this folder, but no backup has it.
		if s.state != data+".backup" || inside(data, s.state) {
			t.Errorf("the state is in %s", s.state)
		}
	}
	for want, more := range map[string][]string{
		"BACKUP_NAME must":  {},
		"BACKUP_NAME must ": {"BUNNYNET_MC_APPID=../other"},
		"S3_ENDPOINT must":  {"BACKUP_NAME=shop", "S3_ENDPOINT=s3.example.com"},
		"User must":         {"BACKUP_NAME=shop", "POSTGRES_USER=a\tb"},
	} {
		if _, problems := service(t, more...); len(problems) != 1 || !strings.Contains(problems[0], strings.TrimSpace(want)) {
			t.Errorf("%v: %v", more, problems)
		}
	}
}

// TestPrepareState shows that an old spool cannot confirm the change files of a
// new database.
func TestPrepareState(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "docker.backup")
	spool := filepath.Join(state, "spool")
	old := filepath.Join(spool, "archive/main/out/000000010000000000000008.ok")
	var owned []string
	own := func(path string) error { owned = append(owned, path); return nil }
	for range 2 {
		if err := prepareState(state, spool, own); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(old); err == nil {
			t.Error("the old spool stays")
		}
		os.MkdirAll(filepath.Dir(old), 0o700)
		os.WriteFile(old, nil, 0o600)
		os.WriteFile(filepath.Join(state, "journal.json"), []byte("{}"), 0o600)
	}
	if !slices.Contains(owned, spool) || !slices.Contains(owned, filepath.Join(state, "journal.json")) {
		t.Errorf("Postgres owns only %v", owned)
	}

	// Postgres can write to the volume, and the image runs as root.
	target := t.TempDir()
	os.MkdirAll(filepath.Join(target, "spool"), 0o700)
	link := filepath.Join(root, "link.backup")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	owned = nil
	if err := prepareState(link, filepath.Join(link, "spool"), own); err == nil || len(owned) > 0 {
		t.Error("the image follows a link")
	}
	if _, err := os.Stat(filepath.Join(target, "spool")); err != nil {
		t.Error("the image deleted a different folder")
	}
}

// TestArchive runs the archive command with a tool that gives prepared answers.
func TestArchive(t *testing.T) {
	const file = "00000001000000000000000A"
	bin := t.TempDir()
	setup := filepath.Join(bin, "setup.json")
	a := archiving{Config: "/c", Stopping: filepath.Join(bin, "stopping"),
		Journal: Store{Path: filepath.Join(t.TempDir(), "journal.json"), SystemID: testSystemID, SegmentSize: mb}}
	content, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(setup, content, 0o600)
	push := func(script string) error {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, "pgbackrest"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+":/usr/bin:/bin")
		return Archive(context.Background(), setup, "pg_wal/"+file, append(os.Environ(), "PGBACKREST_REPO1_PATH=/other", "S3_SECRET_KEY=x"))
	}
	for name, c := range map[string]struct{ script, want string }{
		"no answer":   {"echo 'ERROR: [082]: hidden: unable to push WAL file x asynchronously after 60 second(s)' >&2; exit 82", "S3 does not answer"},
		"not known":   {"echo hidden >&2; exit 25", "error 25"},
		"dropped":     {"echo 'WARN: dropped WAL file hidden because archive queue exceeded 1GB' >&2", "error 0"},
		"wrong place": {`[ -z "$PGBACKREST_REPO1_PATH$S3_SECRET_KEY" ] || exit 0; exit 7`, "error 7"},
	} {
		if err := push(c.script); err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "hidden") {
			t.Errorf("%s: %v", name, err)
		}
		if j := a.Journal.mustRead(t); j.Last != (Segment{}) {
			t.Fatalf("%s: the journal has %v", name, j.Last)
		}
	}
	if err := push(`[ "$*" = "--config=/c --stanza=main archive-push pg_wal/` + file + `" ]`); err != nil {
		t.Error(err)
	}
	if j := a.Journal.mustRead(t); j.Last.String() != file {
		t.Errorf("the journal has %v", j.Last)
	}

	// During a stop, the command does not wait for a long time.
	os.WriteFile(a.Stopping, nil, 0o600)
	long := time.Now().Add(-2 * stopLimit)
	os.Chtimes(a.Stopping, long, long)
	begin := time.Now()
	if err := push("exec sleep 30"); err == nil || time.Since(begin) > 5*time.Second {
		t.Errorf("%v after %v", err, time.Since(begin))
	}
}
