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

const script = `
D=/var/lib/postgresql/test
printf %s "$PASS" > /tmp/pass
initdb -D $D --wal-segsize=1 --pwfile=/tmp/pass -A scram-sha-256 >/dev/null
echo 'host all all all scram-sha-256' >> $D/pg_hba.conf
exec postgres -D $D -c listen_addresses='*'
`

func start(t *testing.T, limits []string) *pgx.Conn {
	t.Helper()
	password := rand.Text()
	args := append([]string{"run", "-d", "--label", label, "-p", "127.0.0.1::5432", "--user", "postgres", "-e", "PASS=" + password}, limits...)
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
	dsn := "postgres://postgres:" + password + "@" + address + "/postgres?sslmode=disable"
	var last error
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		var c *pgx.Conn
		if c, last = pgx.Connect(t.Context(), dsn); last == nil {
			t.Cleanup(func() { c.Close(context.Background()) })
			return c
		}
	}
	t.Fatal(last)
	return nil
}

func TestCaptureInPostgres(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want tuning.Limits
	}{
		"without limits": {},
		"with limits":    {[]string{"--memory", "1g", "--memory-swap", "1g", "--cpus", "1.5"}, tuning.Limits{Memory: 1 << 30, CPU: 1500}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := start(t, tc.args)
			s, err := Capture(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			if s.Limits != tc.want || s.LimitsProblem != "" {
				t.Errorf("limits %+v %s, want %+v", s.Limits, s.LimitsProblem, tc.want)
			}
			if unsafe := s.Unsafe(); len(unsafe) > 0 || len(s.Missing) > 0 {
				t.Errorf("unsafe %v, missing %v", unsafe, s.Missing)
			}
			for _, x := range s.Settings {
				if x.Pending {
					t.Errorf("%s waits for a restart", x.Name)
				}
			}
			if x, _ := s.find("wal_segment_size"); x.Value != "1048576" {
				t.Error("the size of the WAL segments is different")
			}
			if s.Kernel == "" || s.SharedMemory == "" {
				t.Errorf("kernel %q, shared memory %q", s.Kernel, s.SharedMemory)
			}
		})
	}
}

func TestAssignedInPostgres(t *testing.T) {
	t.Parallel()
	c := start(t, nil)
	var file string
	if err := c.QueryRow(t.Context(), "select pg_read_file('postgresql.conf')").Scan(&file); err != nil {
		t.Fatal(err)
	}
	names, err := tuning.Assigned(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"max_connections", "shared_buffers", "max_wal_size", "min_wal_size"} {
		if !slices.Contains(names, name) {
			t.Errorf("Assigned does not find %s", name)
		}
	}
}

// A restore can replay WAL from a database that permits more connections.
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
