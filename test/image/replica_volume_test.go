package image

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/writer"
)

// stoppedCopy writes the folder of a copy that did not end.
const stoppedCopy = `mkdir -p 19/docker.replica/data; echo 19 > 19/docker.replica/PG_VERSION; echo '{"format":1,"state":"copying","system_id":"0"}' > 19/docker.replica/state.json`

// load starts a writer on a primary, and waits for its first rows.
func load(t *testing.T, p *Database) *writer.Writer {
	t.Helper()
	w, err := writer.Start(t.Context(), p.Inside())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Stop)
	writesOn(t, w)
	return w
}

// TestReplicaVolume has the rest of a copy, and files that are not from it. The
// primary answers, so only the check of the volume protects these files.
func TestReplicaVolume(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	p := Start(t, Options{Volume: docker.Volume(t), Env: with(normal, "ALLOWED_IPS", anyone, "REPLICA_PASSWORD", replicaPassword)})
	_, env := through(t, p, fast)

	// The folder of a replica is empty, and a database is in an old place.
	volume := docker.Volume(t)
	docker.Shell(t, image, volume, Root, "mkdir -p 19/docker.replica data/global; echo 19 > data/PG_VERSION; echo x > data/global/pg_control")
	refusedUnchanged(t, Options{Volume: volume, Env: env}, "REFUSED MP204", Root+"/data")

	// The mark is a link to the one of a different folder, and a database is in the folder.
	volume = docker.Volume(t)
	docker.Shell(t, image, volume, Root, stoppedCopy+`; mkdir other; mv 19/docker.replica/state.json other/; ln -s ../../other/state.json 19/docker.replica/state.json
		cd 19/docker.replica/data; mkdir global base; echo 19 > PG_VERSION; echo x > global/pg_control; echo mine > base/1`)
	refusedUnchanged(t, Options{Volume: volume, Env: env}, "REFUSED MP511", "state.json is not a regular file")

	// A second volume is in the folder. The mark on the first one is not for it.
	outer, second := docker.Volume(t), docker.Volume(t)
	docker.Shell(t, image, outer, Root, stoppedCopy)
	docker.Shell(t, image, second, Root, "echo 19 > PG_VERSION; mkdir base; echo mine > base/1")
	before := Snapshot(t, second)
	refusedUnchanged(t, Options{Volume: outer, More: map[string]string{second: Root + "/19/docker.replica/data"}, Env: env},
		"REFUSED MP207", "The volume is at "+Root+"/19/docker.replica/data.")
	if after := Snapshot(t, second); after != before {
		t.Errorf("the second volume changed.\nbefore:\n%s\nafter:\n%s", before, after)
	}

	// A complete replica needs a new copy, and its start writes this in state.json.
	// The name of the new file leads to a file of the database.
	volume = docker.Volume(t)
	r := Run(t, Options{Volume: volume, Env: env})
	r.of(p)
	attached(t, p)
	r.Stop()
	slotFree(t, p)
	p.Query("select pg_drop_replication_slot('" + replicaRole + "')")
	docker.Shell(t, image, volume, Root, "ln -s data/global/pg_control 19/docker.replica/state.json.new")
	refusedUnchanged(t, Options{Volume: volume, Env: env}, "REFUSED MP511", "state.json.new is not a regular file")

	StandardCheck(t, p, nil)
}

