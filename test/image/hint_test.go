package image

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// TestNoArchiveHint starts with a change file that is not in S3 yet, and then
// restores. Both use a private Postgres without an archive command. Postgres
// must not complain about it, and the file must still reach S3.
func TestNoArchiveHint(t *testing.T) {
	const hint = "archiving is not configured"
	s := S3(t)
	t.Parallel()
	d := Start(t, restorer(t, s, docker.Volume(t), "BACKUP_INTERVAL", "5s"))
	waitFor(t, d, fullDone, 1, time.Minute)
	s.SetFaults(s3.Fault{Status: http.StatusServiceUnavailable, Match: func(r *http.Request) bool {
		return r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/archive/")
	}})
	d.Query("create table a as select 7 as n")
	file := d.Query("select pg_walfile_name(pg_switch_wal())")
	d.Kill()
	s.SetFaults()
	if uploaded(s, file) {
		t.Fatal("no change file waits, so this test proves nothing")
	}
	d.Restart()
	if strings.Contains(d.Logs(), hint) {
		t.Error("the hint is in the log of a start")
	}
	lose(t, d)
	if !uploaded(s, file) {
		t.Errorf("%s is not in S3", file)
	}

	d = Start(t, approved(t, restorer(t, s, docker.Volume(t))))
	if strings.Contains(d.Logs(), hint) {
		t.Error("the hint is in the log of a restore")
	}
	if got := d.Query("select n::text from a"); got != "7" {
		t.Errorf("got %q", got)
	}
}
