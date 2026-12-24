package writer_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/reference"
	"github.com/BunnyWay/magic-postgres/test/writer"
)

func start(t *testing.T, d *reference.Database) *writer.Writer {
	t.Helper()
	w, err := writer.Start(t.Context(), d.DSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Stop)
	return w
}

func waitFor(t *testing.T, w *writer.Writer, rows int) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); w.Confirmed() < rows; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d rows after 1 minute", w.Confirmed(), rows)
		}
	}
}

func verify(t *testing.T, w *writer.Writer, d *reference.Database) []string {
	t.Helper()
	w.Stop()
	c, err := pgx.Connect(t.Context(), d.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(t.Context())
	problems, err := w.Verify(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

// TestStopAndKill shows that a clean stop and a crash lose nothing.
func TestStopAndKill(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := reference.Start(t, reference.NewS3(t))
	w := start(t, d)
	for i, end := range []func(){d.Stop, d.Kill} {
		waitFor(t, w, (i+1)*200)
		end()
		d.Restart()
		d.Wait()
		w.MoveTo(d.DSN())
	}
	waitFor(t, w, 600)
	if problems := verify(t, w, d); len(problems) != 0 {
		t.Errorf("problems: %q", problems)
	}
	t.Logf("%d rows, longest write %v", w.Confirmed(), w.Longest())
}

// TestVolumeLoss shows that the writer accepts a restore that keeps the
// promise, and continues on the new database.
func TestVolumeLoss(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := reference.NewS3(t)
	d := reference.Start(t, s)
	w := start(t, d)
	waitFor(t, w, 1000)
	d.Kill()
	w.VolumeLost()
	before := w.Confirmed()
	restored := reference.Restore(t, s)
	w.MoveTo(restored.DSN())
	waitFor(t, w, before+200)
	if problems := verify(t, w, restored); len(problems) != 0 {
		t.Errorf("problems: %q", problems)
	}
}

// TestLostRowIsFound shows that the writer finds one deleted row.
func TestLostRowIsFound(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := reference.Start(t, reference.NewS3(t))
	w := start(t, d)
	waitFor(t, w, 200)
	c, err := pgx.Connect(t.Context(), d.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(t.Context())
	if _, err := c.Exec(t.Context(), "delete from magic_writer where n = 100"); err != nil {
		t.Fatal(err)
	}
	if problems := verify(t, w, d); len(problems) != 1 {
		t.Errorf("problems: %q", problems)
	}
}