// TestReplicaLink has a link at /var/lib/postgresql/19. The primary answers, so
// only the check of the path protects the files behind the link.
func TestReplicaLink(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	p := Start(t, Options{Volume: docker.Volume(t), Env: with(normal, "ALLOWED_IPS", anyone, "REPLICA_PASSWORD", replicaPassword)})
	_, env := through(t, p, fast)
	const (
		away = "/mnt/replica"
		// behind moves the copy to the root of the volume that the link leads to.
		behind   = stoppedCopy + "; mv 19/docker.replica . && rmdir 19"
		database = "mkdir -p old/global; echo 19 > old/PG_VERSION; echo x > old/global/pg_control"
	)
	for name, c := range map[string]struct {
		link, files string
		// second and third write the files of the other volumes. Without a command, there is no volume.
		second, third string
	}{
		"empty volume":         {away, "", "true", ""},
		"copy and a database":  {away, "", behind + "; " + database, ""},
		"volume in the copy":   {away, "", behind, "echo 19 > PG_VERSION; mkdir base; echo mine > base/1"},
		"folder on the volume": {"real", "mkdir real; echo mine > real/notes", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := Options{Volume: docker.Volume(t), More: map[string]string{}, Env: env}
			docker.Shell(t, image, o.Volume, Root, "ln -s "+c.link+" 19; "+c.files)
			before := map[string]string{}
			for folder, files := range map[string]string{away: c.second, away + "/docker.replica/data": c.third} {
				if files != "" {
					volume := docker.Volume(t)
					docker.Shell(t, image, volume, Root, files)
					o.More[volume], before[volume] = folder, Snapshot(t, volume)
				}
			}
			before[o.Volume] = Snapshot(t, o.Volume)
			log := Refused(t, o)
			contains(t, log, "REFUSED MP531", "The symbolic link is "+Root+"/19.", "The image changed nothing.",
				`"event":"start_refused","code":"MP531"`)
			if strings.Contains(log, copyStarts) || strings.Contains(log, replicaReady) {
				t.Error("a copy or a database starts")
			}
			for volume, files := range before {
				if after := Snapshot(t, volume); after != files {
					t.Errorf("a volume changed.\nbefore:\n%s\nafter:\n%s", files, after)
				}
			}
		})
	}
}

// TestReplicaCopyInterrupted ends the container during the copy. The next start
// makes the copy again.
func TestReplicaCopyInterrupted(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	for name, kill := range map[string]bool{"kill": true, "clean stop": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The primary keeps a silent connection until the test releases it.
			p := Start(t, Options{Volume: docker.Volume(t), Env: with(normal, "ALLOWED_IPS", anyone, "REPLICA_PASSWORD", replicaPassword,
				"POSTGRES_CONFIG", "wal_sender_timeout = 10min")})
			w := load(t, p)
			slow, env := through(t, p, 200<<10)
			volume := docker.Volume(t)
			// The image deletes no other file.
			docker.Shell(t, image, volume, Root, "mkdir notes; echo mine > notes/a")
			r := Run(t, Options{Volume: volume, Env: env})
			copying(t, r, 1)
			release := func() {}
			if kill {
				// The files can arrive before the connection for the changes uses the
				// slot. A free slot is no obstacle for the next copy.
				attached(t, p)
				release = slow.hold()
				defer release()
				r.Kill()
				state := docker.Shell(t, image, volume, Root, "cat 19/docker.replica/state.json; ls 19/docker.replica/data")
				if !strings.Contains(state, `"state":"copying"`) || !strings.Contains(state, "base") {
					t.Fatalf("the volume has no stopped copy: %s", state)
				}
				refusedUnchanged(t, Options{Image: release3, Volume: volume, Env: env}, "REFUSED MP204")
				refusedUnchanged(t, Options{Volume: volume}, "REFUSED MP511", "REPLICA_OF has no value")
			} else {
				r.Stop()
				if code := r.Container.Wait(time.Second); code != 0 {
					t.Errorf("after a stop, the exit code is %d", code)
				}
				contains(t, r.Logs(), "INFO MP519")
				noCopy(t, volume, "after a stop")
			}
			writesOn(t, w)

			r.RestartNoWait()
			if kill {
				waitFor(t, r, "The primary still has the connection of a replica.", 1, 30*time.Second)
				release()
			}
			copying(t, r, 2)
			if log := r.Logs(); strings.Contains(log, "deletes the rest of a copy") != kill || strings.Contains(log, replicaReady) {
				t.Errorf("wrong messages before the end of the copy:\n%s", log)
			}
			slow.lift()
			r.of(p)
			hasRows(t, p, r, w)
			if got := root(t, r, "cat "+Root+"/notes/a"); got != "mine" {
				t.Errorf("the other file has %q", got)
			}
			StandardCheck(t, p, w)
		})
	}
}

