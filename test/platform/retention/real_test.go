package retention

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const (
	keepDays = 6
	host     = "de-s3.storage.bunnycdn.com"
	data     = "/var/lib/postgresql/19/docker"
	caFile   = "/etc/s3-ca.pem"
	clock    = "/clock/now"
	rows     = "select string_agg(day::text, ' ' order by day) from days"
	// begin makes the folders, and keeps the container.
	begin = `install -d -o postgres -g postgres -m 700 /clock /run/magic-postgres /var/lib/postgresql/19 ` + data + `.backup ` + data + `.backup/spool
		chmod 755 /inside; touch /ready; exec sleep infinity`
)

// offsets are the days of the backups. Each backup that is needed must have a next one
// after 3 days at most.
var offsets = []int{-26, -22, -18, -14, -10, -8, -6, -4, -2, 0}

// authority is one certificate for all stand-ins of a test. It is old enough for the
// clock of the fixture.
type authority struct {
	cert tls.Certificate
	pem  []byte
}

func newAuthority(t *testing.T) authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "retention stand-in"},
		NotBefore: time.Now().AddDate(0, -2, 0), NotAfter: time.Now().Add(day),
		DNSNames: []string{host}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return authority{tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// serve opens a port that containers can reach.
func (a authority) serve(t *testing.T, h http.Handler) (port int) {
	t.Helper()
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: h, TLSConfig: &tls.Config{Certificates: []tls.Certificate{a.cert}},
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){}, ErrorLog: log.New(io.Discard, "", 0)}
	go s.ServeTLS(l, "", "")
	t.Cleanup(func() { s.Close() })
	return l.Addr().(*net.TCPAddr).Port
}

// job is what the program inside must know.
type job struct {
	Endpoint, Zone, Key, Name, Phrase, Passphrase, SystemID string
	SegmentSize                                             int64
	Days                                                    int
}

func (j job) text(t *testing.T) string {
	t.Helper()
	text, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func program(t *testing.T) []byte {
	t.Helper()
	file := filepath.Join(t.TempDir(), "inside")
	cmd := exec.Command("go", "build", "-o", file, "./inside")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func start(t *testing.T, o docker.Options) *docker.Container {
	t.Helper()
	o.Entrypoint, o.Args, o.Hosts = "bash", []string{"-ec", begin}, []string{host}
	c := docker.Start(t, o)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if _, err := c.Exec("test", "-e", "/ready"); err == nil {
			return c
		}
		if time.Now().After(deadline) {
			t.Fatal("the container does not start")
		}
	}
}

func shell(t *testing.T, c *docker.Container, script string) string {
	t.Helper()
	out, err := c.Exec("bash", "-ec", "export PATH=$PATH:/usr/lib/postgresql/19/bin; "+script)
	if err != nil {
		t.Fatalf("%s: %v", script, err)
	}
	return out
}

func query(t *testing.T, c *docker.Container, sql string) string {
	t.Helper()
	out, err := c.Exec("psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-d", "postgres", "-c", sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return out
}

// arrived waits until S3 has all changes until now.
func arrived(t *testing.T, c *docker.Container) {
	t.Helper()
	last := query(t, c, "select pg_walfile_name(pg_current_wal_lsn())")
	query(t, c, "select pg_switch_wal()")
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		if strings.Contains(shell(t, c, "cat "+data+".backup/journal.json"), `"Last":"`+last) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the last change file does not arrive")
		}
	}
}

