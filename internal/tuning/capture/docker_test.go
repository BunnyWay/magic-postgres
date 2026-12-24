package capture

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/tuning"
)

// These tests cannot use test/docker: the build of the image has only the
// folders cmd and internal. They prove settings, and no speed.

const label = "magic-postgres-test"

func docker(args ...string) (string, error) {
	cmd := exec.Command("docker", args...)
	var out, log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &log
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w\n%s%s", args[0], err, out.String(), log.String())
	}
	return strings.TrimSpace(out.String()), nil
}

// official returns the Postgres image that the product uses.
func official(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	text, err := os.ReadFile("../../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`(?m)^FROM (postgres:\S+)$`).FindSubmatch(text)
	if found == nil {
		t.Fatal("the Dockerfile has no Postgres image")
	}
	return string(found[1])
}

// script creates a database as the product does it, and starts it with the
// text in $MAIN before the file on the volume. REMOVE deletes the values that
// initdb wrote.
const script = `
D=/var/lib/postgresql/test
printf %s "$PASS" > /tmp/pass
initdb -D $D --wal-segsize=1 --pwfile=/tmp/pass -A scram-sha-256 >/dev/null
echo 'host all all all scram-sha-256' >> $D/pg_hba.conf
if [ -n "$REMOVE" ]; then sed -i -E '/^(max_connections|shared_buffers|max_wal_size|min_wal_size) /d' $D/postgresql.conf; fi
printf %s "$ADMIN" >> $D/postgresql.conf
printf "%s\ninclude '%s'\nlisten_addresses = '*'\n" "$MAIN" $D/postgresql.conf > /tmp/main.conf
exec postgres -D $D -c config_file=/tmp/main.conf
`

type database struct{ id, dsn string }

func start(t *testing.T, limits []string, env map[string]string) database {
	t.Helper()
	password := rand.Text()
	args := append([]string{"run", "-d", "--label", label, "-p", "127.0.0.1::5432", "--user", "postgres", "-e", "PASS=" + password}, limits...)
	for name, value := range env {
		args = append(args, "-e", name+"="+value)
	}
	id, err := docker(append(args, "--entrypoint", "bash", official(t), "-ec", script)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			log, _ := exec.Command("docker", "logs", "--tail", "30", id).CombinedOutput()
			t.Logf("%s", log)
		}
		docker("rm", "-f", "-v", id)
	})
	address, err := docker("port", id, "5432")
	if err != nil {
		t.Fatal(err)
	}
	address, _, _ = strings.Cut(address, "\n")
	return database{id, "postgres://postgres:" + password + "@" + address + "/postgres?sslmode=disable"}
}

func (d database) connect(t *testing.T) *pgx.Conn {
	t.Helper()
	var last error
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		var c *pgx.Conn
		if c, last = pgx.Connect(t.Context(), d.dsn); last == nil {
			t.Cleanup(func() { c.Close(context.Background()) })
			return c
		}
	}
	t.Fatal(last)
	return nil
}

func TestProfilesInPostgres(t *testing.T) {
	for _, c := range []struct {
		name     string
		memory   int64
		cpu      string
		milli    int64
		sessions int
	}{
		{"512MB", 512 << 20, "1", 1000, 17}, {"1GB", 1 << 30, "1.5", 1500, 37}, {"2GB", 2 << 30, "2", 2000, 0}, {"4GB", 4 << 30, "4", 4000, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := tuning.Input{Memory: c.memory, CPU: c.milli, Volume: 100 << 30, Segment: 1 << 20}
			p, err := tuning.Resolve(in)
			if err != nil || p.Name != c.name {
				t.Fatal(p.Name, err)
			}
			size := fmt.Sprint(c.memory)
			d := start(t, []string{"--memory", size, "--memory-swap", size, "--cpus", c.cpu}, map[string]string{"MAIN": p.Render(), "REMOVE": "1"})
			conn := d.connect(t)
			s, err := Capture(t.Context(), conn)
			if err != nil {
				t.Fatal(err)
			}
			if want := (tuning.Limits{Memory: c.memory, CPU: c.milli}); s.Limits != want || s.LimitsProblem != "" {
				t.Errorf("limits %+v %s, want %+v", s.Limits, s.LimitsProblem, want)
			}
			e, err := NewEvidence(s, in)
			if err != nil {
				t.Fatal(err)
			}
			if len(e.Differences) > 0 || len(e.Unsafe) > 0 || len(s.Missing) > 0 {
				t.Errorf("differences %+v, unsafe %v, missing %v", e.Differences, e.Unsafe, s.Missing)
			}
			for _, x := range s.Settings {
				if x.Pending {
					t.Errorf("%s waits for a restart", x.Name)
				}
			}
			if i := slices.IndexFunc(s.Settings, func(x Setting) bool { return x.Name == "wal_segment_size" }); i < 0 || s.Settings[i].Value != "1048576" {
				t.Error("the size of the change files is different")
			}
			if s.Kernel == "" || s.SharedMemory == "" {
				t.Errorf("kernel %q, shared memory %q", s.Kernel, s.SharedMemory)
			}
			if c.sessions > 0 {
				press(t, d, c.sessions)
			}
		})
	}
}

