package image

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/check"
	"github.com/BunnyWay/magic-postgres/test/docker"
)

// TestEachExtensionHasAQuestion compares the image with the list of questions.
// A new extension without a question fails here, and a lost extension too.
func TestEachExtensionHasAQuestion(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{})
	// PostGIS has a second name for some extensions, only for its own updates.
	image := strings.Split(d.Query(`select string_agg(name, ' ' order by name collate "C") from pg_available_extensions where name !~ '^postgis.*-3$'`), " ")
	if questions := check.ExtensionNames(); !slices.Equal(image, questions) {
		t.Errorf("the image has:\n%v\nthe questions are for:\n%v", image, questions)
	}
}

// TestAllExtensions uses all extensions in one database, and repeats the
// questions after a crash.
func TestAllExtensions(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), Env: with(normal, "POSTGRES_USER", "shop")})
	if err := check.PrepareExtensions(t.Context(), d.Inside(), check.ExtensionNames()...); err != nil {
		t.Fatal(err)
	}
	StandardCheck(t, d, nil)
	d.Kill()
	d.Restart()
	StandardCheck(t, d, nil)
}

// scheduleJob adds a job that writes a row each second.
func scheduleJob(d *Database) {
	d.t.Helper()
	d.Query("create table runs (at timestamptz default now())")
	d.Query("select cron.schedule('each second', '1 seconds', 'insert into runs default values')")
}

// jobRuns waits for a new row of the job.
func jobRuns(t *testing.T, d *Database) {
	t.Helper()
	d.Query("truncate runs")
	for deadline := time.Now().Add(20 * time.Second); d.Query("select count(*)::text from runs") == "0"; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the job does not run: %s", d.Query("select coalesce(string_agg(distinct return_message, '; '), 'no run') from cron.job_run_details"))
		}
	}
}

// TestScheduledJob shows that pg_cron runs a job, also after a restart.
func TestScheduledJob(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), Env: with(normal, "POSTGRES_DB", "shop")})
	d.Query("create extension pg_cron")
	scheduleJob(d)
	jobRuns(t, d)
	d.Stop()
	d.Restart()
	jobRuns(t, d)
}

// TestPreload shows that the libraries of the customer and of the image work
// together.
func TestPreload(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Env: with(normal, "POSTGRES_CONFIG", "shared_preload_libraries = 'auto_explain, pg_cron'")})
	if got := d.Query("show shared_preload_libraries"); got != "auto_explain, pg_cron, pg_stat_statements" {
		t.Errorf("got %q", got)
	}
}

// TestPort uses a different port, because two databases in one app share the
// network.
func TestPort(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Run(t, Options{Env: with(normal, "POSTGRES_CONFIG", "port = 5433")})
	contains(t, waitForLog(t, d, "INFO MP201"), "@localhost:5433/postgres")
	if out, err := d.Exec("psql", "-p", "5433", "-Atc", "select 1"); err != nil || out != "1" {
		t.Errorf("%q %v", out, err)
	}
}
