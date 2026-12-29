// Package manualrestore tests the files of the manual recovery drill with the
// image of the project and the local S3 stand-in. It is no evidence for Bunny
// Storage or Magic Containers.
package manualrestore

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const (
	host       = "de-s3.storage.bunnycdn.com"
	zone       = "drill-zone"
	writeKey   = "write #secret=key"
	readKey    = "read #secret=key"
	passphrase = "drill #pass=phrase"
	password   = "drill-password"
	place      = "magic-postgres/drill/repo/"
	caFile     = "/etc/s3-ca.pem"
	root       = "/var/lib/postgresql"
)

func zoneOf(t *testing.T, objects map[string][]byte) *s3.Server {
	t.Helper()
	s, err := s3.Start(zone, writeKey, readKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	for key, content := range objects {
		s.Write(key, content)
	}
	return s
}

func content(s *s3.Server) map[string][]byte {
	all := map[string][]byte{}
	for key := range s.Objects() {
		all[key], _ = s.Read(key)
	}
	return all
}

func file(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func until(t *testing.T, limit time.Duration, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); !done(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s after %v", what, limit)
		}
	}
}

// ok fails the test if a command failed: ok(t)(c.Exec("true")).
func ok(t *testing.T) func(out string, err error) string {
	return func(out string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
}

// makeSource follows the guide on the source, and stops it. More can add changes
// before the stop. It returns the manifest and the content of the zone.
func makeSource(t *testing.T, image string, settings map[string]string, more ...func(*docker.Container)) (manifest string, objects map[string][]byte) {
	t.Helper()
	s := zoneOf(t, nil)
	env := map[string]string{"POSTGRES_USER": "postgres", "POSTGRES_DB": "postgres", "POSTGRES_PASSWORD": password,
		"BACKUPS": "on", "BACKUP_NAME": "drill", "BACKUP_PASSPHRASE": passphrase,
		"S3_ENDPOINT": fmt.Sprintf("%s:%d", host, s.Port), "S3_BUCKET": zone, "S3_SECRET_KEY": writeKey, "SSL_CERT_FILE": caFile}
	maps.Copy(env, settings)
	c := docker.Start(t, docker.Options{Image: image, Ports: []string{}, Hosts: []string{host},
		Volumes: map[string]string{docker.Volume(t): root},
		Files:   map[string][]byte{caFile: s.CA, "/drill/seed.sql": file(t, "seed.sql"), "/drill/after-backup.sql": file(t, "after-backup.sql")},
		Env:     env})
	until(t, 2*time.Minute, "first backup", func() bool { return strings.Contains(c.Logs(), "INFO MP308") })
	sql := func(name string) (string, error) {
		return c.Exec("psql", "-X", "-U", env["POSTGRES_USER"], "-d", "postgres", "-f", "/drill/"+name)
	}
	ok(t)(sql("seed.sql"))
	if _, err := sql("seed.sql"); err == nil {
		t.Error("seed.sql works two times")
	}
	// The backup has these values. The image and the drill do not use them.
	ok(t)(c.Exec("psql", "-X", "-U", env["POSTGRES_USER"], "-d", "postgres", "-c", "alter system set max_logical_replication_workers = 8", "-c", "alter system set listen_addresses = '*'"))
	ok(t)(c.ExecRoot("magic-postgres", "backup", "now"))
	until(t, time.Minute, "requested backup", func() bool {
		out, _ := c.ExecRoot("magic-postgres", "status")
		return strings.Contains(out, "done at ")
	})
	manifest = ok(t)(sql("after-backup.sql")) + "\n"
	if _, err := sql("after-backup.sql"); err == nil {
		t.Error("after-backup.sql works two times")
	}
	for _, change := range more {
		change(c)
	}
	c.Stop()
	if code := c.Wait(time.Second); code != 0 {
		t.Fatalf("the source ends with %d", code)
	}
	return manifest, content(s)
}

// field reads one value of a manifest, or of the evidence.
func field(text, name string) string {
	for line := range strings.Lines(text) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), name+"="); ok {
			return value
		}
	}
	return ""
}

