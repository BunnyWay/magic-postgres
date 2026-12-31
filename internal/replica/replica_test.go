package replica

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/BunnyWay/magic-postgres/internal/server"
)

func TestFolders(t *testing.T) {
	const pgdata = "/var/lib/postgresql/19/docker"
	if Data(pgdata) != pgdata+".replica/data" || Home(Data(pgdata)) != pgdata {
		t.Errorf("%s %s", Data(pgdata), Home(Data(pgdata)))
	}
	for path, want := range map[string]bool{pgdata: false, pgdata + ".replica": true, pgdata + ".replica/data": false, "/a.replicas": false} {
		if Reserved(path) != want {
			t.Errorf("%s: %v", path, !want)
		}
	}
}

// TestConnection: the text for Postgres has the proof of the primary, and never
// the password.
func TestConnection(t *testing.T) {
	const password = `pass:word\with signs`
	p := NewPrimary("db.example.com:5433", password)
	text := p.Connection()
	for _, part := range []string{"host=db.example.com port=5433 user=" + Name + " ", " sslmode=require ", " channel_binding=require ", " require_auth=scram-sha-256 "} {
		if !strings.Contains(text, part) {
			t.Errorf("%q is not in %q", part, text)
		}
	}
	if strings.Contains(text, "pass:") || NewPrimary("db.example.com", "").Port != "5432" {
		t.Errorf("the connection is %q", text)
	}
	// pgx has the same demands. A server without TLS never sees an answer.
	config, err := pgconn.ParseConfig(p.address() + proof)
	if err != nil || config.TLSConfig == nil || len(config.Fallbacks) > 0 || config.ChannelBinding != "require" {
		t.Errorf("%+v %v", config, err)
	}
}

func TestReason(t *testing.T) {
	for want, err := range map[string]error{
		"refuses the password":   &pgconn.PgError{Code: "28P01"},
		"Check ALLOWED_IPS":      &pgconn.PgError{Code: "28000"},
		"the error 53300":        &pgconn.PgError{Code: "53300", Message: "SECRET"},
		"has no TLS":             errors.New("server refused TLS connection"),
		"does not prove that it": errors.New("channel binding required but not supported"),
		"does not answer":        errors.New("dial 203.0.113.7: SECRET"),
	} {
		if got := Reason(err); !strings.Contains(got, want) || strings.Contains(got, "SECRET") || strings.Contains(got, "203.0.113.7") {
			t.Errorf("%v gives %q, want %q", err, got, want)
		}
	}
}

func TestProgress(t *testing.T) {
	var o output
	for _, part := range []string{"waiting for checkpoint\n   0/238", "22 kB (0%), 0/1 tablespace\r 1440/23822 kB (6%), 0/1 table", "space\npg_basebackup: error: x\n"} {
		if n, err := o.Write([]byte(part)); err != nil || n != len(part) {
			t.Fatal(n, err)
		}
	}
	if done, total := o.progress(); done != 1440<<10 || total != 23822<<10 {
		t.Errorf("%d of %d", done, total)
	}
	if got := o.problems(); got != "waiting for checkpoint\npg_basebackup: error: x" {
		t.Errorf("the problems are %q", got)
	}
	// The primary only estimates the total, and the copy can be larger.
	o.Write([]byte("30000/23822 kB (100%), 1/1 tablespace\n"))
	if done, total := o.progress(); done != total {
		t.Errorf("%d of %d", done, total)
	}
}

// TestProve changes one fact of a good replica in each case.
func TestProve(t *testing.T) {
	const id = "7722911546697123062"
	good := map[string]string{
		"PG_VERSION": "19\n", "state.json": `{"format":1,"state":"complete","system_id":"` + id + `"}`,
		"data/PG_VERSION": "19\n", "data/standby.signal": "", "data/cluster": "shut down in recovery",
	}
	tools := t.TempDir()
	// The stand-in for the program of Postgres reads the state from a file.
	script := "#!/bin/sh\necho \"Database system identifier: ${ID}\"\necho \"Database cluster state: $(cat \"$2/cluster\")\"\necho 'Bytes per WAL segment: 1048576'\n"
	if err := os.WriteFile(filepath.Join(tools, "pg_controldata"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tools+":"+os.Getenv("PATH"))
	const missing, link = "-", "link"
	for name, c := range map[string]struct {
		change map[string]string
		id     string
		want   string
	}{
		"good":                  {nil, id, ""},
		"after a crash":         {map[string]string{"data/cluster": "in archive recovery"}, id, ""},
		"new copy":              {map[string]string{"data/cluster": "in production", "data/backup_label": "x"}, id, ""},
		"ran as a primary":      {map[string]string{"data/cluster": "in production"}, id, "ran without its primary"},
		"stopped as a primary":  {map[string]string{"data/cluster": "shut down"}, id, "ran without its primary"},
		"stopped, with a label": {map[string]string{"data/cluster": "shut down", "data/backup_label": "x"}, id, "ran without its primary"},
		"no signal":             {map[string]string{"data/standby.signal": missing}, id, "standby.signal is missing"},
		"signal link":           {map[string]string{"data/standby.signal": link}, id, "not a regular file"},
		"no state":              {map[string]string{"state.json": missing}, id, "state of the replica is not clear"},
		"empty state":           {map[string]string{"state.json": ""}, id, "state of the replica is not clear"},
		"copy did not end":      {map[string]string{"state.json": `{"format":1,"state":"copying","system_id":"0"}`}, id, "not complete"},
		"new format":            {map[string]string{"state.json": `{"format":2,"state":"complete","system_id":"` + id + `"}`}, id, "unknown format"},
		"new field":             {map[string]string{"state.json": `{"format":1,"state":"complete","system_id":"` + id + `","more":1}`}, id, "not clear"},
		"more text":             {map[string]string{"state.json": good["state.json"] + "{}"}, id, "unknown format"},
		"no guard":              {map[string]string{"PG_VERSION": missing}, id, "no such file"},
		"different version":     {map[string]string{"data/PG_VERSION": "18\n"}, id, `Postgres "18"`},
		"different database":    {nil, "7722911546697123063", "not the copy"},
	} {
		pgdata := filepath.Join(t.TempDir(), "docker")
		if err := os.MkdirAll(Data(pgdata), 0o755); err != nil {
			t.Fatal(err)
		}
		for file, content := range good {
			if changed, ok := c.change[file]; ok {
				content = changed
			}
			if content == link {
				if err := os.Symlink("PG_VERSION", filepath.Join(Folder(pgdata), file)); err != nil {
					t.Fatal(err)
				}
			} else if content != missing {
				if err := os.WriteFile(filepath.Join(Folder(pgdata), file), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if label, ok := c.change["data/backup_label"]; ok {
			if err := os.WriteFile(filepath.Join(Data(pgdata), "backup_label"), []byte(label), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s := &server.Server{Environ: []string{"PATH=" + os.Getenv("PATH"), "ID=" + c.id}}
		_, err := Prove(t.Context(), s, pgdata, "19")
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// TestCopyKeepsAnOldFolder: only a copy that made the folder removes it.
func TestCopyKeepsAnOldFolder(t *testing.T) {
	pgdata := filepath.Join(t.TempDir(), "docker")
	kept := filepath.Join(Folder(pgdata), "kept")
	if err := os.MkdirAll(kept, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (Primary{}).Copy(t.Context(), &server.Server{}, pgdata, "19", 1, time.Hour, nil); !errors.Is(err, os.ErrExist) {
		t.Errorf("the copy gives %v", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Error(err)
	}
}
