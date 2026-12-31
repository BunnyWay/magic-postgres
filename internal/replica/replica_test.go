package replica

import (
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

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
		"still has the connecti": ErrInUse,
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
		"outdated":              {map[string]string{"state.json": `{"format":1,"state":"outdated","system_id":"` + id + `"}`}, id, ""},
		"after a crash":         {map[string]string{"data/cluster": "in archive recovery"}, id, ""},
		"new copy":              {map[string]string{"data/cluster": "in production", "data/backup_label": "x"}, id, ""},
		"ran as a primary":      {map[string]string{"data/cluster": "in production"}, id, "ran without its primary"},
		"stopped as a primary":  {map[string]string{"data/cluster": "shut down"}, id, "ran without its primary"},
		"stopped, with a label": {map[string]string{"data/cluster": "shut down", "data/backup_label": "x"}, id, "ran without its primary"},
		"no signal":             {map[string]string{"data/standby.signal": missing}, id, "standby.signal is missing"},
		"signal link":           {map[string]string{"data/standby.signal": link}, id, "not a regular file"},
		"state link":            {map[string]string{"state.json": link}, id, "state.json is not a regular file"},
		"guard link":            {map[string]string{"PG_VERSION": link}, id, "PG_VERSION is not a regular file"},
		"new state link":        {map[string]string{"state.json.new": link}, id, "state.json.new is not a regular file"},
		"rest of a write":       {map[string]string{"state.json.new": "{"}, id, ""},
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
		files := maps.Clone(good)
		maps.Copy(files, c.change)
		for file, content := range files {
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
		s := &server.Server{Environ: []string{"PATH=" + os.Getenv("PATH"), "ID=" + c.id}}
		_, err := Prove(t.Context(), s, pgdata, "19")
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// TestDiscard has each moment of a copy that a crash can leave, and folders that
// look like one. Only the rest of a copy goes away, and nothing next to it.
func TestDiscard(t *testing.T) {
	const mark = `{"format":1,"state":"copying","system_id":"0"}`
	for name, c := range map[string]struct {
		files map[string]string
		rest  bool
	}{
		"new folder":           {nil, true},
		"guard, not named yet": {map[string]string{"PG_VERSION.new": "1"}, true},
		"guard":                {map[string]string{"PG_VERSION": "19\n", "state.json.new": "{"}, true},
		"mark":                 {map[string]string{"PG_VERSION": "19\n", "state.json": mark}, true},
		"some files":           {map[string]string{"PG_VERSION": "19\n", "state.json": mark, "data/PG_VERSION": "19\n", "data/base/1/1": "x"}, true},
		"last step":            {map[string]string{"PG_VERSION": "19\n", "state.json": mark, "state.json.new": "{", "data/PG_VERSION": "19\n"}, true},
		"mark deleted":         {map[string]string{"PG_VERSION": "19\n"}, true},
		"other version":        {map[string]string{"PG_VERSION": "18\n"}, false},
		"complete":             {map[string]string{"PG_VERSION": "19\n", "state.json": strings.Replace(mark, "copying", "complete", 1), "data/PG_VERSION": "19\n"}, false},
		"no mark":              {map[string]string{"PG_VERSION": "19\n", "data/PG_VERSION": "19\n"}, false},
		"new format":           {map[string]string{"state.json": strings.Replace(mark, "1", "2", 1), "data/PG_VERSION": "19\n"}, false},
		"state not clear":      {map[string]string{"state.json": "", "data/PG_VERSION": "19\n"}, false},
		"file of a customer":   {map[string]string{"state.json": mark, "data/PG_VERSION": "19\n", "notes.txt": "x"}, false},
	} {
		pgdata := filepath.Join(t.TempDir(), "docker")
		folder, near := Folder(pgdata), filepath.Join(filepath.Dir(pgdata), "near")
		if err := errors.Join(os.Mkdir(folder, 0o755), os.WriteFile(near, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		for file, content := range c.files {
			path := filepath.Join(folder, file)
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(content), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		if got := Interrupted(pgdata, "19"); got != c.rest {
			t.Errorf("%s: rest %v", name, got)
		}
		if err := Discard(pgdata, "19"); (err == nil) != c.rest {
			t.Errorf("%s: %v", name, err)
		}
		if there, err := exists(folder); err != nil || there == c.rest {
			t.Errorf("%s: the folder exists: %v %v", name, there, err)
		}
		for file := range c.files {
			if there, err := exists(filepath.Join(folder, file)); !c.rest && (err != nil || !there) {
				t.Errorf("%s: %s is gone: %v", name, file, err)
			}
		}
		if there, err := exists(near); err != nil || !there {
			t.Errorf("%s: a file next to the folder is gone: %v", name, err)
		}
	}
	// A real copy that did not end lends its files. A database is in the folder.
	for _, name := range []string{"state.json", "state.json.new", "PG_VERSION", "PG_VERSION.new", "data"} {
		pgdata, copied := filepath.Join(t.TempDir(), "docker"), t.TempDir()
		folder := Folder(pgdata)
		err := os.Mkdir(folder, 0o755)
		for _, dir := range []string{folder, copied} {
			err = errors.Join(err, os.Mkdir(dir+"/data", 0o755), os.WriteFile(dir+"/data/1", nil, 0o600),
				os.WriteFile(dir+"/PG_VERSION", []byte("19\n"), 0o600), os.WriteFile(dir+"/PG_VERSION.new", nil, 0o600),
				os.WriteFile(dir+"/state.json", []byte(mark), 0o600), os.WriteFile(dir+"/state.json.new", nil, 0o600))
		}
		if err != nil || !Interrupted(pgdata, "19") {
			t.Fatalf("without a link, the folder is no rest of a copy: %v", err)
		}
		if err := errors.Join(os.RemoveAll(filepath.Join(folder, name)), os.Symlink(filepath.Join(copied, name), filepath.Join(folder, name))); err != nil {
			t.Fatal(err)
		}
		if Interrupted(pgdata, "19") || Discard(pgdata, "19") == nil {
			t.Errorf("with a link at %s, the folder is the rest of a copy", name)
		}
		if _, err := os.Stat(filepath.Join(folder, "data/1")); err != nil {
			t.Errorf("with a link at %s: %v", name, err)
		}
	}
	// A link can lead to files that no copy made.
	pgdata, other := filepath.Join(t.TempDir(), "docker"), t.TempDir()
	if err := os.Symlink(other, Folder(pgdata)); err != nil {
		t.Fatal(err)
	}
	if Interrupted(pgdata, "19") || Interrupted(filepath.Join(other, "docker"), "19") {
		t.Error("a link, or a missing folder, is the rest of a copy")
	}
}

// TestNoSpace: only the own volume counts, and not the one of the primary.
func TestNoSpace(t *testing.T) {
	for line, want := range map[string]bool{
		`pg_basebackup: error: could not write to file "/v/data/base/1/2": No space left on device`:                                       true,
		`pg_basebackup: error: could not send replication command "BASE_BACKUP": ERROR:  could not write a file: No space left on device`: false,
		`pg_basebackup: error: could not write to file "/v/data/base/1/2": Input/output error`:                                            false,
	} {
		var o output
		// The program cleans up after the error, and says so.
		o.Write([]byte(line + "\n" + strings.Repeat("pg_basebackup: removing\n", shownLines)))
		early := o.noSpace()
		o.Write([]byte("0/2048 kB (0%), 0/1 tablespace\n"))
		if late := o.noSpace(); errors.Is(early, syscall.ENOSPC) != want || errors.Is(late, syscall.ENOSPC) != want {
			t.Errorf("%s: %v, %v", line, early, late)
		} else if want && (strings.Contains(early.Error(), "MB") || !strings.Contains(late.Error(), "about 2 MB")) {
			t.Errorf("the size of the primary: %v, %v", early, late)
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

// TestOutdate: the record stays on the volume with the identity of the primary.
func TestOutdate(t *testing.T) {
	pgdata := filepath.Join(t.TempDir(), "docker")
	if err := Outdate(pgdata); err == nil {
		t.Error("a volume without a replica gets a record")
	}
	if err := os.MkdirAll(Folder(pgdata), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (state{State: complete, SystemID: 7}).store(Folder(pgdata)); err != nil {
		t.Fatal(err)
	}
	if err := Outdate(pgdata); err != nil {
		t.Fatal(err)
	}
	if now, err := readState(Folder(pgdata)); err != nil || now.State != outdated || now.SystemID != 7 {
		t.Errorf("%+v %v", now, err)
	}
	// The name of the new file can lead to a file of the database.
	database := filepath.Join(t.TempDir(), "pg_control")
	if err := os.WriteFile(database, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, link := range map[string]func(old, new string) error{"symbolic link": os.Symlink, "hard link": os.Link} {
		if err := link(database, filepath.Join(Folder(pgdata), stateFile+draft)); err != nil {
			t.Fatal(err)
		}
		if err := Outdate(pgdata); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if content, err := os.ReadFile(database); string(content) != "mine" {
			t.Errorf("%s: the other file has %q %v", name, content, err)
		}
		if now, err := readState(Folder(pgdata)); err != nil || now.State != outdated {
			t.Errorf("%s: %+v %v", name, now, err)
		}
	}
}

func TestForked(t *testing.T) {
	data := t.TempDir()
	if _, err := Forked(data, 1); err == nil {
		t.Error("a volume without pg_wal has an answer")
	}
	if err := os.Mkdir(filepath.Join(data, "pg_wal"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"0000000A.history", "0000000B0000000000000001", "0000000C.history.tmp"} {
		if err := os.WriteFile(filepath.Join(data, "pg_wal", file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for timeline, want := range map[int]bool{9: true, 10: false} {
		if got, err := Forked(data, timeline); err != nil || got != want {
			t.Errorf("timeline %d: %v %v", timeline, got, err)
		}
	}
}

func TestPosition(t *testing.T) {
	if got, err := position("2/0300A118"); err != nil || got != 2<<32+0x0300A118 {
		t.Errorf("%d %v", got, err)
	}
	for _, wrong := range []string{"", "2", "x/1", "2/"} {
		if got, err := position(wrong); err == nil {
			t.Errorf("%q gives %d", wrong, got)
		}
	}
}

// primary starts a server that accepts one login and one question, sends the
// answers, and ends the connection. The end of the test proves the question.
func primary(t *testing.T, answers ...pgproto3.BackendMessage) *pgconn.Config {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() {
		c, err := listener.Accept()
		if err != nil {
			served <- err
			return
		}
		defer c.Close()
		b := pgproto3.NewBackend(c, c)
		_, login := b.ReceiveStartupMessage()
		b.Send(&pgproto3.AuthenticationOk{})
		b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		sent := b.Flush()
		_, question := b.Receive()
		for _, answer := range answers {
			b.Send(answer)
		}
		served <- errors.Join(login, sent, question, b.Flush())
	}()
	t.Cleanup(func() {
		listener.Close()
		if err := <-served; err != nil {
			t.Errorf("no question arrives: %v", err)
		}
	})
	config, err := pgconn.ParseConfig("sslmode=disable user=test host=127.0.0.1 port=" + strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
	if err != nil {
		t.Fatal(err)
	}
	return config
}

// TestLostQuestion: the primary can end the connection at the first question. The
// answer is an error, and no connection stays open.
func TestLostQuestion(t *testing.T) {
	if c, _, err := meet(t.Context(), primary(t)); err == nil || c != nil {
		t.Errorf("a lost question gives the connection %v and the error %v", c, err)
	}
}

// TestHas: only the error for a removed segment proves that the WAL is gone.
func TestHas(t *testing.T) {
	alive := &pgproto3.CopyData{Data: []byte("k")}
	for name, c := range map[string]struct {
		answer     pgproto3.BackendMessage
		has, fails bool
	}{
		"WAL":     {&pgproto3.CopyData{Data: []byte("w")}, true, false},
		"removed": {&pgproto3.ErrorResponse{Severity: "ERROR", Code: "58P01"}, false, false},
		"refused": {&pgproto3.ErrorResponse{Severity: "FATAL", Code: "53300"}, false, true},
		"end":     {alive, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			connection, err := pgconn.ConnectConfig(t.Context(), primary(t, &pgproto3.CopyBothResponse{}, alive, c.answer))
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close(t.Context())
			if got, err := has(t.Context(), connection, 1, 5); got != c.has || (err != nil) != c.fails {
				t.Errorf("%v %v", got, err)
			}
		})
	}
}