func change(t *testing.T, manifest, name, value string) string {
	t.Helper()
	old := name + "=" + field(manifest, name) + "\n"
	if !strings.Contains(manifest, old) {
		t.Fatalf("no %s in the manifest", name)
	}
	return strings.Replace(manifest, old, name+"="+value+"\n", 1)
}

// expected calculates the rows and their sum without the source.
func expected(run string, late bool) (rows int, sum string) {
	type part struct {
		phase    string
		from, to int
	}
	parts := []part{{"seed", 1, 1000}, {"wal", 1, 500}}
	if late {
		parts = []part{{"late", 1, 250}, {"seed", 11, 1000}, {"wal", 1, 500}}
	}
	var lines []string
	for _, p := range parts {
		for n := p.from; n <= p.to; n++ {
			body := md5.Sum(fmt.Appendf(nil, "%s:%s:%d", run, p.phase, n))
			lines = append(lines, fmt.Sprintf("%s:%d:%s", p.phase, n, strings.Repeat(hex.EncodeToString(body[:]), 4)))
		}
	}
	all := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return len(lines), hex.EncodeToString(all[:])
}

// destination is one container of the image, with its own empty database.
type destination struct {
	*docker.Container
	t *testing.T
}

func newDestination(t *testing.T, image string, ca []byte, env map[string]string) *destination {
	t.Helper()
	all := map[string]string{"POSTGRES_PASSWORD": password, "BACKUPS": "off", "SSL_CERT_FILE": caFile}
	maps.Copy(all, env)
	d := &destination{t: t, Container: docker.Start(t, docker.Options{Image: image, Ports: []string{}, Hosts: []string{host},
		Volumes: map[string]string{docker.Volume(t): root}, Env: all,
		Files: map[string][]byte{caFile: ca, "/drill/recover.sh": file(t, "recover.sh")}})}
	d.ready(1)
	d.Put("/drill/key", readKey, "root")
	d.Put("/drill/passphrase", passphrase, "root")
	return d
}

func (d *destination) ready(times int) {
	d.t.Helper()
	until(d.t, time.Minute, "destination", func() bool { return strings.Count(d.Logs(), "INFO MP201") >= times })
}

// attempt is one run of recover.sh.
type attempt struct {
	mode, folder, manifest string
	s3                     *s3.Server
	// env replaces settings. An empty value removes one.
	env map[string]string
}

func (d *destination) recover(a attempt) (string, error) {
	d.t.Helper()
	path := "/drill/manifest-" + strings.ReplaceAll(a.folder, "/", "-")
	d.Put(path, a.manifest, "root")
	env := map[string]string{"DRILL_SOURCE_STOPPED": "yes", "DRILL_S3_ENDPOINT": fmt.Sprintf("%s:%d", host, a.s3.Port), "DRILL_S3_BUCKET": zone,
		"DRILL_BACKUP_NAME": "drill", "DRILL_S3_READ_KEY_FILE": "/drill/key", "DRILL_PASSPHRASE_FILE": "/drill/passphrase",
		"DRILL_DIR": a.folder, "DRILL_PATIENCE": "2", "DRILL_LIMIT": "120", "SSL_CERT_FILE": caFile}
	// The certificate of each stand-in is different.
	ca := "/drill/ca-" + strings.ReplaceAll(a.folder, "/", "-")
	d.Put(ca, string(a.s3.CA), "postgres")
	ok(d.t)(d.ExecRoot("chmod", "755", "/drill"))
	env["SSL_CERT_FILE"] = ca
	maps.Copy(env, a.env)
	args := []string{"env"}
	for name, value := range env {
		if value != "" {
			args = append(args, name+"="+value)
		}
	}
	return d.ExecRoot(append(args, "bash", "/drill/recover.sh", a.mode, path)...)
}