// makeHistory runs a database for some weeks with a wrong clock, against its own
// stand-in. The archive and the schedule are those of the product. The stopped database
// stays on the volume. "base" is the day of the oldest full backup that stays. Directly before
// each day of "lost", the volume is lost, and the image restores it with an approval.
func makeHistory(t *testing.T, a authority, image string, inside []byte, volume string, offsets []int, days, base int, passphrase string, lost ...int) (Fixture, map[string][]byte) {
	t.Helper()
	id := strings.ToLower(rand.Text()[:12])
	f := Fixture{ID: id, Name: "retention-" + id, Passphrase: passphrase, Image: image, SegmentSize: 1 << 20, Days: days}
	const zone, key = "fixture-zone", "fixture-key"
	store, err := s3.Start(zone, key, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	var restores atomic.Bool
	endpoint := fmt.Sprintf("%s:%d", host, a.serve(t, &changes{next: store, root: f.Root(), refuse: func(method, key string) bool {
		return restores.Load() && method != http.MethodDelete && strings.HasPrefix(key, backups)
	}}))

	faked := docker.BuildOn(t, image, "RUN apt-get update && apt-get install -y --no-install-recommends faketime && rm -rf /var/lib/apt/lists/* && ln -s /usr/lib/*/faketime/libfaketime.so.1 /faketime.so")
	c := start(t, docker.Options{Image: faked, Volumes: map[string]string{volume: "/var/lib/postgresql"}, Files: map[string][]byte{"/inside": inside, caFile: a.pem}, Env: map[string]string{
		"SSL_CERT_FILE": caFile, "LD_PRELOAD": "/faketime.so", "FAKETIME_TIMESTAMP_FILE": clock, "FAKETIME_NO_CACHE": "1", "FAKETIME_DONT_FAKE_MONOTONIC": "1",
	}})
	setClock := func(offset int) {
		shell(t, c, fmt.Sprintf("echo '%+dd' > %s.new; mv -f %s.new %s", offset, clock, clock, clock))
	}
	setClock(offsets[0])
	shell(t, c, "initdb -D "+data+" -A trust -U postgres --wal-segsize=1 >/dev/null")
	// The change files go into a second folder in the middle of the history. The tool then
	// deletes the first one as a whole.
	shell(t, c, "pg_resetwal -l 000000010000000000000FF8 -D "+data+" >/dev/null")
	f.SystemID = shell(t, c, "pg_controldata "+data+" | sed -n 's/^Database system identifier: *//p'")
	c.Put("/job.json", job{Endpoint: endpoint, Zone: zone, Key: key, Name: f.Name, Passphrase: f.Passphrase, SystemID: f.SystemID, SegmentSize: f.SegmentSize, Days: f.Days}.text(t), "postgres")
	shell(t, c, `/inside prepare `+data+`
		pgbackrest --config=/run/magic-postgres/backup.conf --stanza=main stanza-create --no-online
		echo "listen_addresses = ''
archive_mode = on
archive_command = '/usr/local/bin/magic-postgres archive /run/magic-postgres/pgbackrest-archive.json %p'" >> `+data+`/postgresql.conf
		pg_ctl -D `+data+` -w -l /tmp/postgres.log start >/dev/null`)
	query(t, c, "create table days (day int, at timestamptz default now())")

	insert := func(value int) { query(t, c, fmt.Sprintf("insert into days values (%d)", value)) }
	for _, offset := range offsets {
		setClock(offset)
		first := message.BackupDone.Code
		if slices.Contains(lost, offset) {
			// The program of the image has the correct clock, so it cannot make the backup of this day.
			restores.Store(true)
			loseVolume(t, c, f, endpoint, zone, key)
			restores.Store(false)
			first = message.ChangesMissing.Code
		}
		insert(offset)
		out, err := c.Exec("/inside", "step", data, (time.Duration(offset) * day).String())
		if err != nil || !strings.HasPrefix(out, first+" ") || !strings.Contains(out, message.BackupDone.Code+" ") || strings.Contains(out, message.BackupsDeleted.Code) {
			t.Fatalf("day %d: %v %s", offset, err, out)
		}
		t.Logf("day %d: %s", offset, strings.ReplaceAll(out, "\n", " | "))
	}
	// This row is only in the change files, and in no backup.
	insert(1)
	arrived(t, c)
	f.Moments = []Moment{
		{Name: "oldest", Target: query(t, c, `select to_char((at + interval '1 minute') at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') from days where day = `+strconv.Itoa(base)),
			Rows: query(t, c, "select string_agg(day::text, ' ' order by day) from days where day <= "+strconv.Itoa(base))},
		{Name: "newest", Rows: query(t, c, rows)},
	}
	shell(t, c, "pg_ctl -D "+data+" -w -m fast stop >/dev/null")
	f.Journal = []byte(shell(t, c, "cat "+data+".backup/journal.json"))

	var answer []struct {
		Backup []struct {
			Label     string                      `json:"label"`
			Archive   struct{ Start string }      `json:"archive"`
			Timestamp struct{ Start, Stop int64 } `json:"timestamp"`
		} `json:"backup"`
	}
	info := shell(t, c, "pgbackrest --config=/run/magic-postgres/backup.conf --stanza=main info --output=json")
	if err := json.Unmarshal([]byte(info), &answer, json.MatchCaseInsensitiveNames(true)); err != nil || len(answer) != 1 {
		t.Fatal(err, info)
	}
	for _, b := range answer[0].Backup {
		f.Backups = append(f.Backups, Backup{Label: b.Label, First: b.Archive.Start, Start: time.Unix(b.Timestamp.Start, 0).UTC(), Stop: time.Unix(b.Timestamp.Stop, 0).UTC()})
	}
	content := map[string][]byte{}
	for full := range store.Objects() {
		// The image writes the record of a restore beside the repository. A database on its volume does not need it.
		if strings.HasSuffix(full, "/") || len(lost) > 0 && full == strings.TrimSuffix(f.Root(), "repo/")+"restore.json" {
			continue
		}
		key, ok := strings.CutPrefix(full, f.Root())
		if !ok {
			t.Fatalf("%s is outside of the repository", full)
		}
		content[key], _ = store.Read(full)
		f.Objects = append(f.Objects, object(key, content[key]))
		if encrypted := bytes.HasPrefix(content[key], []byte("Salted__")); encrypted != (passphrase != "") {
			t.Fatalf("%s: encrypted is %v", key, encrypted)
		}
	}
	return f, content
}

// loseVolume deletes the database with its record of the change files. Then the normal program of the
// image refuses, gives the approval, and restores the newest moment. The database runs again after it.
func loseVolume(t *testing.T, c *docker.Container, f Fixture, endpoint, zone, key string) {
	t.Helper()
	arrived(t, c)
	before := query(t, c, rows)
	shell(t, c, "pg_ctl -D "+data+" -w -m immediate stop >/dev/null")
	// program starts the image until the database is ready, or until the image refuses.
	program := func(more, end string) string {
		t.Helper()
		out, err := c.ExecRoot("bash", "-c", fmt.Sprintf(`cd /; : >/tmp/program.log; chmod 644 /tmp/program.log
			BUNNYNET_MC_APPID=fixture BACKUP_NAME='%s' BACKUP_PASSPHRASE='%s' S3_ENDPOINT='%s' S3_BUCKET='%s' S3_SECRET_KEY='%s' %s magic-postgres postgres >/tmp/program.log 2>&1 & p=$!
			for i in $(seq 600); do kill -0 $p 2>/dev/null && ! grep -q ' %s: ' /tmp/program.log || break; sleep 0.2; done
			kill -TERM $p 2>/dev/null; wait $p; cat /tmp/program.log`, f.Name, f.Passphrase, endpoint, zone, key, more, message.Ready.Code))
		if err != nil || !strings.Contains(out, " "+end+": ") {
			t.Fatalf("the start after the loss does not say %s: %v %s", end, err, out)
		}
		return out
	}
	root := func(script string) {
		t.Helper()
		if out, err := c.ExecRoot("bash", "-ec", script); err != nil {
			t.Fatal(err, out)
		}
	}
	// The program makes its own folder in /run, as in a new container.
	root("rm -rf " + data + " " + data + ".backup /run/magic-postgres")
	out := program("", message.ApprovalNeeded.Code)
	approval := approved.FindString(out)
	if approval == "" {
		t.Fatal("the refusal has no approval: ", out)
	}
	if out := program(approval, message.Ready.Code); !strings.Contains(out, " "+message.Restored.Code+": ") {
		t.Fatalf("the start is not a restore: %s", out)
	}
	root("rm -rf /run/magic-postgres; install -d -o postgres -g postgres -m 700 /run/magic-postgres")
	shell(t, c, "/inside prepare "+data+"; pg_ctl -D "+data+" -w -l /tmp/postgres.log start >/dev/null")
	if after := query(t, c, rows); after != before {
		t.Fatalf("the restore has %q, want %q", after, before)
	}
}

var approved = regexp.MustCompile(`RESTORE_APPROVAL=[A-Za-z0-9_/-]+`)

// restore starts a copy of one moment in a new container, only with the backup tool
// and Postgres. Its gate permits no change.
func restore(t *testing.T, a authority, image string, f Fixture, s Selection, store http.Handler, m Moment) {
	t.Helper()
	g := &Gate{Host: host, Zone: testZone, Fixture: f, Selection: s, Upstream: store}
	target := ""
	if m.Target != "" {
		at, err := time.Parse(time.RFC3339, m.Target)
		if err != nil {
			t.Fatal(err)
		}
		target = " --type=time --target='" + at.Format("2006-01-02 15:04:05+00") + "' --target-action=promote"
	}
	o := docker.Options{Image: image, Entrypoint: "bash", Hosts: []string{host}, Files: map[string][]byte{caFile: a.pem},
		Args: []string{"-ec", `install -d -o postgres -g postgres -m 700 /var/lib/postgresql/19 ` + data + `
			gosu postgres pgbackrest --stanza=main` + target + ` restore
			exec gosu postgres postgres -D ` + data + ` -c archive_mode=off`},
		Env: map[string]string{
			"SSL_CERT_FILE": caFile, "PGBACKREST_PG1_PATH": data, "PGBACKREST_REPO1_TYPE": "s3", "PGBACKREST_LOG_LEVEL_FILE": "off",
			"PGBACKREST_REPO1_PATH": "/" + strings.TrimSuffix(f.Root(), "/"), "PGBACKREST_REPO1_S3_ENDPOINT": host,
			"PGBACKREST_REPO1_STORAGE_PORT": strconv.Itoa(a.serve(t, g)), "PGBACKREST_REPO1_S3_BUCKET": testZone, "PGBACKREST_REPO1_S3_KEY": testZone,
			"PGBACKREST_REPO1_S3_KEY_SECRET": testKey, "PGBACKREST_REPO1_S3_REGION": s3.Region, "PGBACKREST_REPO1_S3_URI_STYLE": "path",
		}}
	if f.Passphrase != "" { // The tool refuses an empty value.
		o.Env["PGBACKREST_REPO1_CIPHER_TYPE"], o.Env["PGBACKREST_REPO1_CIPHER_PASS"] = "aes-256-cbc", f.Passphrase
	}
	c := docker.Start(t, o)
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		out, err := c.Exec("psql", "-XAtq", "-d", "postgres", "-c", "select pg_is_in_recovery()")
		if err == nil && out == "f" {
			break
		}
		if c.Stopped() || time.Now().After(deadline) {
			t.Fatalf("the restore of %q does not end: %v, gate: %q", m.Name, err, g.Refused())
		}
	}
	if got := query(t, c, rows); got != m.Rows {
		t.Errorf("the %s moment has %q, want %q", m.Name, got, m.Rows)
	}
	if g.Refused() != "" {
		t.Errorf("the restore is not only a read: %s", g.Refused())
	}
	t.Logf("the %s moment has all rows: %s", m.Name, m.Rows)
}

