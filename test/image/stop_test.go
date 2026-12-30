package image

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/check"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/writer"
)

func write(t *testing.T, d *Database) *writer.Writer {
	t.Helper()
	w, err := writer.Start(t.Context(), d.Inside())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Stop)
	return w
}

// waitForRows waits until the writer has new confirmed rows.
func waitForRows(t *testing.T, w *writer.Writer, more int) {
	t.Helper()
	want := w.Confirmed() + more
	for deadline := time.Now().Add(30 * time.Second); w.Confirmed() < want; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the writer does not continue")
		}
	}
}

// repaired is what Postgres says after a stop that was not clean.
const repaired = "was not properly shut down"

// TestCleanStop stops a busy database inside the limit of the platform.
func TestCleanStop(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t)})
	if out, err := d.Exec("pgbench", "-i", "-s", "10", "-q"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	w := write(t, d)
	go d.Exec("pgbench", "-c", "8", "-j", "2", "-T", "60")
	d.t.Log("under load")
	time.Sleep(3 * time.Second)
	waitForRows(t, w, 50)

	begin := time.Now()
	d.Stop()
	took := time.Since(begin)
	if code := d.Container.Wait(time.Second); code != 0 || took > 25*time.Second {
		t.Errorf("exit code %d after %v", code, took)
	}
	t.Logf("the stop took %v", took)
	contains(t, d.Logs(), "INFO MP215")
	d.Restart()
	if strings.Contains(d.Logs(), repaired) {
		t.Error("the stop was not clean")
	}
	w.MoveTo(d.Inside())
	waitForRows(t, w, 50)
	StandardCheck(t, d, w)
}

// TestTerminate sends a real SIGTERM to a busy database, as a platform can do.
// Docker sends SIGINT in TestCleanStop, because of the official image.
func TestTerminate(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t)})
	if out, err := d.Exec("pgbench", "-i", "-s", "10", "-q"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	d.Query("create table texts as select n, md5(n::text) as content from generate_series(1, 50000) n")
	d.Query("create index on texts (content)")
	w := write(t, d)
	go d.Exec("pgbench", "-c", "8", "-j", "2", "-T", "60")
	time.Sleep(3 * time.Second)
	waitForRows(t, w, 50)

	begin := time.Now()
	d.Signal("TERM")
	if code := d.Container.Wait(25 * time.Second); code != 0 {
		t.Errorf("exit code %d", code)
	}
	t.Logf("the stop took %v", time.Since(begin))
	contains(t, d.Logs(), "INFO MP215", "database system is shut down")

	before := len(d.Logs())
	d.Restart()
	if strings.Contains(d.Logs()[before:], repaired) {
		t.Error("the stop was not clean")
	}
	// pgbench changes three balances and adds one row in each transaction.
	if got := d.Query(`select concat_ws(' ',
		(select sum(abalance) from pgbench_accounts) = (select coalesce(sum(delta), 0) from pgbench_history),
		(select sum(tbalance) from pgbench_tellers) = (select coalesce(sum(delta), 0) from pgbench_history),
		(select sum(bbalance) from pgbench_branches) = (select coalesce(sum(delta), 0) from pgbench_history),
		(select count(*) > 0 from pgbench_history),
		(select count(*) = 50000 and bool_and(content = md5(n::text)) from texts))`); got != "t t t t t" {
		t.Errorf("the data is not consistent: %s", got)
	}
	w.MoveTo(d.Inside())
	waitForRows(t, w, 50)
	// This finds each confirmed row that is missing, and checks each index.
	StandardCheck(t, d, w)
}

// TestRestarts restarts ten times in a row, with clean stops and crashes.
func TestRestarts(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t)})
	w := write(t, d)
	for i := range 10 {
		waitForRows(t, w, 20)
		if i%2 == 0 {
			d.Stop()
		} else {
			d.Kill()
		}
		d.Restart()
		w.MoveTo(d.Inside())
	}
	waitForRows(t, w, 20)
	StandardCheck(t, d, w)
}

// moments are when a test interrupts a start. A creation takes about 1 second.
func moments(t *testing.T, test func(t *testing.T, after time.Duration)) {
	docker.Need(t)
	t.Parallel()
	for _, ms := range []int{50, 200, 400, 600, 800, 900, 1000, 1100, 1200, 1600} {
		t.Run(fmt.Sprintf("%dms", ms), func(t *testing.T) {
			t.Parallel()
			test(t, time.Duration(ms)*time.Millisecond)
		})
	}
}

