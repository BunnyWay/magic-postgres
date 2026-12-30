package restore

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const (
	zone     = "reference-zone"
	writeKey = "write-key"
	readKey  = "read-key"
	password = "reference-password"
	root     = "/var/lib/postgresql"
	data     = root + "/19/docker"
	// version is the one that the adapters know.
	version = "pgBackRest 2.60.2"
)

var shop = restore.Place{Endpoint: "host.docker.internal", Bucket: zone, Name: "shop"}

var built struct {
	sync.Once
	image   string
	harness []byte
	err     error
}

// build returns the reference image and the harness.
func build(t *testing.T) string {
	t.Helper()
	docker.Need(t)
	built.Do(func() {
		var both sync.WaitGroup
		both.Go(func() { built.image = docker.Build(t, "../reference") })
		both.Go(func() {
			path := filepath.Join(t.TempDir(), "harness")
			cmd := exec.Command("go", "build", "-ldflags=-s", "-o", path, "./harness")
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
			if out, err := cmd.CombinedOutput(); err != nil {
				built.err = fmt.Errorf("%w\n%s", err, out)
				return
			}
			built.harness, built.err = os.ReadFile(path)
		})
		both.Wait()
	})
	if built.err != nil || built.image == "" {
		t.Fatal("the harness does not build: ", built.err)
	}
	return built.image
}

// store is the S3 of one test. The backups are encrypted if it has a passphrase.
type store struct {
	*s3.Server
	pass string
}

func newS3(t *testing.T) *store {
	t.Helper()
	docker.Need(t)
	s, err := s3.Start(zone, writeKey, readKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return &store{Server: s}
}

// clone copies the content of S3. The times of the files are then new.
func clone(t *testing.T, s *store) *store {
	t.Helper()
	c := newS3(t)
	c.pass = s.pass
	for key := range s.Objects() {
		if content, ok := s.Read(key); ok {
			c.Write(key, content)
		}
	}
	return c
}

// config is the file of the backup tool. A restore gets the key that can only
// read, so S3 itself refuses each write.
func config(s *store, place, key string) []byte {
	cipher := ""
	if s.pass != "" {
		cipher = "\nrepo1-cipher-type=aes-256-cbc\nrepo1-cipher-pass=" + s.pass
	}
	return fmt.Appendf(nil, `[global]
repo1-type=s3
repo1-path=/magic-postgres/%s/repo
repo1-s3-endpoint=host.docker.internal
repo1-storage-port=%d
repo1-s3-region=%s
repo1-s3-bucket=%s
repo1-s3-key=%s
repo1-s3-key-secret=%s
repo1-s3-uri-style=path
repo1-storage-ca-file=/etc/s3-ca.pem
repo1-bundle=y%s
repo1-retention-full=9
start-fast=y
archive-async=y
spool-path=/var/lib/postgresql/spool
process-max=2
io-timeout=2
log-level-console=off
log-level-stderr=warn
log-level-file=off

[global:restore]
job-retry-interval=1

[main]
pg1-path=%s
`, place, s.Port, s3.Region, zone, zone, key, cipher, data)
}

const configFile = "/etc/pgbackrest/pgbackrest.conf"

// server is one container with Postgres.
type server struct {
	*docker.Container
	t  *testing.T
	s3 *store
}

// archiving are the options of a database that makes backups.
var archiving = []string{"-c", "archive_mode=on", "-c", "archive_timeout=2", "-c", "archive_command=pgbackrest --stanza=main archive-push %p",
	"-c", "max_prepared_transactions=5"}

// source starts a new database that sends its change files to S3. The settings
// are names and values.
func source(t *testing.T, s *store, settings ...string) *server {
	t.Helper()
	env := map[string]string{"POSTGRES_PASSWORD": password, "POSTGRES_INITDB_ARGS": "--wal-segsize=1"}
	for i := 0; i < len(settings); i += 2 {
		env[settings[i]] = settings[i+1]
	}
	d := &server{t: t, s3: s, Container: docker.Start(t, docker.Options{Image: build(t),
		Volumes: map[string]string{docker.Volume(t): root},
		Files:   map[string][]byte{"/etc/s3-ca.pem": s.CA, configFile: config(s, "shop", writeKey)},
		Env:     env,
		// The first process also removes the ones that lost their parent.
		Entrypoint: "bash", Args: append([]string{"-c", `install -d -o postgres -g postgres /var/lib/postgresql/spool
			docker-entrypoint.sh "$@" & trap 'kill -INT $!; wait' TERM; wait`, "start", "postgres"}, archiving...)})}
	d.wait()
	d.tool("stanza-create")
	return d
}

func (d *server) tool(args ...string) string {
	d.t.Helper()
	out, err := d.Exec(append([]string{"pgbackrest", "--stanza=main"}, args...)...)
	if err != nil {
		d.t.Fatal(err)
	}
	return out
}

func (d *server) dsn() string {
	d.t.Helper()
	address, err := d.Address()
	if err != nil {
		d.t.Fatal(err)
	}
	return "postgres://postgres:" + password + "@" + address + "/postgres"
}

func (d *server) ask(sql string) (string, error) {
	address, err := d.Address()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, "postgres://postgres:"+password+"@"+address+"/postgres")
	if err != nil {
		return "", err
	}
	defer c.Close(ctx)
	results, err := c.PgConn().Exec(ctx, sql).ReadAll()
	if err != nil {
		return "", err
	}
	var values []string
	for _, r := range results {
		for _, row := range r.Rows {
			for _, v := range row {
				values = append(values, string(v))
			}
		}
	}
	return strings.Join(values, "|"), nil
}

