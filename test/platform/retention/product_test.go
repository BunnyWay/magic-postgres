package retention

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/test/docker"
)

// product starts the image as a customer does: with the S3 settings, and no other one.
func (r *rehearsal) product(h http.Handler) *docker.Container {
	r.t.Helper()
	return docker.Start(r.t, docker.Options{Image: r.image, Hosts: []string{host}, Files: map[string][]byte{caFile: r.authority.pem},
		Volumes: map[string]string{r.volume: "/var/lib/postgresql"}, Env: map[string]string{
			"SSL_CERT_FILE": caFile, "BACKUP_NAME": r.fixture.Name, "S3_BUCKET": testZone, "S3_SECRET_KEY": testKey,
			"S3_ENDPOINT": fmt.Sprintf("%s:%d", host, r.authority.serve(r.t, h))}})
}

func says(t *testing.T, c *docker.Container, m message.Message, times int) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); strings.Count(c.Logs(), " "+m.Code+": ") < times; time.Sleep(200 * time.Millisecond) {
		if c.Stopped() || time.Now().After(deadline) {
			t.Fatalf("%s is not %d times in the log", m.Code, times)
		}
	}
}

// left compares S3 with the selection, and returns the number of old files. The product
// also adds files, so this is not the audit of the other tests.
func (r *rehearsal) left() (old int) {
	r.t.Helper()
	now := r.content()
	for _, o := range r.selection.Keep {
		// The tool can write this file again. It must stay the same.
		if data, ok := now[o.Key]; !ok || object(o.Key, data) != o {
			r.t.Errorf("%s is gone or different, but it must stay", o.Key)
		}
	}
	for _, o := range r.selection.Delete {
		if _, ok := now[o.Key]; ok {
			old++
		}
	}
	return old
}

// interrupt starts the image, and kills it at the third request of its deletion. Two files of the
// incremental backup are then gone, and the full one is alone.
func (r *rehearsal) interrupt() *docker.Container {
	r.t.Helper()
	var c *docker.Container
	deletions := 0
	w := &changes{next: r.store, root: r.fixture.Root()}
	w.refuse = func(method, _ string) bool {
		if method != http.MethodDelete || deletions > 2 {
			return false
		}
		if deletions++; deletions == 3 {
			c.Kill()
			return true
		}
		return false
	}
	c = r.product(w)
	c.Wait(2 * time.Minute)
	if left := r.left(); left != len(r.selection.Delete)-2 {
		r.t.Fatalf("%d of %d old files stay after the death", left, len(r.selection.Delete))
	}
	return c
}

// firstKept is a moment in the first hour of the kept days. "at" is the backup of the first
// kept day.
func firstKept(t *testing.T, f Fixture, at int, rows string) Moment {
	t.Helper()
	first, kept := f.Backups[at].Stop.Add(time.Hour), time.Duration(f.Days)*day
	if age := time.Since(first); age > kept || age < kept-time.Hour {
		t.Fatalf("%s is not in the first kept hour", first)
	}
	return Moment{Name: "first kept", Target: first.Format(time.RFC3339), Rows: rows}
}

// TestProduct has backups from the last 34 days, made with a wrong clock. The normal
// program of the image has the correct clock and the default settings.
func TestProduct(t *testing.T) {
	const days = 14
	history := []int{-34, -30, -26, -22, -18, -16, -14, -12, -10, -8, -6, -4, -2, 0}
	base, content := fixture(t, history, days, -18)
	// The first hour of the kept days, and not only the first moment that can be restored.
	base.fixture.Moments = append(base.fixture.Moments, firstKept(t, base.fixture, 6, "-34 -30 -26 -22 -18 -16 -14"))

	t.Run("complete", func(t *testing.T) {
		r := base.copy(t, content)
		c := r.product(r.store)
		says(t, c, message.BackupsDeleted, 2)
		if left := r.left(); left > 0 {
			t.Errorf("%d old files stay", left)
		}
		// These backups have no passphrase, and this is the only warning.
		if log := c.Logs(); strings.Count(log, "[magic] WARNING") != strings.Count(log, "[magic] WARNING "+message.EncryptionOff.Code) {
			t.Error("the log has a different warning")
		}
		r.restores()
	})

	t.Run("interrupted", func(t *testing.T) {
		r := base.copy(t, content)
		c := r.interrupt()
		r.restores()

		c.Restart()
		says(t, c, message.BackupsKept, 1)
		if left := r.left(); left != len(r.selection.Delete)-2 {
			t.Errorf("the refusal deletes files: %d stay", left)
		}
		// The refusal stops neither the database nor the next backup.
		query(t, c, "insert into days values (2)")
		if out, err := c.ExecRoot("magic-postgres", "backup", "now"); err != nil {
			t.Fatal(err, out)
		}
		says(t, c, message.BackupDone, 1)
		says(t, c, message.BackupsDeleted, 2)
		if left := r.left(); left > 0 {
			t.Errorf("%d old files stay", left)
		}
		r.fixture.Moments = append([]Moment{}, r.fixture.Moments...)
		r.fixture.Moments[1].Rows += " 2"
		r.restores()
	})
}
