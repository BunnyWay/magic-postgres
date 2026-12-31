package supervisor

import (
	"bytes"
	"strings"
	"testing"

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
	if got := new(supervisor).mismatch(start.HasReplica); !strings.Contains(got, "REPLICA_OF has no value") {
		t.Errorf("%q", got)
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
