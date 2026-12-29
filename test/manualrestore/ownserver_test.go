package manualrestore

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
)

// block returns one block of code from a section of docs/restore-backup-to-your-own-server.md.
func block(t *testing.T, section, language string, number int) string {
	t.Helper()
	_, text, _ := strings.Cut(string(file(t, "../../docs/restore-backup-to-your-own-server.md")), "\n## "+section+"\n")
	text, _, _ = strings.Cut(text, "\n## ")
	found := regexp.MustCompile("(?ms)^ *```"+language+"\n(.*?)^ *```").FindAllStringSubmatch(text, -1)
	if len(found) <= number {
		t.Fatalf("the guide has no block %d in %q", number, section)
	}
	return found[number][1]
}

var archiveFile = regexp.MustCompile(`/archive/main/.*/([0-9A-F]{24})-`)

// lastFile returns the last change file in the zone, and its key.
func lastFile[V any](objects map[string]V) (name, key string) {
	for k := range objects {
		if m := archiveFile.FindStringSubmatch(k); m != nil && m[1] > name {
			name, key = m[1], k
		}
	}
	return name, key
}

// TestOwnServer runs the commands of docs/restore-backup-to-your-own-server.md on a Debian that has no
// part of the image.
func TestOwnServer(t *testing.T) {
	docker.Need(t)
	folder := t.TempDir()
	for name, text := range map[string]string{
		"install.sh": block(t, "1. Install the programs", "sh", 0),
		"Dockerfile": "FROM debian:trixie-slim\nRUN apt-get update && apt-get install -y sudo\nCOPY install.sh /\nRUN bash -e /install.sh\n",
	} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	clean := docker.Build(t, folder)
	image := docker.Build(t, "../..")
	var split string
	var rollback string // The moment before a transaction that rolls back.
	manifest, objects := makeSource(t, image, nil, func(c *docker.Container) {
		rollback = ok(t)(c.Exec("psql", "-XAtq", "-U", "postgres", "-c", "select pg_sleep(1.5)", "-c", "select clock_timestamp()", "-c", "select pg_sleep(1.5)",
			"-c", "begin", "-c", "insert into drill.rows values ('gone', 1, 'x')", "-c", "rollback"))
		rollback = strings.TrimSpace(rollback)
		// A message as large as a WAL segment crosses a segment boundary.
		// Keep the segment before the end of the record for the incomplete archive.
		split = ok(t)(c.Exec("psql", "-XAt", "-U", "postgres", "-c", `
			select pg_walfile_name(pg_logical_emit_message(false, 'drill', repeat('x', size::int)) - size)
			from pg_size_bytes(current_setting('wal_segment_size')) as size`))
		// This is the last change. The stop sends it to S3, and one test damages it.
		ok(t)(c.Exec("psql", "-X", "-U", "postgres", "-c", "create table drill.last_change ()"))
	})
	partial := maps.Clone(objects)
	maps.DeleteFunc(partial, func(key string, _ []byte) bool {
		m := archiveFile.FindStringSubmatch(key)
		return m != nil && m[1] > split
	})
	if last, _ := lastFile(partial); last != split || len(partial) == len(objects) {
		t.Fatal("the archive does not split the last record")
	}
	gap, missing := maps.Clone(objects), ""
	for key := range objects {
		if strings.Contains(key, "/"+field(manifest, "wal_file")+"-") {
			missing = key
			delete(gap, key)
		}
	}
	if len(gap) != len(objects)-1 {
		t.Fatal("the change file is not one time in the zone")
	}

	const look, stopped = "6. Look for missing changes", "recovery ended before configured recovery target was reached"
	for _, c := range []struct {
		name         string
		objects      map[string][]byte
		moment, lost bool
		// next is the end of the first transaction after the moment.
		next                       string
		damaged, incomplete, plain bool
	}{
		{name: "newest", objects: objects},
		{name: "without passphrase, other administrator, higher max_connections and scheduled job", plain: true},
		{name: "incomplete record then start again at a safe time", objects: partial, incomplete: true, moment: true, next: "commit"},
		{name: "moment before a damaged last file", objects: objects, damaged: true, moment: true, next: "commit"},
		{name: "newest with a missing file", objects: gap, lost: true},
		{name: "newest with a damaged last file", objects: objects, lost: true, damaged: true},
		{name: "moment", objects: objects, moment: true, next: "commit"},
		{name: "moment before a rollback", objects: objects, moment: true, next: "abort"},
		{name: "moment with a missing file", objects: gap, moment: true, lost: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			source := manifest
			if c.plain {
				source, c.objects = jobSource(t, image)
			}
			last, _ := lastFile(c.objects)
			s := zoneOf(t, c.objects)
			before := s.Objects()
			d := docker.Start(t, docker.Options{Image: clean, Ports: []string{}, Hosts: []string{host}, Args: []string{"sleep", "infinity"},
				Files: map[string][]byte{"/usr/local/share/ca-certificates/s3.crt": s.CA}})
			values := []string{"BACKUP_ID", "drill", "S3_ENDPOINT", fmt.Sprintf("%s:%d", host, s.Port), "S3_REGION", "de", "STORAGE_ZONE", zone,
				"READ_ONLY_PASSWORD", readKey, "BACKUP_PASSPHRASE", passphrase, "LAST_FILE", last, "TIME", map[bool]string{true: rollback, false: field(source, "target")}[c.next == "abort"]}
			settings := block(t, "2. Write the settings of the backup", "ini", 0)
			if c.plain {
				settings = regexp.MustCompile(`(?m)^repo1-cipher-.*\n`).ReplaceAllString(settings, "")
				values = append(values, "ADMIN", "keeper", "POSTGRES_DB", "postgres",
					"psql --cluster 19/restored -d", "psql --cluster 19/restored -U keeper -d",
					"psql --cluster 19/restored", "psql --cluster 19/restored -U keeper -d postgres")
			}
			sh := func(script string) (string, error) {
				return d.ExecRoot("bash", "-ec", strings.NewReplacer(values...).Replace(script))
			}
			sql := func(query string) string {
				return ok(t)(sh(`sudo -u postgres psql --cluster 19/restored -XAtc "` + query + `"`))
			}
			// A different database on the same server must stay.
			ok(t)(sh("update-ca-certificates; pg_createcluster 19 main --start; sudo -u postgres createdb --cluster 19/main other"))

			create, _, _ := strings.Cut(block(t, "2. Write the settings of the backup", "sh", 0), "sudo nano")
			ok(t)(sh(create + "cat > /etc/pgbackrest/restored.conf <<'END'\n" + settings + "END\n"))
			info := ok(t)(sh(block(t, "3. Select the backup", "sh", 0)))
			if !strings.Contains(info, "status: ok") || !strings.Contains(info, "/"+last+"\n") {
				t.Fatalf("the backups are not the expected ones:\n%s", info)
			}
			names := regexp.MustCompile(`(?:full|diff|incr) backup: (\S+)`).FindAllStringSubmatch(info, -1)
			values = append([]string{"--set=BACKUP", "--set=" + names[len(names)-1][1]}, values...)

			restore := block(t, "4. Copy the backup", "sh", 0)
			if c.moment && !c.incomplete {
				restore = block(t, "Restore to a specific time", "sh", 0)
			}
			ok(t)(sh(restore))
			if _, err := sh(restore); err == nil {
				t.Error("a second restore replaces the files")
			}
			if c.damaged {
				// The archive has a correct checksum, but Postgres cannot read one record.
				tool := "sudo -u postgres pgbackrest --config=/tmp/damage.conf --stanza=main "
				ok(t)(sh("sed 's/^repo1-s3-key-secret=.*/repo1-s3-key-secret=" + writeKey + "/' /etc/pgbackrest/restored.conf > /tmp/damage.conf; chown postgres /tmp/damage.conf; " +
					"cd /var/lib/postgresql/19/restored; " + tool + "archive-get LAST_FILE /tmp/LAST_FILE; cp /tmp/LAST_FILE /tmp/good; " +
					"perl -0777 -pi -e 's/last_change/lost_change/' /tmp/LAST_FILE; ! cmp -s /tmp/good /tmp/LAST_FILE; chown postgres /tmp/LAST_FILE"))
				_, key := lastFile(objects)
				s.Delete(key)
				ok(t)(sh("cd /var/lib/postgresql/19/restored; " + tool + "archive-push /tmp/LAST_FILE; rm /tmp/damage.conf"))
				before = s.Objects()
			}
			log := func() string {
				out, _ := sh("cat /var/log/postgresql/postgresql-19-restored.log")
				return out
			}
			const start = "5. Start the server"
			_, err := sh(block(t, start, "sh", 0))
			if c.plain {
				if err == nil || !regexp.MustCompile(`max_connections = [0-9]+ is a lower setting .* 150`).MatchString(log()) {
					t.Fatalf("the server must report the higher connection limit:\n%s", log())
				}
				ok(t)(sh(block(t, "Problems", "sh", 0)))
				ok(t)(sh(block(t, start, "sh", 1)))
				if got := sql("select current_user, current_setting('max_connections')"); got != "keeper|150" {
					t.Fatalf("administrator and connection limit: %s", got)
				}
			} else if err != nil && !(c.moment && c.lost) {
				t.Fatalf("%v\n%s", err, log())
			}

			// state returns the first three values of the check.
			state := func() string {
				out, _ := sh(block(t, look, "sh", 0))
				var values []string
				for _, m := range regexp.MustCompile(`(?m)^(closed|complete|rest) +\| (.*)$`).FindAllStringSubmatch(out, -1) {
					values = append(values, m[2])
				}
				return strings.Join(values, " ")
			}
			if c.incomplete {
				until(t, time.Minute, "wait for the next WAL segment", func() bool {
					_, after, found := strings.Cut(log(), `restored log file "`+last+`"`)
					return found && strings.Contains(after, "waiting for WAL to become available at")
				})
				out := state()
				remaining, closedAndComplete := strings.CutPrefix(out, "t t ")
				rest, err := strconv.Atoi(remaining)
				if !closedAndComplete || err != nil || rest <= 0 {
					t.Fatalf("incomplete record: %q\n%s", out, log())
				}
				ok(t)(sh(block(t, look, "sh", 1)))
				_, err = sh(`sudo -u postgres psql --cluster 19/restored -c "insert into drill.rows values ('early', 1, 'x')"`)
				if err == nil || !strings.Contains(err.Error(), "read-only transaction") {
					t.Fatalf("the incomplete restore must refuse writes: %v", err)
				}
				startAgain(t, d, sh)
				values = append(values, "19/restored", "19/restored2", "19 restored", "19 restored2", "19-restored.log", "19-restored2.log")
				ok(t)(sh(block(t, "Restore to a specific time", "sh", 0)))
				ok(t)(sh(block(t, start, "sh", 0)))
			}
			complete := func() bool {
				return state() == "t t 0"
			}
			switch {
			case c.moment && c.lost:
				until(t, time.Minute, "end of the server", func() bool { return strings.Contains(log(), stopped) })
				if out, err := sh("pg_lsclusters | grep restored"); err != nil || !strings.Contains(out, "down") {
					t.Errorf("the server did not stop: %s %v", out, err)
				}
			case c.moment:
				until(t, time.Minute, "moment", func() bool {
					out, err := sh(block(t, "Restore to a specific time", "sh", 1))
					return err == nil && strings.Contains(out, "paused") && strings.Contains(out, "recovery stopping before "+c.next)
				})
			case c.lost:
				// The next try for the missing file comes after 5 seconds.
				until(t, time.Minute, "other file", func() bool { return strings.Contains(log(), "restored log file") })
				time.Sleep(15 * time.Second)
				if out := state(); !strings.HasPrefix(out, "t f ") {
					t.Errorf("the missing file is not visible:\n%s\n%s", out, log())
				}
				list := ok(t)(sh(block(t, "A WAL segment is missing", "sh", 0)))
				if c.damaged {
					if strings.Count(list, last) != 3 {
						t.Errorf("the list does not repeat the damaged file:\n%s", list)
					}
					break
				}
				if out, err := sh(block(t, look, "sh", 1)); err == nil {
					t.Errorf("the log has the last file:\n%s", out)
				}
				if strings.Contains(list, field(manifest, "wal_file")) {
					t.Errorf("the list has the missing file:\n%s", list)
				}
				// The old app sends the file later, and the server continues.
				s.Write(missing, objects[missing])
				before = s.Objects()
				until(t, time.Minute, "last file", complete)
				ok(t)(sh(block(t, look, "sh", 1)))
			default:
				until(t, time.Minute, "last file", complete)
				ok(t)(sh(block(t, look, "sh", 1)))
			}

			if !c.lost {
				late := c.next != "commit"
				rows, sum := expected(field(source, "run"), late)
				const query = `select count(*) || ' ' || encode(sha256(convert_to(string_agg(phase || ':' || n || ':' || body, E'\n' order by phase collate \"C\", n), 'UTF8')), 'hex') from drill.rows`
				if got := sql(query); got != fmt.Sprint(rows, " ", sum) {
					t.Fatalf("row count and hash: got %s, want %d %s", got, rows, sum)
				}
				if got := sql("select to_regclass('drill.last_change') is not null"); got != map[bool]string{true: "f", false: "t"}[c.moment] {
					t.Errorf("the last change: %s", got)
				}
				const ticks = "select count(*) from drill.ticks"
				var beforeJobs string
				if c.plain {
					beforeJobs = sql(ticks)
				}
				if out := ok(t)(sh(block(t, "8. Open the database", "sh", 0))); !strings.Contains(out, "\n t\n") || !strings.Contains(out, "\n f\n") {
					t.Errorf("the database is not open:\n%s", out)
				}
				if got := sql("insert into drill.rows values ('new', 1, 'x') returning n"); !strings.HasPrefix(got, "1") {
					t.Errorf("a new row gives %q", got)
				}
				ok(t)(sh(block(t, "9. Finish", "sh", 0)))
				if got := sql("select concat_ws('|', current_setting('archive_mode'), current_setting('restore_command'), current_setting('listen_addresses'), current_setting('max_logical_replication_workers'), (select count(*) from pg_stat_activity where backend_type = 'logical replication launcher'))"); got != "off||localhost|0|0" {
					t.Errorf("the settings are %q", got)
				}
				if c.plain {
					ok(t)(sh(block(t, "9. Finish", "sh", 1)))
					if got := sql("select setting, active from pg_settings, cron.job where name = 'cron.launch_active_jobs' and jobname = 'tick'"); got != "off|t" {
						t.Errorf("the scheduler must keep the active job off: %q", got)
					}
					time.Sleep(3 * time.Second)
					if got := sql(ticks); got != beforeJobs || got == "0" {
						t.Errorf("job rows before promotion: %s, after restart: %s", beforeJobs, got)
					}
				}
				ok(t)(sh("pg_ctlcluster 19 restored stop; sudo -u postgres /usr/lib/postgresql/19/bin/pg_checksums --check -D /var/lib/postgresql/19/restored"))
				t.Log(ok(t)(sh("sudo -u postgres psql --version; pgbackrest version; dpkg-query -W 'postgresql-19*' pgbackrest")))
			}
			if got := ok(t)(sh(`sudo -u postgres psql --cluster 19/main -XAtc "select count(*) from pg_database where datname = 'other'"`)); got != "1" {
				t.Error("the other database changed")
			}
			if !maps.Equal(before, s.Objects()) {
				t.Error("the zone changed")
			}
		})
	}
}