// TestRehearsal does the complete proof on this computer: a repository from past days,
// the death of the container at two points of a deletion, the next deletion, restores
// after each of them, and an empty zone. The deletion runs with the correct clock. The
// backups are encrypted, and those of the other tests are not.
//
// RETENTION_TEST_IMAGE is an image of the project. Without it, the test builds one.
// RETENTION_FIXTURE_OUT is a new folder for the fixture, for "retention plan".
func TestRehearsal(t *testing.T) {
	docker.Need(t)
	image := os.Getenv("RETENTION_TEST_IMAGE")
	if image == "" {
		image = docker.Build(t, "../../..")
	}
	a, inside := newAuthority(t), program(t)
	f, content := makeHistory(t, a, image, inside, docker.Volume(t), offsets, keepDays, -10, testPassphrase)
	dir := os.Getenv("RETENTION_FIXTURE_OUT")
	if dir == "" {
		dir = filepath.Join(t.TempDir(), "fixture")
	}
	if err := f.Save(dir, content); err != nil {
		t.Fatal(err)
	}
	f, content, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Check(time.Now()); err != nil {
		t.Fatal(err)
	}
	s, err := f.Select(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("fixture: %d files, %d to delete, %d to keep, base %s, old %v", len(f.Objects), len(s.Delete), len(s.Keep), s.Base.Label, s.Old)

	// The tool deletes the lists of files (manifests) of one full backup and its
	// incremental one with 4 requests. Then it writes the list of backups again, and only
	// then it deletes the data.
	for _, x := range []struct {
		name string
		// dies is the request to delete that never arrives.
		dies int
		// ends tells if the next deletion removes the rest.
		ends bool
	}{
		// The list of backups still has a backup without its list of files. The product
		// then does not trust the tool, and deletes nothing until the next backup: see TestNextBackup.
		{"before the new list of backups", 3, false},
		{"after the new list of backups", 5, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			r := rehearsal{t, a, image, inside, f, s, nil, nil, docker.Volume(t)}
			r.run(content, x.dies, x.ends)
		})
	}
}

