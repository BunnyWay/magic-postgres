// Package image runs the real image for the tests of level 2.
package image

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/check"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
	"github.com/BunnyWay/magic-postgres/test/writer"
)

const (
	// Root is where the customer attaches the volume.
	Root = "/var/lib/postgresql"
	// Password is the password in the settings of most tests.
	Password = "customer-password"

	podPort = "15432"
)

var built struct {
	sync.Once
	image, pod string
	// by is the test that builds. Only its output has the reason of a failure.
	by string
}

func build(t *testing.T) (image, pod string) {
	t.Helper()
	docker.Need(t)
	built.Do(func() {
		built.by = t.Name()
		_, file, _, _ := runtime.Caller(0)
		here := filepath.Dir(file)
		var both sync.WaitGroup
		both.Go(func() { built.image = docker.Build(t, filepath.Join(here, "..", "..")) })
		both.Go(func() { built.pod = docker.Build(t, filepath.Join(here, "pod")) })
		both.Wait()
	})
	if built.image == "" || built.pod == "" {
		t.Fatalf("the image does not build: the first failure is in the output of %s", built.by)
	}
	return built.image, built.pod
}

// Options describe one start of the image.
type Options struct {
	// Env has the settings. Nil sets only the password.
	Env map[string]string
	// Volume is the volume of the customer. Empty means no volume.
	Volume string
	// Folder replaces Root as the place of the volume.
	Folder string
	// Second is one more volume, at /data.
	Second string
	// More has more volumes, each with its folder.
	More       map[string]string
	Files      map[string][]byte
	Entrypoint string
	Args       []string
	// User replaces the Linux user of the container.
	User string
	// Image replaces the image of the project.
	Image string
	// S3 gets the backups. The settings then have its address and its key.
	S3 *s3.Server
	// Ports are more ports that this computer can reach.
	Ports []string
}

const (
	// s3Host is a real address of Bunny S3. In the container, it leads to the
	// stand-in, so the settings are the same as on the platform.
	s3Host = "de-s3.storage.bunnycdn.com"
	s3Zone = "test-zone"
	s3Key  = "test #secret=key"
	// caFile is the certificate of the stand-in. OpenSSL trusts it because of
	// its own variable, and the image still checks each certificate.
	caFile = "/etc/s3-ca.pem"
)

// S3 starts an empty stand-in for one test.
func S3(t *testing.T) *s3.Server {
	t.Helper()
	docker.Need(t)
	s, err := s3.Start(s3Zone, s3Key, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// connect gives a container the way to the stand-in.
func connect(o *docker.Options, s *s3.Server, settings bool) {
	add := map[string]string{"SSL_CERT_FILE": caFile}
	if settings {
		add["S3_ENDPOINT"], add["S3_BUCKET"], add["S3_SECRET_KEY"] = fmt.Sprintf("%s:%d", s3Host, s.Port), s3Zone, s3Key
		add["BACKUP_NAME"] = "shop"
	}
	for name, value := range add {
		// The test can select other values.
		if _, ok := o.Env[name]; !ok {
			o.Env[name] = value
		}
	}
	o.Files = maps.Clone(o.Files)
	if o.Files == nil {
		o.Files = map[string][]byte{}
	}
	o.Files[caFile] = s.CA
	o.Hosts = append(o.Hosts, s3Host)
}

// Database is one container of the image, and a second container in its pod.
type Database struct {
	*docker.Container
	User, Password, Name string

	t  *testing.T
	s3 *s3.Server
	// passphrase is the one in the settings.
	passphrase string
	podImage   string
	pod        *docker.Container
}

// Run starts the image, and does not wait for the database.
func Run(t *testing.T, o Options) *Database {
	t.Helper()
	image, pod := build(t)
	if o.Image != "" {
		image = o.Image
	}
	if o.Env == nil {
		o.Env = map[string]string{"POSTGRES_PASSWORD": Password}
	}
	d := &Database{t: t, s3: o.S3, passphrase: o.Env["BACKUP_PASSPHRASE"], podImage: pod, User: "postgres", Password: o.Env["POSTGRES_PASSWORD"]}
	if user := o.Env["POSTGRES_USER"]; user != "" {
		d.User = user
	}
	d.Name = d.User
	if name := o.Env["POSTGRES_DB"]; name != "" {
		d.Name = name
	}
	options := docker.Options{
		Image: image, Env: maps.Clone(o.Env), Files: o.Files, Entrypoint: o.Entrypoint, Args: o.Args, User: o.User,
		Ports: append([]string{"5432", podPort}, o.Ports...),
	}
	options.Volumes = map[string]string{}
	maps.Copy(options.Volumes, o.More)
	if o.Second != "" {
		options.Volumes[o.Second] = "/data"
	}
	if o.Volume != "" {
		if o.Folder == "" {
			o.Folder = Root
		}
		options.Volumes[o.Volume] = o.Folder
	}
	if o.S3 != nil {
		connect(&options, o.S3, true)
	}
	d.Container = docker.Start(t, options)
	// A container that refuses to start is gone now, and has no network.
	if _, err := d.Address(); err == nil {
		d.pod = docker.StartInPod(t, pod, d.Container)
	}
	return d
}

// Start starts the image, and waits until the database accepts connections.
func Start(t *testing.T, o Options) *Database {
	t.Helper()
	d := Run(t, o)
	if d.Password == "" {
		d.Password = d.GeneratedPassword()
	}
	d.Wait()
	return d
}

// Refused starts the image, and expects that it refuses. It returns the log.
func Refused(t *testing.T, o Options) string {
	t.Helper()
	d := Run(t, o)
	if code := d.Container.Wait(20 * time.Second); code != 1 {
		t.Fatalf("exit code %d", code)
	}
	return d.Logs()
}

var connectionText = regexp.MustCompile(`postgres://[^:\s]+:([A-Z2-7]{26})@localhost:5432/`)

// GeneratedPassword reads the newest generated password from the log.
func (d *Database) GeneratedPassword() string {
	d.t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		if found := connectionText.FindAllStringSubmatch(d.Logs(), -1); found != nil {
			return found[len(found)-1][1]
		}
		if time.Now().After(deadline) {
			d.t.Fatal("no generated password in the log")
		}
	}
}

// Inside returns the connection text for a container in the same app.
func (d *Database) Inside() string { d.t.Helper(); return d.dsn(podPort) }

// Outside returns the connection text for the public port.
func (d *Database) Outside() string { d.t.Helper(); return d.dsn("5432") }

func (d *Database) dsn(port string) string {
	d.t.Helper()
	address, err := d.AddressOf(port)
	if err != nil {
		d.t.Fatal(err)
	}
	return d.dsnAt(address)
}

func (d *Database) dsnAt(address string) string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(d.User, d.Password), Host: address, Path: "/" + d.Name}
	return u.String()
}

