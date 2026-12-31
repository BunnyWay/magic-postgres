package image

import (
	"context"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
	"github.com/BunnyWay/magic-postgres/test/writer"
)

// slotPrimary reserves WAL before the first scheduled backup. The client
// disconnects before the restart with S3.
func slotPrimary(t *testing.T, s *s3.Server) (*Database, *receiver) {
	t.Helper()
	image, _ := build(t)
	t.Logf("primary image %s", image)
	n := docker.NewPublicNetwork(t)
	r := receive(t, n)
	o := Options{Volume: docker.SmallVolume(t, image, smallVolume),
		Env: with(normal, "ALLOWED_IPS", n.Four(1), "REPLICA_PASSWORD", replicaPassword,
			"POSTGRES_CONFIG", "min_wal_size = 16MB\nmax_wal_size = 64MB", "BACKUP_INTERVAL", "5s")}
	d := Start(t, o)
	n.Join(d.Container, serverHost)
	c := reserveSlot(t, n.Four(serverHost))
	c.Close(t.Context())
	d.Stop()
	o.S3 = s
	o.Env["WEBHOOK_URL"], o.Env["SSL_CERT_FILE"] = r.url, "/trust.pem"
	o.Files = map[string][]byte{"/trust.pem": append(append([]byte{}, s.CA...), r.ca...)}
	d = Start(t, o)
	n.Join(d.Container, serverHost+1)
	if d.Query("select count(*) from pg_replication_slots where not active and restart_lsn is not null") != "1" {
		t.Fatal("no disconnected slot at the start of the schedule")
	}
	waitFor(t, d, fullDone, 1, time.Minute)
	return d, r
}

func reserveSlot(t *testing.T, host string) *pgconn.PgConn {
	t.Helper()
	c, err := pgconn.Connect(t.Context(), "host="+host+" user="+replicaRole+" password="+replicaPassword+" sslmode=require replication=true connect_timeout=5")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	if _, err = c.Exec(t.Context(), "CREATE_REPLICATION_SLOT "+replicaRole+" PHYSICAL (RESERVE_WAL true)").ReadAll(); err != nil {
		t.Fatal(err)
	}
	return c
}

func waitSlotDrop(t *testing.T, d *Database) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); d.Query("select count(*) from pg_replication_slots") != "0"; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the replication slot stays")
		}
	}
}

func slotGone(t *testing.T, d *Database, r *receiver, code, event string) {
	t.Helper()
	waitFor(t, d, "WARNING "+code, 1, 15*time.Second)
	waitSlotDrop(t, d)
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(r.events(), event); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the webhook lacks %s: %s", event, r.events())
		}
	}
	log := d.Logs()
	if strings.Count(log, "WARNING MP50") != 1 || strings.Count(r.events(), event) != 1 || !strings.Contains(log, "needs a new copy") {
		t.Errorf("wrong replica warning or event count: %s", r.events())
	}
}

func statusValue(t *testing.T, d *Database, name string) string {
	t.Helper()
	out, ok := console(d, "status")
	if ok {
		for line := range strings.Lines(out) {
			if value, found := strings.CutPrefix(line, name+"  "); found {
				return strings.TrimSpace(value)
			}
		}
	}
	t.Fatalf("no %s in status: %s", name, out)
	return ""
}

func statusBytes(t *testing.T, d *Database, name string) int64 {
	t.Helper()
	value := statusValue(t, d, name)
	n, err := strconv.ParseInt(strings.TrimSuffix(value, " bytes"), 10, 64)
	if err != nil || n < 0 {
		t.Fatalf("%s: %s", name, value)
	}
	return n
}

// CREATE DATABASE needs exclusive access to template1 while it copies the database.
func TestReplicaCreateDatabase(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	t.Logf("primary image %s", image)
	d := Start(t, Options{Volume: docker.Volume(t), Env: with(normal,
		"REPLICA_PASSWORD", replicaPassword, "ALLOWED_IPS", "203.0.113.7",
		"POSTGRES_CONFIG", "log_statement = 'all'\nlog_min_duration_statement = 0")})
	// Wait for the first sample from the slot watch.
	expect(t, d, "status", 10*time.Second, "not connected")
	d.Query("create role app login")
	d.Query("create database app owner app")
	if strings.Contains(d.Logs(), "pg_catalog.pg_stat_replication") {
		t.Error("the log contains the slot query")
	}
	StandardCheck(t, d, nil)
}

