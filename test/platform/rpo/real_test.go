package rpo

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// TestRealCrash runs both scripts in the real image, with the local S3 stand-in. It
// proves the scripts, and nothing about bunny.net. RPO_TEST_IMAGE can name an image
// on this computer. Without it, the test builds the project.
func TestRealCrash(t *testing.T) {
	docker.Need(t)
	image := os.Getenv("RPO_TEST_IMAGE")
	if image == "" {
		image = docker.Build(t, "../../..")
	}
	const name, zone, ca = "de-s3.storage.bunnycdn.com", "rpo-zone", "/etc/s3-ca.pem"
	store, err := s3.Start(zone, "write-password", "read-password")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	c := docker.Start(t, docker.Options{Image: image, Ports: []string{}, Hosts: []string{name}, Files: map[string][]byte{ca: store.CA},
		Volumes: map[string]string{docker.Volume(t): "/var/lib/postgresql"},
		Env: map[string]string{"POSTGRES_PASSWORD": "x", "BACKUPS": "on", "BACKUP_NAME": "rpo", "BACKUP_PASSPHRASE": "y", "BACKUP_INTERVAL": "5s",
			"S3_ENDPOINT": fmt.Sprintf("%s:%d", name, store.Port), "S3_BUCKET": zone, "S3_SECRET_KEY": "write-password", "SSL_CERT_FILE": ca}})
	// The platform starts a container again that ended.
	if out, err := exec.Command("docker", "update", "--restart", "unless-stopped", c.ID).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	restarts := func() string {
		out, _ := exec.Command("docker", "inspect", "-f", "{{.RestartCount}} {{.State.Running}}", c.ID).Output()
		return strings.TrimSpace(string(out))
	}
	inside := func(script string) (string, error) { // Like apps console, with a terminal.
		out, err := exec.Command("docker", "exec", "-t", c.ID, "bash", "-c", script).CombinedOutput()
		return string(out), err
	}
	sql := func(text string) (string, error) {
		return c.Exec("psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "postgres", "-c", text)
	}
	until := func(what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(2 * time.Minute); !done(); time.Sleep(200 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no %s", what)
			}
		}
	}
	look := func() Look {
		t.Helper()
		out, err := inside(LookScript)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		l, err := ParseLook(out, time.Now())
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return l
	}
	until("first backup", func() bool { return strings.Contains(c.Logs(), "INFO MP308") })
	if _, err := sql("create table orders (n int primary key)"); err != nil {
		t.Fatal(err)
	}
	id, err := sql("select system_identifier from pg_control_system()")
	if err != nil {
		t.Fatal(err)
	}

	if l := look(); l.Supervisor != "S" || l.Alive == 0 || len(l.Crashed()) != 2 {
		t.Errorf("before the crash: %+v", l)
	}
	// A wrong ID must change nothing.
	other, _ := CrashScript("7")
	if out, err := inside(other); err == nil {
		t.Errorf("the script ended a different database: %s", out)
	}
	confirmed := 0
	for n := 1; n <= 40; n++ {
		if _, err := sql(fmt.Sprintf("insert into orders values (%d)", n)); err != nil {
			t.Fatal(err)
		}
		confirmed++
	}

	script, err := CrashScript(id)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := inside(script); err != nil || strings.TrimSpace(out) != "killed=yes" {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := sql("insert into orders values (0)"); err == nil {
		t.Error("the database still accepts writes")
	}
	after, objects := look(), store.Objects()
	if p := after.Crashed(); p != nil || after.SystemID != id {
		t.Errorf("%+v %q", after, p)
	}
	// Two intervals of the archive.
	time.Sleep(12 * time.Second)
	last := look()
	if !after.Same(last) || !maps.Equal(objects, store.Objects()) || restarts() != "0 true" {
		t.Errorf("something changed after the crash: %+v %+v, %s", after, last, restarts())
	}
	if out, err := inside(script); err == nil {
		t.Errorf("a second crash was accepted: %s", out)
	}
	t.Logf("%+v", last)

	// Without the frozen main program, the platform would start the database again,
	// and no write is lost. The looks must show this.
	if out, err := inside("kill -CONT $(pgrep -P 1 -u 0 -x magic-postgres)"); err != nil {
		t.Logf("%v %s", err, out) // The container can end first.
	}
	until("new start", func() bool {
		n, err := sql("select count(*) from orders")
		return err == nil && n == fmt.Sprint(confirmed)
	})
	until("upload after the new start", func() bool { return !maps.Equal(objects, store.Objects()) })
	if l := look(); after.Same(l) || len(l.Crashed()) == 0 {
		t.Errorf("the new start is not visible: %+v", l)
	}
	if restarts() == "0 true" {
		t.Error("the container did not start again")
	}
}