// rehearsal is one deletion in its own zone, from the upload to the empty zone.
type rehearsal struct {
	t         *testing.T
	authority authority
	image     string
	inside    []byte
	fixture   Fixture
	selection Selection
	store     *s3.Server
	zone      *Zone
	volume    string
}

// expirer starts a container with the correct clock, and without Postgres.
func (r *rehearsal) expirer(g http.Handler) *docker.Container {
	r.t.Helper()
	f := r.fixture
	c := start(r.t, docker.Options{Image: r.image, Files: map[string][]byte{"/inside": r.inside, caFile: r.authority.pem},
		Env: map[string]string{"SSL_CERT_FILE": caFile}, Volumes: map[string]string{r.volume: "/var/lib/postgresql"}})
	c.Put("/job.json", job{Endpoint: fmt.Sprintf("%s:%d", host, r.authority.serve(r.t, g)), Zone: testZone, Key: testKey, Name: f.Name,
		Phrase: f.Phrase(testZone), Passphrase: f.Passphrase, SystemID: f.SystemID, SegmentSize: f.SegmentSize, Days: f.Days}.text(r.t), "postgres")
	shell(r.t, c, "/inside prepare "+data)
	return c
}

func (r *rehearsal) gate() *Gate {
	return &Gate{Host: host, Zone: testZone, Fixture: r.fixture, Selection: r.selection, Upstream: r.store, Expire: true}
}

