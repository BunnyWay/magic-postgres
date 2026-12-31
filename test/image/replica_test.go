package image

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
)

const (
	replicaRole     = "magic_postgres_replica"
	replicaPassword = "test-copy-secret"
	identify        = "IDENTIFY_SYSTEM"
)

// replication uses a physical replication connection. A normal session cannot run IDENTIFY_SYSTEM.
func replication(client *docker.Container, host, user, password, mode, command string) (string, error) {
	return client.Exec("env", "PGPASSWORD="+password, "psql", "-XwAtc", command,
		"host="+host+" user="+user+" replication=true sslmode="+mode+" connect_timeout=5")
}

func TestReplicaLogin(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	o := Options{Volume: docker.Volume(t), Env: with(normal, "ALLOWED_IPS", n.list(), "REPLICA_PASSWORD", replicaPassword,
		"POSTGRES_CONFIG", "log_statement = 'all'")}
	d := Start(t, o)
	n.Join(d.Container, serverHost)
	id := d.Query("select system_identifier::text from pg_control_system()")
	check := func(client *docker.Container, password, mode, want string) {
		t.Helper()
		out, err := replication(client, n.host(), replicaRole, password, mode, identify)
		if want != "" {
			fails(t, mode, want, out, err)
		} else if err != nil || !strings.HasPrefix(out, id+"|") {
			t.Errorf("IDENTIFY_SYSTEM: %s %v", out, err)
		}
	}
	check(n.allowed, replicaPassword, "require", "")
	check(n.allowed, replicaPassword, "disable", noTLS)
	check(n.allowed, "wrong", "require", badPassword)
	check(n.other, replicaPassword, "require", noRule)
	out, err := from(n.allowed, &Database{User: replicaRole, Name: d.Name}, n.host(), replicaPassword, "sslmode=require")
	fails(t, "database session", "pg_hba.conf rejects connection", out, err)
	status, ok := console(d, "status")
	if !ok || strings.Contains(d.Logs()+status, replicaPassword) || strings.Contains(d.Logs(), "SCRAM-SHA-256$") {
		t.Error("status fails or a secret appears in the log or status")
	}
	d.Stop()
	o.Env["REPLICA_PASSWORD"] = "new-" + replicaPassword
	d = Start(t, o)
	n.server++
	n.Join(d.Container, n.server)
	check(n.allowed, replicaPassword, "require", badPassword)
	check(n.allowed, o.Env["REPLICA_PASSWORD"], "require", "")
	StandardCheck(t, d, nil)
}

func TestReplicaTurnOff(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	image, _ := build(t)
	o := Options{Volume: docker.SmallVolume(t, image, 1024),
		Env:  with(normal, "ALLOWED_IPS", n.list(), "REPLICA_PASSWORD", replicaPassword, "POSTGRES_CONFIG", "max_slot_wal_keep_size = 64MB"),
		Args: []string{"postgres", "-c", "max_slot_wal_keep_size=-1"}}
	d := Start(t, o)
	n.Join(d.Container, n.server)
	const saved = "select setting from pg_file_settings where name = 'max_slot_wal_keep_size' and sourcefile like '%/postgresql.auto.conf'"
	if d.Query("show max_slot_wal_keep_size") != "128MB" || d.Query(saved) != "128MB" {
		t.Error("the active or saved slot limit differs from 128 MB")
	}
	if d.Query("select count(*) from pg_replication_slots") != "0" {
		t.Fatal("the image creates a slot")
	}
	if _, err := replication(n.allowed, n.host(), replicaRole, replicaPassword, "require", "CREATE_REPLICATION_SLOT "+replicaRole+" PHYSICAL (RESERVE_WAL true)"); err != nil {
		t.Fatal(err)
	}
	d.Query("create table writes as select 1 as n")
	if d.Query("select count(*) from pg_replication_slots where restart_lsn is not null") != "1" {
		t.Fatal("the client retains no WAL")
	}
	d.Stop()
	o.Env, o.Args = with(normal, "ALLOWED_IPS", n.list()), nil
	d = Start(t, o)
	n.server++
	n.Join(d.Container, n.server)
	out, err := replication(n.allowed, n.host(), replicaRole, replicaPassword, "require", identify)
	fails(t, "after removal", noRule, out, err)
	d.Query("insert into writes select generate_series(2,10000)")
	d.Query("checkpoint")
	if d.Query("select count(*) from writes") != "10000" || d.Query("select count(*) from pg_replication_slots") != "0" ||
		d.Query("select count(*) from pg_roles where rolname = '"+replicaRole+"'") != "0" ||
		d.Query(saved) != "<nil>" || d.Query("show max_slot_wal_keep_size") != "-1" {
		t.Error("writes are missing or the slot, role or limit stays")
	}
	StandardCheck(t, d, nil)
}

