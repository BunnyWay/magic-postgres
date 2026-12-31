package image

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/writer"
)

const noProof = "The server does not prove that it is the primary."

// TestReplicaProof answers the real probe. No request may get a password.
func TestReplicaProof(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	pair := newAuthority(t).valid(n)
	cert, err := tls.X509KeyPair([]byte(pair.pem), []byte(pair.key))
	if err != nil {
		t.Fatal(err)
	}
	for name, request := range map[string]pgproto3.BackendMessage{
		"no TLS":                        nil,
		"clear text":                    &pgproto3.AuthenticationCleartextPassword{},
		"MD5":                           &pgproto3.AuthenticationMD5Password{},
		"no password":                   &pgproto3.AuthenticationOk{},
		"SCRAM without channel binding": &pgproto3.AuthenticationSASL{AuthMechanisms: []string{"SCRAM-SHA-256"}},
	} {
		t.Run(name, func(t *testing.T) {
			l, err := net.ListenTCP("tcp", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			address := fmt.Sprintf("host.docker.internal:%d", l.Addr().(*net.TCPAddr).Port)
			r := Run(t, Options{Volume: docker.Volume(t), Env: n.replicaEnv("REPLICA_OF", address)})
			l.SetDeadline(time.Now().Add(20 * time.Second))
			c, err := l.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(10 * time.Second))
			first, err := pgproto3.NewBackend(c, c).ReceiveStartupMessage()
			if _, ok := first.(*pgproto3.SSLRequest); !ok || err != nil {
				t.Fatalf("want a TLS request, got %T, %v", first, err)
			}
			want := noProof
			if request == nil {
				want = "The primary has no TLS."
				if _, err := c.Write([]byte("N")); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := c.Write([]byte("S")); err != nil {
					t.Fatal(err)
				}
				c = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
				b := pgproto3.NewBackend(c, c)
				m, err := b.ReceiveStartupMessage()
				if _, ok := m.(*pgproto3.StartupMessage); !ok || err != nil {
					t.Fatalf("want a startup message, got %T, %v", m, err)
				}
				b.Send(request)
				if err := b.Flush(); err != nil {
					t.Fatal(err)
				}
			}
			if count, err := c.Read(make([]byte, 1)); count != 0 || !errors.Is(err, io.EOF) {
				t.Fatalf("want a closed connection without a reply, got %d bytes, %v", count, err)
			}
			waitsForPrimary(t, r, want)
		})
	}
}

// waitsForPrimary checks the reason before any file of a copy appears.
func waitsForPrimary(t *testing.T, r *Database, why string) {
	t.Helper()
	waitFor(t, r, why, 1, 25*time.Second)
	contains(t, r.Logs(), "WARNING MP513")
	if out, err := r.ExecRoot("find", Root, "-mindepth", "1"); err != nil || out != "" || strings.Contains(r.Logs(), copyStarts) {
		t.Fatalf("the replica does not wait with an empty volume: %q, %v", out, err)
	}
}

// TestReplicaRetry corrects each problem on the primary while the replica waits.
func TestReplicaRetry(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	copyVolume := docker.Volume(t)
	r := Run(t, Options{Volume: copyVolume, Env: n.replicaEnv()})
	n.Join(r.Container, replicaHost)
	waitsForPrimary(t, r, "The primary does not answer.")
	volume := docker.Volume(t)
	start := func(more ...string) *Database {
		p := Start(t, Options{Volume: volume, Env: n.primaryEnv(more...)})
		n.Join(p.Container, serverHost)
		return p
	}
	p := start("ALLOWED_IPS", n.list())
	waitsForPrimary(t, r, "The primary permits no replication login from this address.")
	p.Stop()
	p = start("REPLICA_PASSWORD", "different-"+replicaPassword)
	waitsForPrimary(t, r, "The primary refuses the password.")
	p.Stop()
	p = start()
	r.of(p)
	attached(t, p)
	contains(t, r.Logs(), copyStarts, copyEnds)

	// A new password on both sides needs no new copy.
	r.Stop()
	p.Stop()
	const changed = "new-" + replicaPassword
	p = start("REPLICA_PASSWORD", changed)
	r = n.follow(p, Options{Volume: copyVolume, Env: n.replicaEnv("REPLICA_PASSWORD", changed)})
	attached(t, p)
	if strings.Contains(r.Logs(), copyStarts) {
		t.Error("the new password starts another copy")
	}
	StandardCheck(t, p, nil)
}