// TestReplicaCopyNoSpace has a volume that is smaller than the primary.
func TestReplicaCopyNoSpace(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	n := newInternet(t)
	p := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv()})
	n.Join(p.Container, serverHost)
	p.Query("create table large as select n, md5(n::text) from generate_series(1, 1500000) n")
	w := load(t, p)
	volume := docker.SmallVolume(t, image, 64)
	r := Run(t, Options{Volume: volume, Env: n.replicaEnv()})
	n.Join(r.Container, replicaHost)
	if code := r.Container.Wait(copyLimit); code != 1 {
		t.Errorf("exit code %d", code)
	}
	contains(t, r.Logs(), copyStarts, "ERROR MP530", "The volume has 64 MB.", `"event":"start_failed","code":"MP530"`)
	if strings.Contains(r.Logs(), "about 0 MB") {
		t.Error("the log has a size that nobody knows")
	}
	if strings.Contains(r.Logs(), copyEnds) || strings.Contains(r.Logs(), replicaReady) {
		t.Error("a database starts from a part of the files")
	}
	noCopy(t, volume, "after a copy without space")
	writesOn(t, w)
	if w.Longest() > 10*time.Second {
		t.Errorf("a write on the primary needed %s", w.Longest())
	}
	StandardCheck(t, p, w)
}

// TestReplicaCopyUnderLoad writes more WAL during the copy than the primary keeps
// for a replica. The files of the database are slow, and the WAL is not: its
// connection is the last one of the copy program.
func TestReplicaCopyUnderLoad(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	p := Start(t, Options{Volume: docker.SmallVolume(t, image, 1024), Env: with(normal, "ALLOWED_IPS", anyone, "REPLICA_PASSWORD", replicaPassword,
		"POSTGRES_CONFIG", "min_wal_size = 16MB\nmax_wal_size = 64MB")})
	w := load(t, p)
	slow, env := through(t, p, 200<<10)
	// The first connection asks for the identity of the primary.
	slow.only = 2
	const bound = (128 + 64) << 20
	expect(t, p, "status", 10*time.Second, fmt.Sprintf("%d bytes", bound))
	r := Run(t, Options{Volume: docker.Volume(t), Env: env})
	copying(t, r, 1)

	from, begin := p.Query("select pg_current_wal_lsn()::text"), time.Now()
	written := func() (n int64) {
		fmt.Sscan(p.Query("select pg_wal_lsn_diff(pg_current_wal_lsn(), '"+from+"')::bigint::text"), &n)
		return n
	}
	var peak int64
	for written() < bound+bound/4 {
		changes(t, p, 10)
		peak = max(peak, statusBytes(t, p, "Retained WAL"))
	}
	total, took := written(), time.Since(begin)
	t.Logf("%d MB of WAL in %s, %.1f MB/s. The slot limit is 128 MB, the limit in the status %d MB, and the slot kept %d MB at most",
		total>>20, took.Round(time.Second), float64(total>>20)/took.Seconds(), bound>>20, peak>>20)
	if strings.Contains(r.Logs(), copyEnds) {
		t.Fatal("the copy ended before the load, so the test proves nothing")
	}
	slow.lift()
	// The load continues until the replica takes the changes itself.
	for deadline := time.Now().Add(copyLimit); !strings.Contains(r.Logs(), replicaReady); changes(t, p, 5) {
		if time.Now().After(deadline) || r.Stopped() {
			t.Fatal("the replica does not start")
		}
	}
	r.of(p)
	attached(t, p)
	hasRows(t, p, r, w)
	if strings.Contains(p.Logs(), "WARNING MP50") {
		t.Error("the primary gives the slot up")
	}
	StandardCheck(t, p, w)
}