func (d *server) sql(sql string) string {
	d.t.Helper()
	out, err := d.ask(sql)
	if err != nil {
		d.t.Fatalf("%.80s: %v", sql, err)
	}
	return out
}

func (d *server) wait() {
	d.t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		got, err := d.ask("select pg_is_in_recovery()")
		if err == nil && got == "f" {
			return
		}
		if time.Now().After(deadline) || d.Stopped() {
			d.t.Fatalf("the database does not start: %v", err)
		}
	}
}

// patience is how many times uploaded looks without a new file in the archive.
// It counts looks and not seconds, because one look can take long on a busy
// computer. All looks together take at least 30 seconds.
const patience = 600

// uploaded waits until all changes are in S3.
func (d *server) uploaded() {
	d.t.Helper()
	file := d.next()
	var archived, failed string
	for looks := 0; ; time.Sleep(50 * time.Millisecond) {
		// The tool uploads some files at the same time. Only Postgres knows that
		// all files before this one arrived too.
		state := strings.Split(d.sql(`select coalesce(last_archived_wal collate "C" >= '`+file+`', false), archived_count, failed_count from pg_stat_archiver`), "|")
		if state[0] == "t" && inS3(d.s3, file) {
			return
		}
		if state[2] != failed {
			// After three failures, Postgres waits a minute, or for a new file.
			if failed != "" {
				d.next()
			}
			failed = state[2]
		}
		if looks++; state[1] != archived {
			archived, looks = state[1], 0
		}
		if looks > patience {
			d.t.Fatalf("%s is not in S3\n%s", file, d.archive())
		}
	}
}

// next ends the change file, and returns its name. Without a new change, Postgres
// does not end the file. It is one statement, because archive_timeout can end the
// file between two statements. The name is then of an empty file, and an idle
// database never uploads it.
func (d *server) next() string {
	d.t.Helper()
	return d.sql("select pg_walfile_name(pg_switch_wal()) from pg_logical_emit_message(false, 'test', 'end')")
}

// archive describes the uploads of a database, for a failed test. The log of a
// restored database is not in the log of its container.
func (d *server) archive() string {
	stat, _ := d.ask("select row_to_json(a) from pg_stat_archiver a")
	more, _ := d.ExecRoot("bash", "-c", `ls `+data+`/pg_wal/archive_status; find /var/lib/postgresql/spool -type f; tail -n 50 /serve.log; ps -eo pid,stat,etimes,args`)
	return stat + "\n" + more
}

