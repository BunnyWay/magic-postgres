package supervisor

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/replica"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/start"
)

// TestReplicaSettings: each wrong combination has its own message and an event.
func TestReplicaSettings(t *testing.T) {
	const of, password = "REPLICA_OF=203.0.113.7", "REPLICA_PASSWORD=do-not-print-this"
	storage := []string{"S3_ENDPOINT=de-s3.storage.bunnycdn.com", "S3_BUCKET=my-zone", "S3_SECRET_KEY=x", "BACKUP_NAME=shop"}
	for want, environ := range map[string][]string{
		"MP508":                           append(storage, of, password),
		"MP509: - RESTORE_FROM":           {of, password, "RESTORE_FROM=shop"},
		"MP509: - RESTORE_TO ":            {of, password, "RESTORE_TO=2020-01-01T10:00:00Z"},
		"MP509: - RESTORE_APPROVAL":       {of, password, "RESTORE_APPROVAL=app-1/shop/ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
		"MP510":                           {of},
		"MP510: - BACKUPS must be one of": {of, "BACKUPS=yes"},
	} {
		var log bytes.Buffer
		code := Run(t.Context(), append([]string{folder}, environ...), nil, &log)
		number, detail, _ := strings.Cut(want, ": - ")
		// The text of a restore has both names.
		if name, ok := strings.CutPrefix(detail, "RESTORE_"); ok {
			detail = "REPLICA_OF and RESTORE_" + name
		}
		if code != 1 || !strings.Contains(log.String(), "REFUSED "+number) || !strings.Contains(log.String(), detail) ||
			!strings.Contains(log.String(), `"event":"start_refused","code":"`+number) || strings.Contains(log.String(), "do-not-print") {
			t.Errorf("want %q, code %d, log:\n%s", want, code, log.String())
		}
	}
}

// TestReplicaIgnores names only the settings that have a value.
func TestReplicaIgnores(t *testing.T) {
	both := []string{folder, "REPLICA_OF=203.0.113.7", "REPLICA_PASSWORD=do-not-print-this"}
	log, problems := check(append(both, "POSTGRES_DB=shop", "POSTGRES_USER=owner"), nil)
	if problems != "" || !strings.Contains(log, "WARNING MP512") || !strings.Contains(log, "- POSTGRES_DB\n") || strings.Contains(log, "- POSTGRES_PASSWORD") || strings.Contains(log, "- POSTGRES_USER") {
		t.Errorf("problems %q, log:\n%s", problems, log)
	}
	if _, problems := check(append(both[1:], folder+".replica"), nil); !strings.Contains(problems, "PGDATA must not end") {
		t.Errorf("a replica with the folder of a replica as PGDATA has the problems %q", problems)
	}
	if log, problems := check(both, nil); log != "" || problems != "" {
		t.Errorf("a good replica gives %q:\n%s", problems, log)
	}
}

// TestHome: a primary can have a folder with the name of a replica. Its
// certificates stay where an older image put them.
func TestHome(t *testing.T) {
	const pgdata = "/var/lib/postgresql/a"
	for _, is := range []bool{false, true} {
		want := pgdata + ".replica/data"
		if is {
			want = pgdata
		}
		if got := (&supervisor{replica: is, data: pgdata + ".replica/data"}).home(); got != want {
			t.Errorf("replica %v: %s", is, got)
		}
	}
}

// TestMismatch gives a reason for each volume that a replica cannot use.
func TestMismatch(t *testing.T) {
	for volume, want := range map[start.Volume]string{start.HasData: "not a replica", start.Restoring: "rest of a restore"} {
		if got := (&supervisor{replica: true}).mismatch(volume); !strings.Contains(got, want) {
			t.Errorf("%v: %q", volume, got)
		}
	}
	for _, volume := range []start.Volume{start.HasReplica, start.CopyStopped} {
		if got := new(supervisor).mismatch(volume); !strings.Contains(got, "REPLICA_OF has no value") {
			t.Errorf("%v: %q", volume, got)
		}
	}
}

// TestReceiverLog splits a single error between writes. PostgreSQL repeats
// the error on each connection attempt.
func TestReceiverLog(t *testing.T) {
	var log bytes.Buffer
	l := receiverLog{supervisor: &supervisor{log: &log}}
	const line = "FATAL:  could not start WAL streaming: ERROR:  replication slot \"magic_postgres_replica\" is active for PID 42\n"
	l.Write([]byte(strings.Repeat("x", 300) + line[:40]))
	for _, part := range []string{line[40:], line} {
		l.Write([]byte(part))
		if strings.Count(log.String(), "WARNING MP523") != 1 {
			t.Fatalf("want one warning, got %q", log.String())
		}
	}
}

// TestFollowerStatus: only the last answer of the primary gives a lag.
func TestFollowerStatus(t *testing.T) {
	for name, c := range map[string]struct {
		view      replica.View
		position  *int64
		outdated  bool
		connected bool
		// behind is -1 if it is not known.
		behind int64
		ask    bool
	}{
		"streams":                  {replica.View{Streaming: true, Age: 30 * time.Second, End: new(int64(9)), Replay: new(int64(5))}, nil, false, true, 4, false},
		"quiet":                    {replica.View{Streaming: true, Age: 44 * time.Second, End: new(int64(9)), Received: new(int64(9)), Replay: new(int64(9))}, nil, false, true, 0, true},
		"silent":                   {replica.View{Streaming: true, Age: 45 * time.Second, End: new(int64(9)), Received: new(int64(9)), Replay: new(int64(9))}, nil, false, false, -1, true},
		"silent, nothing missing":  {replica.View{Streaming: true, Age: time.Hour, End: new(int64(9)), Received: new(int64(9)), Replay: new(int64(9))}, new(int64(9)), false, true, 0, true},
		"silent, WAL missing":      {replica.View{Streaming: true, Age: 45 * time.Second, End: new(int64(9)), Received: new(int64(9)), Replay: new(int64(9))}, new(int64(12)), false, false, 3, true},
		"no message yet":           {replica.View{Streaming: true, Replay: new(int64(5))}, nil, false, true, -1, true},
		"no message, one answer":   {replica.View{Streaming: true, Replay: new(int64(5))}, new(int64(5)), false, true, 0, true},
		"away":                     {replica.View{End: new(int64(5)), Replay: new(int64(5))}, nil, false, false, -1, true},
		"away, the primary writes": {replica.View{End: new(int64(5)), Replay: new(int64(5))}, new(int64(9)), false, false, 4, true},
		"replay after the answer":  {replica.View{Replay: new(int64(12))}, new(int64(9)), false, false, 0, true},
		"outdated":                 {replica.View{Streaming: true, End: new(int64(5)), Replay: new(int64(5))}, new(int64(9)), true, false, 4, true},
	} {
		w := replicaWatch{supervisor: &supervisor{log: new(bytes.Buffer)}, position: c.position, outdated: c.outdated}
		ask := w.observe(time.Now(), c.view)
		got, behind := w.operations.status(t.Context()).Following, int64(-1)
		if got.Behind != nil {
			behind = *got.Behind
		}
		if ask != c.ask || *got.Connected != c.connected || behind != c.behind || got.Outdated != c.outdated {
			t.Errorf("%s: ask %v, behind %d, %+v", name, ask, behind, got)
		}
	}
}

// TestFollowerAway: a short cut and a replay of local WAL give no warning. A long
// cut gives one for each reason.
func TestFollowerAway(t *testing.T) {
	var log bytes.Buffer
	w := replicaWatch{supervisor: &supervisor{log: &log}, why: "first"}
	now := time.Now()
	look := func(seconds int, replay int64, streaming bool, want int) {
		t.Helper()
		w.observe(now.Add(time.Duration(seconds)*time.Second), replica.View{Streaming: streaming, End: new(int64(1)), Replay: &replay})
		if got := strings.Count(log.String(), "WARNING MP526"); got != want {
			t.Errorf("after %d seconds, %d warnings, want %d", seconds, got, want)
		}
	}
	look(0, 1, false, 0)
	look(50, 1, false, 0)
	look(51, 1, true, 0)
	look(60, 1, false, 0)
	look(110, 2, false, 0)
	look(169, 2, false, 0)
	look(170, 2, false, 1)
	look(300, 2, false, 1)
	w.why = "second"
	look(301, 2, false, 2)
	if !strings.Contains(log.String(), "- second") {
		t.Errorf("no reason in the log:\n%s", log.String())
	}
}

// TestExplain: a small setting explains a failed start, but never hides a promotion.
func TestExplain(t *testing.T) {
	programs := t.TempDir()
	for name, script := range map[string]string{
		"postgres": "echo 100",
		"pg_controldata": `echo "Latest checkpoint's TimeLineID: 1"
for name in max_connections max_worker_processes max_wal_senders max_prepared_xacts max_locks_per_xact; do echo "$name setting: 150"; done`,
	} {
		if err := os.WriteFile(filepath.Join(programs, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", programs+":"+os.Getenv("PATH"))
	s := &supervisor{replica: true, server: &server.Server{}}
	var p *problem
	if err := s.explain(t.Context(), errStoppedAlone); !errors.As(err, &p) || p.message.Code != "MP529" {
		t.Errorf("a small setting gives %v", err)
	}
	if err := s.explain(t.Context(), errStandbyLost); !errors.Is(err, errStandbyLost) {
		t.Errorf("a promotion gives %v", err)
	}
}