func TestReplicaWALLimit(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d, r := slotPrimary(t, s)
	w := write(t, d)
	const bound = (guarded/2 + 64) << 20
	expect(t, d, "status", 10*time.Second, "not connected", fmt.Sprintf("%d bytes", bound))
	start := d.Query("select pg_current_wal_lsn()::text")
	var peak int64
	least := free(t, d)
	for range 15 {
		changes(t, d, 10)
		retained, limit := statusBytes(t, d, "Retained WAL"), statusBytes(t, d, "WAL limit")
		if limit != bound || retained > limit {
			t.Fatalf("%d retained, limit %d", retained, limit)
		}
		peak = max(peak, retained)
		least = min(least, free(t, d))
	}
	t.Logf("peak %d bytes, bound %d bytes, minimum free %d MB", peak, bound, least)
	if least <= guarded || peak == 0 || d.Query(fmt.Sprintf("select pg_wal_lsn_diff(pg_current_wal_lsn(),'%s') > %d", start, bound)) != "true" {
		t.Fatal("too little free space or WAL")
	}
	afterWALLimit(t, d, r, w)
}

func afterWALLimit(t *testing.T, d *Database, r *receiver, w *writer.Writer) {
	t.Helper()
	slotGone(t, d, r, "MP506", "replica_wal_limit")
	waitForRows(t, w, 50)
	before := strings.Count(d.Logs(), fullDone)
	if out, ok := console(d, "backup now"); !ok {
		t.Fatal(out)
	}
	waitFor(t, d, fullDone, before+1, time.Minute)
	if log := d.Logs(); strings.Contains(log, dropped) || strings.Contains(log, "MP507") || statusValue(t, d, "Gaps") != "none" {
		t.Fatal("the primary reports low space or a gap")
	}
	StandardCheck(t, d, w)
}

func TestReplicaLowSpace(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d, r := slotPrimary(t, s)
	w := write(t, d)
	changes(t, d, 40)
	fillTo(t, d, guarded-10)
	slotGone(t, d, r, "MP507", "replica_low_space")
	waitForRows(t, w, 50)
	root(t, d, "rm "+Root+"/filler")
	expect(t, d, "status", time.Minute, "Protected.")
	if strings.Contains(d.Logs(), dropped) || statusValue(t, d, "Gaps") != "none" {
		t.Fatal("the archive has a gap")
	}
	StandardCheck(t, d, w)
}

func TestReplicaWALOutage(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d, r := slotPrimary(t, s)
	w := write(t, d)
	fillTo(t, d, guarded+10)
	s.SetFaults(s3.Outage())
	changes(t, d, 50)
	slotGone(t, d, r, "MP507", "replica_low_space")
	waitFor(t, d, dropped, 1, 30*time.Second)
	log := d.Logs()
	if s.Affected() == 0 {
		t.Fatal("the outage affects no S3 request")
	}
	if strings.Index(log, "WARNING MP507") > strings.Index(log, dropped) {
		t.Fatal("the log shows MP314 before MP507")
	}
	// Write more than the remaining space while S3 still refuses each upload.
	remaining := free(t, d)
	changes(t, d, remaining+30)
	waitForRows(t, w, 50)
	t.Logf("free space before the writes %d MB, after %d MB", remaining, free(t, d))
	root(t, d, "rm "+Root+"/filler")
	s.SetFaults()
	waitFor(t, d, `"event":"gap_closed"`, 1, 3*time.Minute)
	StandardCheck(t, d, w)
}

