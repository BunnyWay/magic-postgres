package image

import (
	"strings"
	"testing"
)

// TestNoSettings is the first promise: the image starts without settings, and
// prints a password that works, one time.
func TestNoSettings(t *testing.T) {
	t.Parallel()
	d := Start(t, Options{Env: map[string]string{}})
	if got := d.Query("select current_user || ' ' || current_database()"); got != "postgres postgres" {
		t.Errorf("connected as %q", got)
	}
	if n := strings.Count(d.Logs(), d.Password); n != 1 {
		t.Errorf("the password is in the log %d times", n)
	}
	contains(t, waitForLog(t, d, "INFO MP201"), "- Postgres 19.", "- Backups: off", "- TLS: none",
		"postgis 3.", "pg_cron 1.", "vector 1.", "postgres://postgres:PASSWORD@localhost:5432/postgres")
	if err := try(d.Outside()); err == nil {
		t.Error("a connection from outside works without TLS")
	}
}
