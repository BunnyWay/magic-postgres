package restore

import (
	"maps"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/restore"
)

// TestOtherLink has a backup of a database with two links. The restore supports
// only the one of pg_wal, and refuses before its first change.
func TestOtherLink(t *testing.T) {
	t.Parallel()
	s := newS3(t)
	d := source(t, s, "POSTGRES_INITDB_WALDIR", root+"/wal")
	if out, err := d.Exec("bash", "-ec", "mkdir "+root+"/log; ln -s "+root+"/log "+data+"/log; readlink "+data+"/pg_wal"); err != nil || out != root+"/wal" {
		t.Fatalf("pg_wal is not a link: %s %v", out, err)
	}
	d.tool("backup", "--type=full")
	d.uploaded()
	d.Stop()

	to := target(t, s, writeKey)
	before := s.Objects()
	r := to.restore(setup{})
	refused(t, r, restore.ReasonLinks)
	if want := string(restore.ReasonLinks) + ": log"; r.Error != want {
		t.Errorf("%q, want %q", r.Error, want)
	}
	if !maps.Equal(before, s.Objects()) {
		t.Error("the backups changed")
	}
	// The test itself makes the folder spool. The rest is the offer of the approval.
	out, err := to.ExecRoot("bash", "-ec", "cd "+root+"; find . -mindepth 1 -not -path './spool*' | sort")
	if got := strings.Fields(out); err != nil || strings.Join(got, " ") != "./19 ./19/docker.recovery.json" {
		t.Errorf("the volume has %v %v", got, err)
	}
}