// Wait returns when the database accepts connections from inside the pod.
func (d *Database) Wait() {
	d.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		address, err := d.AddressOf(podPort)
		if err == nil {
			err = try(d.dsnAt(address))
		}
		if err == nil {
			return
		}
		if time.Now().After(deadline) || d.Stopped() {
			d.t.Fatalf("the database does not start: %v", err)
		}
	}
}

func try(dsn string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	return c.Ping(ctx)
}

// Restart starts a stopped container again, and waits for the database.
func (d *Database) Restart() {
	d.t.Helper()
	d.RestartNoWait()
	d.Wait()
}

// RestartNoWait starts a stopped container again.
func (d *Database) RestartNoWait() {
	d.t.Helper()
	d.Container.Restart()
	// The pod gets a new network, so it needs a new second container.
	d.pod = docker.StartInPod(d.t, d.podImage, d.Container)
}

// Query runs a statement from inside the pod, and returns one text.
func (d *Database) Query(sql string) string {
	d.t.Helper()
	out, err := ask(d.t.Context(), d.Inside(), sql)
	if err != nil {
		d.t.Fatalf("%s: %v", sql, err)
	}
	return out
}

func ask(ctx context.Context, dsn, sql string) (string, error) {
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return "", err
	}
	defer c.Close(ctx)
	var out any
	rows, err := c.Query(ctx, sql)
	if err != nil {
		return "", err
	}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return "", err
		}
		if len(values) > 0 {
			out = values[0]
		}
	}
	return fmt.Sprint(out), rows.Err()
}

// Snapshot describes each file of a volume: name, owner, rights, time, and
// content.
func Snapshot(t *testing.T, volume string) string {
	t.Helper()
	image, _ := build(t)
	return docker.Shell(t, image, volume, Root, `
		find . -printf '%p %y %m %U:%G %s %T@ %l\n' | sort
		find . -type f -print0 | sort -z | xargs -0r sha256sum`)
}

// Official starts the official Postgres image on a volume.
func Official(t *testing.T, tag, volume string, env map[string]string) *docker.Container {
	t.Helper()
	docker.Need(t)
	all := map[string]string{"POSTGRES_PASSWORD": Password}
	maps.Copy(all, env)
	c := docker.Start(t, docker.Options{Image: "postgres:" + tag, Env: all, Volumes: map[string]string{volume: Root}})
	user := "postgres"
	if all["POSTGRES_USER"] != "" {
		user = all["POSTGRES_USER"]
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		// During the creation, the official image has no network port.
		out, err := c.Exec("psql", "-h", "127.0.0.1", "-U", user, "-d", "postgres", "-Atc", "select 1")
		if err == nil {
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("the official image does not start: %v %s", err, out)
		}
	}
}

// StandardCheck runs the standard check with the parts that this version of
// the image has. The writer can be nil.
func StandardCheck(t *testing.T, d *Database, w *writer.Writer) {
	t.Helper()
	target := check.Target{
		Admin:   d.Inside(),
		Writer:  w,
		Logins:  map[string]string{"inside": d.Inside()},
		Without: map[check.Part]string{check.Owner: "the image does not have it yet", check.Alerts: "only the tests of the webhook have one"},
	}
	if d.s3 == nil {
		target.Without[check.Upload], target.Without[check.Restored] = "no backups", "no backups"
	} else {
		target.Uploaded = func(file string) bool { return uploaded(d.s3, file) }
		// The backup tool does it, so this proves the backups without our program.
		target.Restore = func() (string, error) { return copyOf(t, d), nil }
	}
	if w == nil {
		target.Without[check.Rows] = "the case has no writer"
	}
	check.Check(t, target)
}