// press sorts in all sessions at the same time. It proves only that this one
// load fits into the limit.
func press(t *testing.T, d database, sessions int) {
	var all sync.WaitGroup
	for range sessions {
		all.Go(func() {
			c, err := pgx.Connect(t.Context(), d.dsn)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close(context.Background())
			if _, err := c.Exec(t.Context(), "select count(*) from (select md5(i::text) from generate_series(1, 50000) i order by 1 offset 0) s"); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	state, err := docker("inspect", "-f", "{{.State.Running}} {{.State.OOMKilled}}", d.id)
	if err != nil || state != "true false" {
		t.Errorf("state %q, %v", state, err)
	}
	peak, err := docker("exec", d.id, "cat", "/sys/fs/cgroup/memory.peak")
	t.Logf("%d sessions, the most memory: %s bytes, %v", sessions, peak, err)
}

// The profile comes first, so each value on the volume wins, even if nobody
// told the profile about it. The values of initdb win too.
func TestVolumeWins(t *testing.T) {
	t.Parallel()
	p, err := tuning.Resolve(tuning.Input{Memory: 1 << 30, Volume: 100 << 30, Segment: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	d := start(t, nil, map[string]string{"MAIN": p.Render(), "ADMIN": "work_mem = 3MB\n"})
	c := d.connect(t)
	for _, q := range []string{"alter system set maintenance_work_mem = '50MB'", "select pg_reload_conf()"} {
		if _, err := c.Exec(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(time.Second)
	s, err := Capture(t.Context(), d.connect(t))
	if err != nil {
		t.Fatal(err)
	}
	if s.Limits != (tuning.Limits{}) || s.LimitsProblem != "" {
		t.Errorf("a container without limits has %+v %s", s.Limits, s.LimitsProblem)
	}
	got := map[string]string{}
	for _, x := range s.Differences(p) {
		got[x.Name] = x.Effective
	}
	want := map[string]string{"work_mem": "3MB", "maintenance_work_mem": "50MB",
		// From initdb.
		"max_connections": "100", "shared_buffers": "128MB", "max_wal_size": "64MB", "min_wal_size": "5MB"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", got, want)
	}
	var file string
	if err := c.QueryRow(t.Context(), "select pg_read_file('postgresql.conf')").Scan(&file); err != nil {
		t.Fatal(err)
	}
	names, err := tuning.Assigned(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"max_connections", "shared_buffers", "max_wal_size", "min_wal_size", "work_mem"} {
		if !slices.Contains(names, name) {
			t.Errorf("Assigned does not find %s", name)
		}
	}
}

// A restore replays the change files of a database that perhaps permitted more
// connections. This is the reason for a rule in the README.
func TestRestoreNeedsConnections(t *testing.T) {
	t.Parallel()
	out, err := docker("run", "--rm", "--label", label, "--network", "none", "--user", "postgres", "--entrypoint", "bash", official(t), "-ec", `
cd /tmp; mkdir archive
initdb -D a --wal-segsize=1 -A trust >/dev/null
printf "listen_addresses=''\nunix_socket_directories='/tmp'\nmax_connections=100\narchive_mode=on\narchive_command='cp %%p /tmp/archive/%%f'\n" >> a/postgresql.conf
pg_ctl -D a -l log -w start >/dev/null
pg_basebackup -h /tmp -D b -c fast
psql -h /tmp -Xqc "create table t as select 1" -c "select pg_switch_wal()" >/dev/null
pg_ctl -D a -w stop >/dev/null
for standby in on off; do
  cp -a b r; touch r/recovery.signal
  printf "archive_mode=off\nrestore_command='cp /tmp/archive/%%f %%p'\nmax_connections=20\nhot_standby=$standby\n" >> r/postgresql.conf
  if pg_ctl -D r -l log-$standby -t 60 -w start >/dev/null 2>&1; then echo "$standby starts"; pg_ctl -D r -w stop >/dev/null
  else echo "$standby stops: $(grep -c 'insufficient parameter settings' log-$standby)"; fi
  rm -r r
done`)
	if err != nil || out != "on stops: 1\noff starts" {
		t.Errorf("got %q, %v", out, err)
	}
}