// TestKillDuringCreation shows that a half-created database never starts, and
// that the newest password in the log always works.
func TestKillDuringCreation(t *testing.T) {
	var interrupted atomic.Int32
	t.Cleanup(func() {
		n := interrupted.Load()
		switch {
		case t.Skipped() || n >= 2:
		case t.Failed():
			t.Logf("only %d creations were interrupted, but this test already failed: read its first failure", n)
		default:
			t.Errorf("only %d creations were interrupted, so this test proves nothing", n)
		}
	})
	moments(t, func(t *testing.T, after time.Duration) {
		volume := docker.Volume(t)
		d := Run(t, Options{Volume: volume, Env: map[string]string{}})
		time.Sleep(after)
		d.Kill()
		before := len(d.Logs())
		d.RestartNoWait()
		for deadline := time.Now().Add(30 * time.Second); !strings.Contains(d.Logs()[before:], "INFO MP201"); time.Sleep(100 * time.Millisecond) {
			if d.Stopped() && strings.Contains(d.Logs()[before:], "REFUSED MP222") {
				// The kill came between two steps of Postgres. TestEmptyLock always
				// has this case.
				t.Log("the kill left an empty lock file")
				unlock(t, volume)
				before = len(d.Logs())
				d.RestartNoWait()
				continue
			}
			if time.Now().After(deadline) || d.Stopped() {
				t.Fatal("the database does not start")
			}
		}
		d.Password = d.GeneratedPassword()
		if strings.Contains(d.Logs()[:before], "INFO MP202") && strings.Contains(d.Logs()[before:], "INFO MP202") {
			interrupted.Add(1)
		}
		d.Wait()
		if out, _ := d.Exec("ls", Root+"/19"); out != "docker" {
			t.Errorf("the volume has %q", out)
		}
		StandardCheck(t, d, nil)
	})
}

// TestStopDuringCreation shows that the image obeys a stop at each moment.
func TestStopDuringCreation(t *testing.T) {
	moments(t, func(t *testing.T, after time.Duration) {
		d := Run(t, Options{Volume: docker.Volume(t)})
		time.Sleep(after)
		begin := time.Now()
		d.Stop()
		if code := d.Container.Wait(time.Second); code != 0 || time.Since(begin) > 10*time.Second {
			t.Errorf("exit code %d after %v", code, time.Since(begin))
		}
		if strings.Contains(d.Logs(), "[magic] ERROR") {
			t.Error("a normal stop reports an error")
		}
		d.Restart()
	})
}

// TestKillDuringStart kills the database while it repairs itself.
func TestKillDuringStart(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t)})
	w := write(t, d)
	waitForRows(t, w, 300)
	d.Kill()
	for _, ms := range []int{50, 150, 250, 350, 500} {
		d.Container.Restart()
		time.Sleep(time.Duration(ms) * time.Millisecond)
		d.Kill()
	}
	d.Restart()
	w.MoveTo(d.Inside())
	waitForRows(t, w, 20)
	StandardCheck(t, d, w)
}

// TestPostgresEnds shows that the container does not stay without Postgres.
func TestPostgresEnds(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t)})
	if out, err := d.Exec("bash", "-c", "kill -9 $(head -1 "+Root+"/19/docker/postmaster.pid)"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if code := d.Container.Wait(10 * time.Second); code != 1 {
		t.Errorf("exit code %d", code)
	}
	contains(t, d.Logs(), "ERROR MP212")
	d.Restart()
	StandardCheck(t, d, nil)
}

// TestOfficialVolume continues a database of the official image, after a clean
// stop and after a crash.
func TestOfficialVolume(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	for name, crash := range map[string]bool{"clean": false, "crash": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			volume := docker.Volume(t)
			old := Official(t, "19-trixie", volume, map[string]string{"POSTGRES_USER": "shop"})
			for _, sql := range []string{
				"create table a as select n, md5(n::text) from generate_series(1, 50000) n",
				"alter system set listen_addresses = '*'",
			} {
				if out, err := old.Exec("psql", "-U", "shop", "-c", sql); err != nil {
					t.Fatalf("%v %s", err, out)
				}
			}
			if crash {
				old.Kill()
			} else {
				old.Stop()
			}
			// The image for Alpine has a different user number, and Kubernetes
			// can add rights for a group.
			docker.Shell(t, image, volume, Root, "chown -R 70:70 19; chmod 2770 19/docker")

			d := Run(t, Options{Volume: volume, Env: map[string]string{"POSTGRES_USER": "shop"}})
			d.Password = Password
			d.Wait()
			contains(t, waitForLog(t, d, "INFO MP201"), "INFO MP217", "16MB")
			if err := try(d.Outside()); err == nil {
				t.Error("the old access rules open the database")
			}
			if got := d.Query("select count(*)::text from a"); got != "50000" {
				t.Errorf("%s rows", got)
			}
			if err := check.PrepareExtensions(t.Context(), d.Inside(), "vector", "hstore"); err != nil {
				t.Fatal(err)
			}
			w := write(t, d)
			waitForRows(t, w, 20)
			d.Stop()
			d.Restart()
			w.MoveTo(d.Inside())
			waitForRows(t, w, 20)
			StandardCheck(t, d, w)
		})
	}
}