// processes lists the ones of a drill, without this command.
const processes = `ps -eo args | grep -E 'recover\.sh|/run/drill-|pgbackrest' | grep -vE '^(bash -c|grep) '; true`

// nothing fails if a secret, a process, or a file with the key stayed.
func (d *destination) nothing(outputs ...string) {
	d.t.Helper()
	left := ok(d.t)(d.ExecRoot("bash", "-c", `ls -d /run/drill-* 2>/dev/null; `+processes))
	if left != "" {
		d.t.Errorf("this stayed: %s", left)
	}
	for _, secret := range []string{readKey, writeKey, passphrase} {
		for _, out := range append(outputs, d.Logs()) {
			if strings.Contains(out, secret) {
				d.t.Error("a secret is in the output")
			}
		}
		// The volume has the data, the logs, and the evidence.
		if out, _ := d.ExecRoot("grep", "-rlF", "-e", secret, root); out != "" {
			d.t.Errorf("a secret is in %s", out)
		}
	}
}

func TestRecovery(t *testing.T) {
	docker.Need(t)
	image := docker.Build(t, "../..")
	manifest, objects := makeSource(t, image, nil)
	run, target := field(manifest, "run"), field(manifest, "target")
	for _, secret := range []string{writeKey, passphrase, password} {
		if strings.Contains(manifest, secret) {
			t.Fatal("a secret is in the manifest")
		}
	}

	t.Run("complete", func(t *testing.T) {
		s := zoneOf(t, objects)
		before := s.Objects()
		d := newDestination(t, image, s.CA, nil)
		// Kubernetes can set this bit on a volume, and new folders inherit it.
		ok(t)(d.ExecRoot("chmod", "g+s", root))
		var outputs []string
		for mode, late := range map[string]bool{"pitr": false, "latest": true} {
			begin := time.Now()
			out, err := d.recover(attempt{mode: mode, folder: root + "/drill", manifest: manifest, s3: s})
			if err != nil {
				more, _ := d.ExecRoot("bash", "-c", "cat "+root+"/drill/"+mode+".partial/*.log")
				t.Fatalf("%s: %v\n%s", mode, err, more)
			}
			t.Logf("%s in %v:\n%s", mode, time.Since(begin), out)
			outputs = append(outputs, out)
			rows, sum := expected(run, late)
			want := map[string]string{"result": "pass", "class": "local-stand-in", "automatic_failover": "not-tested", "mode": mode, "run": run,
				"system_id": field(manifest, "system_id"), "rows": fmt.Sprint(rows), "rows_sha256": sum, "timeline": "00000002",
				"rows_seed_wal_late": map[bool]string{false: "1000 500 0", true: "990 500 250"}[late]}
			for name, value := range want {
				if got := field(out, name); got != value {
					t.Errorf("%s: %s is %q, want %q", mode, name, got, value)
				}
			}
			if !late && field(out, "stopped_before") <= target {
				t.Error("the restore did not stop at the moment")
			}
			if field(out, "first_file_after_backup") <= field(out, "backup_last_file") {
				t.Error("the change files are not after the backup")
			}
			if _, err := d.recover(attempt{mode: mode, folder: root + "/drill", manifest: manifest, s3: s}); err == nil || !strings.Contains(err.Error(), "has a staging folder already") {
				t.Errorf("a second %s: %v", mode, err)
			}
		}
		if got := ok(t)(d.ExecRoot("ls", root+"/drill")); got != "latest\npitr" {
			t.Errorf("the folders are %q", got)
		}
		if got := d.look(root + "/drill"); got != "directory 999 999 700" {
			t.Errorf("DRILL_DIR is %q", got)
		}
		if !maps.Equal(before, s.Objects()) {
			t.Error("the zone changed")
		}
		d.nothing(outputs...)

		// The database of the destination is not a part of the drill.
		if got := ok(t)(d.Exec("psql", "-U", "postgres", "-Atc", "select to_regclass('drill.rows') is null")); got != "t" {
			t.Error("the drill changed the database of the destination")
		}
		d.Stop()
		d.Restart()
		d.ready(2)
	})

	t.Run("environment", func(t *testing.T) {
		// On the platform, a secret of the app is in the environment.
		s := zoneOf(t, objects)
		d := newDestination(t, image, s.CA, map[string]string{"DRILL_S3_READ_KEY": readKey, "DRILL_PASSPHRASE": passphrase})
		out, err := d.recover(attempt{mode: "latest", folder: root + "/drill", manifest: manifest, s3: s,
			env: map[string]string{"DRILL_S3_READ_KEY_FILE": "", "DRILL_PASSPHRASE_FILE": ""}})
		if err != nil || field(out, "result") != "pass" {
			t.Fatal(out, err)
		}
		d.nothing(out)
	})

	t.Run("interrupted", func(t *testing.T) {
		s := zoneOf(t, objects)
		s.SetFaults(s3.Fault{Delay: time.Hour, Match: func(r *http.Request) bool { return strings.Contains(r.URL.Path, field(manifest, "wal_file")) }})
		d := newDestination(t, image, s.CA, nil)
		ended := make(chan error, 1)
		go func() {
			_, err := d.recover(attempt{mode: "latest", folder: root + "/drill", manifest: manifest, s3: s})
			ended <- err
		}()
		// Postgres waits for a change file.
		until(t, time.Minute, "replay", func() bool { return s.Affected() > 0 })
		seen := ok(t)(d.ExecRoot("bash", "-c", processes))
		if !strings.Contains(seen, "archive-get") || !strings.Contains(seen, "recover.sh") {
			t.Errorf("the processes are:\n%s", seen)
		}
		all := ok(t)(d.ExecRoot("bash", "-c", `cat /proc/[0-9]*/cmdline /proc/[0-9]*/environ 2>/dev/null | tr '\0' ' '; true`))
		if strings.Contains(all, readKey) || strings.Contains(all, passphrase) {
			t.Error("a secret is in a command or in an environment")
		}
		if ports := ok(t)(d.ExecRoot("bash", "-c", `cat /proc/net/tcp /proc/net/tcp6 | awk '$4 == "0A"' | wc -l`)); ports != "2" {
			t.Errorf("%s open ports, and the database of the destination has 2", ports)
		}
		ok(t)(d.ExecRoot("pkill", "-TERM", "-f", "^bash /drill/recover.sh"))
		select {
		case err := <-ended:
			if err == nil {
				t.Error("an interrupted recovery is accepted")
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the recovery does not stop")
		}
		if got := ok(t)(d.ExecRoot("ls", root+"/drill")); got != "latest.partial" {
			t.Errorf("the folders are %q", got)
		}
		d.nothing()
	})

	t.Run("refused", func(t *testing.T) {
		d := newDestination(t, image, nil, nil)
		d.Put("/drill/write-key", writeKey, "root")
		d.Put("/drill/wrong-key", "wrong", "root")
		d.Put("/drill/foreign-key", readKey, "postgres")
		d.Put("/drill/open-key", readKey, "root")
		ok(t)(d.ExecRoot("chmod", "644", "/drill/open-key"))
		walFile, endFile := field(manifest, "wal_file"), field(manifest, "end_file")
		in := func(name string) func(string) bool {
			return func(key string) bool {
				return strings.Contains(key, "/archive/main/") && strings.Contains(key, "/"+name+"-")
			}
		}
		without := func(name string) map[string][]byte {
			less := maps.Clone(objects)
			maps.DeleteFunc(less, func(key string, _ []byte) bool { return in(name)(key) })
			if len(less) != len(objects)-1 {
				t.Fatalf("%s is not one time in the zone", name)
			}
			return less
		}
		badFile := maps.Clone(objects)
		for key, data := range objects {
			if in(walFile)(key) {
				badFile[key] = slices.Concat(data[:len(data)/2], []byte("damage"), data[len(data)/2:])
			}
		}
		// All known rows are there, but S3 has a later file that nobody can read.
		hole := maps.Clone(objects)
		for key, data := range objects {
			if in(endFile)(key) {
				hole[strings.Replace(key, endFile+"-", endFile[:16]+"000000FE-", 1)] = data
			}
		}
		if len(hole) != len(objects)+1 {
			t.Fatal("no later file")
		}
		outage := []s3.Fault{{Status: 503, Every: 1, Match: func(r *http.Request) bool { return in(walFile)(r.URL.Path) }}}

		for i, c := range []struct {
			name, reason string
			mode         string
			env          map[string]string
			manifest     string
			objects      map[string][]byte
			faults       []s3.Fault
			writes       bool
		}{
			{name: "the source still runs", reason: "stop the source first", env: map[string]string{"DRILL_SOURCE_STOPPED": ""}},
			{name: "backups on", reason: "must have BACKUPS=off", env: map[string]string{"BACKUPS": "on"}},
			{name: "key of the image", reason: "must not have S3_SECRET_KEY", env: map[string]string{"S3_SECRET_KEY": "x"}},
			{name: "key that can write", reason: "the key can write", env: map[string]string{"DRILL_S3_READ_KEY_FILE": "/drill/write-key"}},
			{name: "wrong key", reason: "not readable", env: map[string]string{"DRILL_S3_READ_KEY_FILE": "/drill/wrong-key"}},
			{name: "open key file", reason: "mode 600", env: map[string]string{"DRILL_S3_READ_KEY_FILE": "/drill/open-key"}},
			{name: "foreign key file", reason: "mode 600", env: map[string]string{"DRILL_S3_READ_KEY_FILE": "/drill/foreign-key"}},
			{name: "wrong passphrase", reason: "not readable", env: map[string]string{"DRILL_PASSPHRASE_FILE": "/drill/wrong-key"}},
			{name: "other database", reason: "different database", manifest: change(t, manifest, "system_id", "123")},
			{name: "no backup in between", reason: "no good backup", manifest: change(t, manifest, "wal_lsn", nextLSN(field(manifest, "seed_lsn")))},
			{name: "cut manifest", reason: "no complete", manifest: strings.TrimSuffix(manifest, "complete=yes\n")},
			{name: "other rows", reason: "not the expected ones", manifest: change(t, manifest, "latest_sum", strings.Repeat("0", 64))},
			{name: "other run", reason: "different run", manifest: change(t, manifest, "run", strings.Repeat("0", 36))},
			{name: "no last file", reason: "the last change file is not in S3", objects: without(endFile)},
			{name: "gap", reason: "not the expected ones|different moment", objects: without(walFile)},
			{name: "gap before a moment", reason: "Postgres ended before the end", mode: "pitr", objects: without(walFile)},
			{name: "damaged file", reason: "Postgres ended before the end|not the expected ones|different moment", objects: badFile},
			{name: "outage", reason: "Postgres ended before the end", faults: outage},
			{name: "hole after the known rows", reason: "did not get to the last change file", objects: hole},
			{name: "source writes", reason: "the backups changed during the recovery", mode: "pitr", writes: true},
		} {
			t.Run(c.name, func(t *testing.T) {
				if c.objects == nil {
					c.objects = objects
				}
				if c.manifest == "" {
					c.manifest = manifest
				}
				if c.mode == "" {
					c.mode = "latest"
				}
				s := zoneOf(t, c.objects)
				s.SetFaults(c.faults...)
				folder := fmt.Sprintf("%s/drill-%d", root, i)
				if c.writes {
					// The replay reads this file after the first list of all files.
					go func() {
						for {
							if out, err := d.ExecRoot("test", "-s", folder+"/pitr.partial/postgres.log"); err == nil {
								s.Write(place+"archive/main/19-1/late", []byte(out))
								return
							}
							if t.Context().Err() != nil {
								return
							}
						}
					}()
				}
				out, err := d.recover(attempt{mode: c.mode, folder: folder, manifest: c.manifest, s3: s, env: c.env})
				if err == nil {
					t.Fatalf("accepted:\n%s", out)
				}
				text := err.Error()
				known := slices.ContainsFunc(strings.Split(c.reason, "|"), func(r string) bool { return strings.Contains(text, r) })
				if !known || strings.Contains(text, "result=pass") {
					more, _ := d.ExecRoot("bash", "-c", "cat "+folder+"/*.partial/*.log")
					t.Errorf("%s\n%s", text, more)
				}
				if strings.Contains(text, readKey) || strings.Contains(text, writeKey) || strings.Contains(text, passphrase) {
					t.Error("a secret is in the output")
				}
				if _, err := d.ExecRoot("test", "!", "-e", folder+"/"+c.mode); err != nil {
					t.Error("a refused recovery has the final folder")
				}
			})
		}
		d.nothing()
	})
}

// look shows the type, the owner, and the mode of a path, and does not follow a link.
func (d *destination) look(path string) string {
	d.t.Helper()
	return ok(d.t)(d.ExecRoot("stat", "-c", "%F %u %g %a", path))
}

// TestStagingFolder needs no backup: the zone is empty, so a good folder leads to the
// next reason.
func TestStagingFolder(t *testing.T) {
	docker.Need(t)
	image := docker.Build(t, "../..")
	s := zoneOf(t, nil)
	d := newDestination(t, image, s.CA, nil)
	lsn, wal, sum := "0/%d000000", "00000001000000000000000%d", strings.Repeat("0", 64)
	manifest := fmt.Sprintf("format=1\nsystem_id=1\nmajor=19\nrun=%s\nseed_lsn="+lsn+"\nwal_lsn="+lsn+"\nwal_file="+wal+"\nend_lsn="+lsn+"\nend_file="+wal+
		"\ntarget=2026-01-01 00:00:00.000000+00\npitr_rows=1\npitr_sum=%s\nlatest_rows=1\nlatest_sum=%s\ncomplete=yes\n",
		strings.Repeat("0", 36), 1, 2, 2, 3, 3, sum, sum)
	reason := func(t *testing.T, folder string, path ...string) string {
		t.Helper()
		env := map[string]string{}
		if path != nil {
			env["PATH"] = strings.Join(path, ":")
		}
		out, err := d.recover(attempt{mode: "pitr", folder: folder, manifest: manifest, s3: s, env: env})
		if err == nil {
			t.Fatalf("accepted:\n%s", out)
		}
		if strings.Contains(err.Error(), folder) {
			t.Errorf("the path is in the output: %v", err)
		}
		got := field(err.Error(), "reason")
		// The host driver saves only a reason of this form.
		if !regexp.MustCompile(`^[A-Za-z0-9 .,'_=-]{1,200}$`).MatchString(got) {
			t.Errorf("the host driver drops this reason: %q", err)
		}
		return got
	}
	const (
		good     = "directory 999 999 700"
		accepted = "the backups are not readable"
		rule     = "DRILL_DIR must be a folder of postgres with mode 700, "
	)

	for name, parent := range map[string]string{
		"plain parent":             "install -d -m 755",
		"setgid parent":            "install -d -g postgres -m 2775",
		"setgid parent, group 0":   "install -d -m 2777",
		"sticky parent":            "install -d -m 1777",
		"parent that is not there": "true",
	} {
		t.Run(name, func(t *testing.T) {
			above := root + "/new-" + strings.NewReplacer(" ", "-", ",", "").Replace(name)
			ok(t)(d.ExecRoot("bash", "-c", parent+` "$1"`, "bash", above))
			folder := above + "/drill"
			if got := reason(t, folder); got != accepted {
				t.Fatalf("the reason is %q", got)
			}
			for _, path := range []string{"", "/pitr.partial", "/pitr.partial/data"} {
				if got := d.look(folder + path); got != good {
					t.Errorf("%q is %q", path, got)
				}
			}
			ok(t)(d.Exec("test", "-w", folder+"/pitr.partial/data"))
		})
	}

	// The script refuses each of these, and does not repair it.
	for name, c := range map[string]struct{ script, seen string }{
		"open mode":     {`install -d -o postgres -g postgres -m 755 "$1"`, "type=directory uid=999 gid=999 mode=755"},
		"setgid mode":   {`install -d -o postgres -g postgres -m 2700 "$1"`, "type=directory uid=999 gid=999 mode=2700"},
		"owner root":    {`install -d -g postgres -m 700 "$1"`, "type=directory uid=0 gid=999 mode=700"},
		"group root":    {`install -d -o postgres -g root -m 700 "$1"`, "type=directory uid=999 gid=0 mode=700"},
		"symlink":       {`install -d -o postgres -g postgres -m 700 "$1.real"; ln -s "$1.real" "$1"; chown -h postgres:postgres "$1"`, "type=symlink uid=999 gid=999 mode=777"},
		"dangling link": {`ln -s "$1.none" "$1"`, "type=symlink uid=0 gid=0 mode=777"},
		"file":          {`install -o postgres -g postgres -m 700 /dev/null "$1"`, "type=other uid=999 gid=999 mode=700"},
	} {
		t.Run(name, func(t *testing.T) {
			folder := root + "/old-" + strings.ReplaceAll(name, " ", "-")
			ok(t)(d.ExecRoot("bash", "-c", c.script, "bash", folder))
			before := d.look(folder)
			if got, want := reason(t, folder), rule+c.seen+" new=no postgres=999.999"; got != want {
				t.Errorf("the reason is %q, want %q", got, want)
			}
			if after := d.look(folder); after != before {
				t.Errorf("%q is now %q", before, after)
			}
			if left := ok(t)(d.ExecRoot("bash", "-c", `ls -A "$1" "$1.real" 2>/dev/null | grep pitr; ls -d "$1.none" 2>/dev/null; true`, "bash", folder)); left != "" {
				t.Errorf("this is new: %s", left)
			}
		})
	}

	// A volume that refuses chown gives the real numbers.
	t.Run("refused chown", func(t *testing.T) {
		ok(t)(d.ExecRoot("bash", "-c", `mkdir /fake; printf '#!/bin/sh\nexit 1\n' >/fake/chown; chmod 755 /fake/chown`))
		path := strings.TrimSpace(ok(t)(d.ExecRoot("printenv", "PATH")))
		if got, want := reason(t, root+"/kept", "/fake", path), rule+"type=directory uid=0 gid=0 mode=700 new=yes postgres=999.999"; got != want {
			t.Errorf("the reason is %q, want %q", got, want)
		}
	})

	// The first name of the number 999 is a different one. This is the last test,
	// because it changes the users of the container.
	t.Run("second name", func(t *testing.T) {
		folder := root + "/alias"
		ok(t)(d.ExecRoot("bash", "-c", `sed -i '1i alias:x:999:999::/:/bin/sh' /etc/passwd; install -d -o postgres -g postgres -m 700 "$1"; [[ $(stat -c %U "$1") == alias ]]`, "bash", folder))
		if got := reason(t, folder); got != accepted {
			t.Errorf("the reason is %q", got)
		}
	})
	d.nothing()
}

// nextLSN returns the position directly after another one.
func nextLSN(lsn string) string {
	var high, low uint32
	fmt.Sscanf(lsn, "%X/%X", &high, &low)
	return fmt.Sprintf("%X/%X", high, low+8)
}