// TestReplicaIdentity copies from a primary with an automatic certificate.
// Another primary has its own certificate and the same password.
func TestReplicaIdentity(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	s := newSite(t, longLife)
	s.start(docker.Volume(t), firstAddress, "REPLICA_PASSWORD", replicaPassword, "ALLOWED_IPS", s.primaryEnv()["ALLOWED_IPS"])
	waitFor(t, s.d, "INFO MP608", 1, longestSpread+20*time.Second)
	s.verified("before the copy")
	volume := docker.Volume(t)
	r := s.follow(s.d, Options{Volume: volume, Env: s.replicaEnv()})
	attached(t, s.d)
	r.Stop()
	s.d.Stop()
	r.Restart()
	contains(t, r.Logs(), "WARNING MP524", "The primary does not answer.")
	if r.Query("select pg_is_in_recovery()::text") != "true" {
		t.Fatal("the replica leaves recovery without the primary")
	}
	r.Stop()

	other := newInternet(t)
	pair := newAuthority(t).valid(other)
	const local = "10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16"
	p := Start(t, Options{Volume: docker.Volume(t), Env: other.primaryEnv("ALLOWED_IPS", local, "TLS_CERTIFICATE", pair.pem, "TLS_KEY", pair.key)})
	other.Join(p.Container, serverHost)
	other.shows(p, pair)
	address, err := p.Address()
	if err != nil {
		t.Fatal(err)
	}
	// The network must exist before the first probe of a complete copy.
	relay := newRelay(t, address, 100<<20)
	env := other.replicaEnv("REPLICA_OF", fmt.Sprintf("host.docker.internal:%d", relay.port))
	right := Run(t, Options{Volume: docker.Volume(t), Env: env})
	right.of(p)
	attached(t, p)
	right.Stop()
	image, _ := build(t)
	// A copy that can never continue still belongs to its own primary.
	for _, script := range []string{
		"true",
		"touch data/pg_wal/00000002.history",
		"rm data/pg_wal/00000002.history; sed -i s/complete/outdated/ state.json; grep -q outdated state.json",
	} {
		docker.Shell(t, image, volume, Root, "cd 19/docker.replica; "+script)
		refusedUnchanged(t, Options{Volume: volume, Env: env}, "REFUSED MP525", "different database", `"event":"start_refused","code":"MP525"`)
	}
	if p.Query("select count(*) from pg_replication_slots where slot_name = '"+replicaRole+"'") != "1" {
		t.Error("the identity check removes the slot of the other primary")
	}
	StandardCheck(t, p, nil)
}

func TestReplicaSecond(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	p := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv()})
	n.Join(p.Container, serverHost)
	first := n.follow(p, Options{Volume: docker.Volume(t), Env: n.replicaEnv()})
	attached(t, p)
	w, err := writer.Start(t.Context(), p.Inside())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	const sender = "select active_pid::text from pg_replication_slots where slot_name = '" + replicaRole + "'"
	pid := p.Query(sender)
	o := Options{Volume: docker.Volume(t), Env: n.replicaEnv()}
	before := Snapshot(t, o.Volume)
	second := Run(t, o)
	n.Join(second.Container, replicaHost+1)
	if code := second.Container.Wait(30 * time.Second); code != 1 {
		t.Fatalf("second replica exits with %d", code)
	}
	contains(t, second.Logs(), "REFUSED MP514", `"event":"start_refused","code":"MP514"`)
	if Snapshot(t, o.Volume) != before || p.Query(sender) != pid {
		t.Fatal("the refusal changes the volume or interrupts the first replica")
	}
	writesOn(t, w)
	hasRows(t, p, first, w)
	first.Stop()
	second.RestartNoWait()
	second.of(p)
	attached(t, p)
	first.Restart()
	waitFor(t, first, "WARNING MP523", 1, 25*time.Second)
	if first.Query("select pg_is_in_recovery()::text") != "true" || strings.Count(first.Logs(), copyStarts) != 1 {
		t.Error("the old replica leaves recovery or copies again")
	}
	checkStandby(t, first)
	p.Query("create table after_change as select 7 as n")
	caughtUp(t, p, second)
	if second.Query("select n from after_change") != "7" {
		t.Error("the new replica does not follow the primary")
	}
	StandardCheck(t, p, w)
}