// jobSource proves that the scheduled job runs on the original server.
func jobSource(t *testing.T, image string) (string, map[string][]byte) {
	return makeSource(t, image, map[string]string{
		"BACKUP_PASSPHRASE": "", "POSTGRES_USER": "keeper", "POSTGRES_CONFIG": "max_connections = 150",
	}, func(c *docker.Container) {
		sql := func(query string) string {
			return ok(t)(c.Exec("psql", "-XAt", "-U", "keeper", "-d", "postgres", "-c", query))
		}
		sql("create extension pg_cron; create table drill.ticks (at timestamptz default now())")
		sql("select cron.schedule('tick', '1 second', 'insert into drill.ticks default values')")
		until(t, time.Minute, "scheduled job", func() bool { return sql("select exists (select from drill.ticks)") == "t" })
		sql("create table drill.last_change ()")
	})
}

// startAgain stops the first cluster and checks its files after the second restore.
func startAgain(t *testing.T, d *docker.Container, sh func(string) (string, error)) {
	t.Helper()
	ok(t)(sh(block(t, "Start again", "sh", 0)))
	sum := func() string {
		return ok(t)(d.ExecRoot("bash", "-ec", `set -o pipefail
find /var/lib/postgresql/19/restored /etc/postgresql/19/restored -type f -print0 |
	sort -z | xargs -0 sha256sum | sha256sum`))
	}
	before := sum()
	t.Cleanup(func() {
		if sum() != before {
			t.Error("the second restore changes the first cluster")
		}
	})
	ok(t)(sh(block(t, "Start again", "sh", 1)))
}