func inS3(s *store, file string) bool {
	_, ok := change(s, file)
	return ok
}

// change finds the object of a change file.
func change(s *store, file string) (key string, ok bool) {
	for key := range s.Objects() {
		if strings.Contains(key, "/"+file+"-") {
			return key, true
		}
	}
	return "", false
}

// report has the same fields as the one of the harness.
type report struct {
	Error, Reason, Cause string
	Result               restore.Result
	Evidence             restore.Evidence
	Files                []string
	Data                 bool
	Left                 string
	Seconds              float64
	// Log is the log of Postgres and of the tool.
	Log string
}

type setup struct {
	Own, Source             restore.Place
	OwnConfig, SourceConfig string
	Request                 restore.Request
	Patience, Pause         time.Duration
	Change                  struct {
		Timeline uint32
		Damaged  bool
	}
}

// target is a computer with an empty volume.
func target(t *testing.T, s *store, key string) *server {
	t.Helper()
	image := build(t)
	return &server{t: t, s3: s, Container: docker.Start(t, docker.Options{Image: image,
		Volumes: map[string]string{docker.Volume(t): root},
		Files: map[string][]byte{"/etc/s3-ca.pem": s.CA, configFile: config(s, "shop", key), "/harness": built.harness,
			"/etc/copy.conf": config(s, "copy", key)},
		Entrypoint: "bash", Args: []string{"-c", `chmod +x /harness; install -d -o postgres -g postgres /var/lib/postgresql/spool
			trap 'exit' TERM; touch /ready; while :; do sleep 1 & wait $!; done`}})}
}

// begin starts a restore, and returns its result later.
func (d *server) begin(o setup) func() report {
	d.t.Helper()
	if o.Own == (restore.Place{}) {
		o.Own, o.OwnConfig = shop, configFile
	}
	content, _ := json.Marshal(o)
	done := make(chan report, 1)
	go func() {
		var r report
		out, err := d.ExecRoot("bash", "-c", `until [ -e /ready ]; do sleep .05; done; printf %s "$1" > /setup.json; /harness /setup.json 2> /harness.log`, "x", string(content))
		_, line, ok := strings.Cut(out, "REPORT ")
		if !ok || json.Unmarshal([]byte(line), &r) != nil {
			r.Error = fmt.Sprintf("no report: %v %s", err, out)
		}
		r.Log, _ = d.ExecRoot("cat", "/harness.log")
		done <- r
	}()
	return func() report { return <-done }
}

func (d *server) restore(o setup) report {
	d.t.Helper()
	return d.begin(o)()
}

// serve starts Postgres on the restored database.
func (d *server) serve(options ...string) {
	d.t.Helper()
	if out, err := d.ExecRoot(append([]string{"bash", "-c", `echo "host all all all scram-sha-256" > /hba; echo "local all all trust" >> /hba; chmod 644 /hba
		install -d -o postgres -g postgres /run/postgresql
		setsid gosu postgres postgres -D ` + data + ` -c listen_addresses='*' -c hba_file=/hba "$@" > /serve.log 2>&1 &`, "x"}, options...)...); err != nil {
		d.t.Fatal(err, out)
	}
	d.wait()
}

// good fails the test if the restore did not end well.
func good(t *testing.T, r report) {
	t.Helper()
	if r.Error != "" || !r.Data || r.Left != "" {
		t.Fatalf("%s (%s)\nprocesses: %s\n%s", r.Error, r.Cause, r.Left, r.Log)
	}
}

// refused fails the test if there is a database, or a different reason.
func refused(t *testing.T, r report, reason restore.Reason) {
	t.Helper()
	if r.Reason != string(reason) || r.Data || r.Left != "" {
		t.Fatalf("%q: %s (%s), want %q. There is a database: %v. Processes: %s\n%s", r.Reason, r.Error, r.Cause, reason, r.Data, r.Left, r.Log)
	}
}