func (r *rehearsal) restores() {
	r.t.Helper()
	for _, m := range r.fixture.Moments {
		restore(r.t, r.authority, r.image, r.fixture, r.selection, r.store, m)
	}
}

func (r *rehearsal) run(content map[string][]byte, dies int, ends bool) {
	t, f, s := r.t, r.fixture, r.selection
	var err error
	if r.store, err = s3.Start(testZone, testKey, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.store.Close)
	r.zone, err = Local(fmt.Sprintf("127.0.0.1:%d", r.authority.serve(t, r.store)), testZone, testKey, s3.Region, r.authority.pem)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.zone.Upload(t.Context(), f, content); err != nil {
		t.Fatal(err)
	}

	// The container dies in the middle of the first deletion.
	var c *docker.Container
	kill := make(chan error, 1)
	g := r.gate()
	g.Before = func(n int, keys []string) bool {
		if n == dies {
			kill <- exec.Command("docker", "kill", c.ID).Run()
		}
		return n < dies
	}
	c = r.expirer(g)
	c.Put(data+".backup/journal.json", string(f.Journal), "postgres")
	if out, err := c.Exec("/inside", "expire", data, f.Phrase("mpg-ret-000000000000")); err == nil || !strings.Contains(out, "exact phrase") || g.Deletions() != 0 {
		t.Fatalf("a wrong phrase gives: %v %s", err, out)
	}
	out, err := c.Exec("/inside", "expire", data, f.Phrase(testZone))
	// The command can end before the kill returns.
	var killed error
	select {
	case killed = <-kill:
	case <-time.After(30 * time.Second):
		killed = errors.New("not killed")
	}
	if err == nil || g.Deletions() < dies || killed != nil || g.Refused() != "" {
		t.Fatalf("no interruption: %v, %d deletions, %v, gate %q: %s", err, g.Deletions(), killed, g.Refused(), out)
	}
	left, err := r.zone.Audit(t.Context(), f, s, false)
	if err != nil {
		t.Fatal("after the interruption: ", err)
	}
	if left == 0 || left == len(s.Delete) {
		t.Fatalf("%d of %d old files are there, so the interruption was not in the middle", left, len(s.Delete))
	}
	t.Logf("after the interruption, %d of %d old files are there", left, len(s.Delete))
	r.restores()

	// The next deletion is in a new container with the same volume.
	g = r.gate()
	out, err = r.expirer(g).Exec("/inside", "expire", data, f.Phrase(testZone))
	if err != nil || g.Refused() != "" {
		t.Fatalf("the next deletion gives: %v, gate %q: %s", err, g.Refused(), out)
	}
	t.Log("the next deletion says: ", out)
	deleted, kept := strings.Contains(out, message.BackupsDeleted.Code+" "), strings.Contains(out, message.BackupsKept.Code+" ")
	if deleted != ends || kept == ends {
		t.Fatal("this is not the known result of the product")
	}
	now, err := r.zone.Audit(t.Context(), f, s, ends)
	if err != nil {
		t.Fatal("after the next deletion: ", err)
	}
	if !ends && (now != left || g.Deletions() != 0) {
		t.Fatalf("the product refuses, but deletes: %d old files before, %d now", left, now)
	}
	r.restores()

	if err := r.zone.Remove(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	if rest := r.store.Objects(); len(rest) != 0 {
		t.Fatalf("%d files stay", len(rest))
	}
}