// TestReplicaSilentCut sends one replay confirmation, then keeps the socket open
// without answering the sender. A long sender timeout keeps the process visible.
func TestReplicaSilentCut(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	t.Logf("primary image %s", image)
	n := docker.NewNetwork(t)
	d := Start(t, Options{Volume: docker.SmallVolume(t, image, smallVolume),
		Env: with(normal, "REPLICA_PASSWORD", replicaPassword, "ALLOWED_IPS", n.Four(1),
			"POSTGRES_CONFIG", "wal_sender_timeout = 120s")})
	n.Join(d.Container, serverHost)
	c := reserveSlot(t, n.Four(serverHost))
	pos := d.Query("select pg_current_wal_flush_lsn()::text")
	var hi, lo uint32
	if _, err := fmt.Sscanf(pos, "%X/%X", &hi, &lo); err != nil {
		t.Fatal(err)
	}
	f := c.Frontend()
	f.SendQuery(&pgproto3.Query{String: "START_REPLICATION SLOT " + replicaRole + " PHYSICAL " + pos})
	if err := f.Flush(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	msg, err := c.ReceiveMessage(ctx)
	if _, ok := msg.(*pgproto3.CopyBothResponse); !ok {
		t.Fatalf("start replication: %v %v", msg, err)
	}
	// PostgreSQL uses microseconds since the start of the year 2000.
	data := []byte{'r'}
	for range 3 {
		data = binary.BigEndian.AppendUint64(data, uint64(hi)<<32|uint64(lo))
	}
	data = binary.BigEndian.AppendUint64(data, uint64(time.Now().UnixMicro()-946684800000000))
	f.Send(&pgproto3.CopyData{Data: append(data, 0)})
	if err := f.Flush(); err != nil {
		t.Fatal(err)
	}
	cut := time.Now()
	expect(t, d, "status", 10*time.Second, "current")
	if statusValue(t, d, "Replica") != "connected" || statusValue(t, d, "Replica lag") != "current" {
		t.Fatal("an idle replica is not current")
	}
	last := statusValue(t, d, "Last confirmation")
	if _, err := time.Parse(time.RFC3339, last); err != nil {
		t.Fatal(err)
	}
	d.Query("create table after_cut as select 1 as n")
	for statusValue(t, d, "Replica") != "not connected" && time.Since(cut) < time.Minute {
		time.Sleep(time.Second)
	}
	if time.Since(cut) >= time.Minute || statusValue(t, d, "Last confirmation") != last || statusBytes(t, d, "Replica lag") == 0 ||
		d.Query("select state from pg_stat_replication") != "streaming" {
		t.Fatal("the silent sender gives the wrong status")
	}
	t.Logf("the status shows the cut after %s", time.Since(cut))
	// The silent sender still holds the slot. The guard must end it before the drop.
	changes(t, d, 40)
	fillTo(t, d, guarded-10)
	waitFor(t, d, "WARNING MP507", 1, 10*time.Second)
	waitSlotDrop(t, d)
	root(t, d, "rm "+Root+"/filler")
	c.Close(t.Context())
	StandardCheck(t, d, nil)
}

// A silent sender can block the checkpoint that invalidates its slot.
func TestReplicaSilentCutWALLimit(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	t.Logf("primary image %s", image)
	for name, config := range map[string]string{"default": "", "120s": "wal_sender_timeout = 120s"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := S3(t)
			n := &internet{Network: docker.NewPublicNetwork(t), t: t, server: serverHost}
			hook := receive(t, n.Network)
			const volume = 1024
			p := Start(t, Options{Volume: docker.SmallVolume(t, image, volume), S3: s,
				Env:   n.primaryEnv("POSTGRES_CONFIG", config, "WEBHOOK_URL", hook.url, "SSL_CERT_FILE", "/trust.pem"),
				Files: map[string][]byte{"/trust.pem": append(append([]byte{}, s.CA...), hook.ca...)}})
			n.Join(p.Container, serverHost)
			waitFor(t, p, fullDone, 1, time.Minute)
			r := n.follow(p, Options{Volume: docker.Volume(t), Env: n.replicaEnv()})
			attached(t, p)
			bothCurrent(t, p, r)
			w := write(t, p)
			limit := statusBytes(t, p, "WAL limit")
			if limit != (volume/8+64)<<20 {
				t.Fatalf("unexpected WAL limit %d", limit)
			}
			start := p.Query("select pg_current_wal_lsn()::text")
			n.Leave(r.Container)
			cut := time.Now()
			var peak, folder int64
			var warning time.Duration
			least := volume
			for i := 1; i <= 25; i++ {
				p.Query("select pg_logical_emit_message(false, 'load', repeat('x', 1000000)) from generate_series(1, 10)")
				if i == 1 {
					if time.Since(cut) > 5*time.Second {
						t.Fatal("the first write comes too late")
					}
					attached(t, p)
				}
				size, err := strconv.ParseInt(p.Query("select sum(size)::text from pg_ls_waldir()"), 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				folder = max(folder, size)
				peak = max(peak, statusBytes(t, p, "Retained WAL"))
				least = min(least, free(t, p))
				if warning == 0 && strings.Contains(p.Logs(), "WARNING MP506") {
					warning = time.Since(cut)
				}
				time.Sleep(time.Until(cut.Add(time.Duration(i) * time.Second)))
			}
			t.Logf("MP506 after %s, peak %d bytes, WAL folder %d bytes, limit %d bytes, minimum free %d MB", warning, peak, folder, limit, least)
			if peak == 0 || peak > limit || folder > limit || least <= volume/4 || warning == 0 {
				t.Fatal("the primary does not protect the WAL limit")
			}
			if p.Query(fmt.Sprintf("select pg_wal_lsn_diff(pg_current_wal_lsn(),'%s') > %d", start, limit)) != "true" {
				t.Fatal("too little WAL")
			}
			afterWALLimit(t, p, hook, w)
		})
	}
}