func TestReplicaWithoutAccess(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), Env: with(normal, "REPLICA_PASSWORD", replicaPassword)})
	contains(t, d.Logs(), "WARNING MP503", "REPLICA_PASSWORD")
	out, err := replication(d.Container, "127.0.0.1", replicaRole, replicaPassword, "disable", identify)
	fails(t, "without outside access", noRule, out, err)
	if d.Query("show max_slot_wal_keep_size") == "-1" || d.Query("select count(*) from pg_replication_slots") != "0" {
		t.Error("no limit or an unexpected slot")
	}
	StandardCheck(t, d, nil)
}

func TestReplicaConflict(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	o := Options{Volume: docker.Volume(t), Env: with(normal, "ALLOWED_IPS", n.list())}
	d := Start(t, o)
	d.Query("create role " + replicaRole + " nologin")
	d.Stop()
	o.Env["REPLICA_PASSWORD"] = replicaPassword
	d = Start(t, o)
	n.Join(d.Container, n.server)
	contains(t, d.Logs(), "WARNING MP505", replicaRole)
	out, err := replication(n.allowed, n.host(), replicaRole, replicaPassword, "require", identify)
	fails(t, "role conflict", noRule, out, err)
	const unchanged = "select count(*) from pg_authid where rolname = '" + replicaRole + "' and not rolcanlogin and not rolreplication and rolpassword is null"
	if d.Query(unchanged) != "1" {
		t.Error("the image changes the existing role")
	}
	d.Stop()
	delete(o.Env, "REPLICA_PASSWORD")
	d = Start(t, o)
	if d.Query(unchanged) != "1" {
		t.Error("the image removes the existing role")
	}
	StandardCheck(t, d, nil)
}

func TestReplicaEd25519(t *testing.T) {
	docker.Need(t)
	// Ordinary database clients must also connect with this certificate.
	t.Setenv("PGCHANNELBINDING", "disable")
	n := newInternet(t)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	d := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv(
		"TLS_CERTIFICATE", block("CERTIFICATE", der), "TLS_KEY", block("PRIVATE KEY", private))})
	n.Join(d.Container, n.server)
	contains(t, d.Logs(), "WARNING MP504", "Ed25519", "INFO MP605")
	out, err := replication(n.allowed, n.host(), replicaRole, replicaPassword, "require channel_binding=disable", identify)
	fails(t, "Ed25519", noRule, out, err)
	r := Run(t, Options{Volume: docker.Volume(t), Env: n.replicaEnv()})
	n.Join(r.Container, replicaHost)
	waitsForPrimary(t, r, noProof)
	if d.Query("select count(*) from pg_replication_slots") != "0" {
		t.Error("the replica gets a slot with an Ed25519 certificate")
	}
	StandardCheck(t, d, nil)
}

func TestReplicaMinimalWAL(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	o := Options{Volume: docker.Volume(t), Env: with(normal, "REPLICA_PASSWORD", replicaPassword, "POSTGRES_CONFIG", "wal_level = minimal\nmax_wal_senders = 0")}
	refusedUnchanged(t, o, "REFUSED MP213", "wal_level is minimal")
}
