package image

import (
	"net/http"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// TestStartWithoutCompleteList starts an existing database while the complete
// list of its place never ends. This list grows with each change file, so a
// start must not wait for it.
func TestStartWithoutCompleteList(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), S3: s})
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Stop()
	// The tool reads one folder after the other, and only this list begins here.
	s.SetFaults(s3.Fault{Delay: time.Hour, Match: func(r *http.Request) bool { return r.URL.Query().Get("prefix") == place }})
	d.Restart()
	// The backups still read this list, after the start.
	for deadline := time.Now().Add(time.Minute); s.Affected() == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("nobody read the complete list")
		}
	}
}
