package image

import (
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// TestMissingZone starts with a storage zone that S3 does not know. A new zone
// appears after some seconds. A wrong name never does, and this is not an empty
// place.
func TestMissingZone(t *testing.T) {
	const waits = "WARNING MP323"
	docker.Need(t)
	t.Parallel()
	start := func(t *testing.T) (*s3.Server, *Database, string) {
		t.Helper()
		s, volume := S3(t), docker.Volume(t)
		t.Parallel()
		s.SetFaults(s3.NoZone())
		d := Run(t, Options{Volume: volume, S3: s})
		waitFor(t, d, waits, 1, time.Minute)
		return s, d, volume
	}
	t.Run("new zone", func(t *testing.T) {
		s, d, _ := start(t)
		if strings.Contains(d.Logs(), "MP202") {
			t.Fatal("the image creates a database without a zone")
		}
		s.SetFaults()
		waitFor(t, d, fullDone, 1, 2*time.Minute)
		d.Wait()
		if log := d.Logs(); strings.Count(log, waits) != 1 || strings.Contains(log, "MP305") {
			t.Errorf("the messages are wrong:\n%s", log)
		}
	})
	t.Run("wrong name", func(t *testing.T) {
		s, d, volume := start(t)
		if code := d.Container.Wait(3 * time.Minute); code != 1 {
			t.Fatalf("exit code %d", code)
		}
		contains(t, d.Logs(), "REFUSED MP304", "The reason: the storage zone does not exist.", "The existing data did not change.")
		noDatabase(t, volume)
		if len(s.Objects()) != 0 {
			t.Error("the image wrote to S3")
		}
	})
}
