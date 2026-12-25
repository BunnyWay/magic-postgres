package tuning

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// label marks everything that the tests create. See CONTRIBUTING.md.
const label = "magic-postgres-test"

func engine(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &log
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w\n%s", args[0], err, log.String())
	}
	return strings.TrimSpace(out.String()), nil
}

// Machine is the computer that a local database gets.
type Machine struct {
	Image  string `json:"image"`
	Memory string `json:"memory"`
	CPUs   string `json:"cpus"`
	// Device and Rate limit the disk. Without a device, there is no limit.
	Device string `json:"device,omitempty"`
	Rate   string `json:"rate,omitempty"`
}

// script makes a database with the options of the product, and starts it. The
// archive accepts each change file and keeps nothing, except in an outage.
const script = `
D=/var/lib/postgresql/tuning
if [ ! -e $D/PG_VERSION ]; then
	printf %s "$PASS" > /tmp/pass
	initdb -D $D --pwfile=/tmp/pass --encoding=UTF8 --locale=C.UTF-8 --locale-provider=builtin --builtin-locale=C.UTF-8 \
		--wal-segsize=1 --auth-local=peer --auth-host=scram-sha-256 "$@" >/dev/null
	echo 'host all all all scram-sha-256' >> $D/pg_hba.conf
fi
exec postgres -D $D -c listen_addresses='*' -c archive_mode=on -c archive_timeout=30 -c "archive_command=test ! -e /tmp/outage"
`

// server is one disposable database.
type server struct {
	id, password, image string
}

// start makes a new database. The arguments are more options for initdb.
func start(ctx context.Context, m Machine, args []string) (*server, error) {
	s := &server{password: rand.Text(), image: m.Image}
	options := []string{"run", "-d", "--label", label, "-p", "127.0.0.1::5432", "--user", "postgres", "--shm-size", "256m",
		"--stop-signal", "SIGINT", "--memory", m.Memory, "--memory-swap", m.Memory, "--cpus", m.CPUs, "-e", "PASS=" + s.password}
	if m.Device != "" {
		options = append(options, "--device-write-bps", m.Device+":"+m.Rate, "--device-read-bps", m.Device+":"+m.Rate)
	}
	options = append(options, "--entrypoint", "bash", m.Image, "-ec", script, "bash")
	var err error
	s.id, err = engine(ctx, append(options, args...)...)
	return s, err
}

func (s *server) remove() error {
	if s.id == "" {
		return nil
	}
	_, err := engine(context.Background(), "rm", "-f", "-v", s.id)
	return err
}

// ready waits for the first answer. The port changes with each start.
func (s *server) ready(ctx context.Context) (dsn string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	for {
		var address string
		if address, err = engine(ctx, "port", s.id, "5432"); err != nil {
			return "", fmt.Errorf("%w\n%s", err, s.tail())
		}
		address, _, _ = strings.Cut(address, "\n")
		dsn = "postgres://postgres:" + s.password + "@" + address + "/postgres?sslmode=disable"
		var c *pgx.Conn
		if c, err = pgx.Connect(ctx, dsn); err == nil {
			return dsn, c.Close(ctx)
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("the database does not start: %w", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s *server) logs(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", "logs", s.id).CombinedOutput()
	return string(out), err
}

// tail is for an error of a disposable database, which has no secret.
func (s *server) tail() string {
	out, _ := exec.Command("docker", "logs", "--tail", "20", s.id).CombinedOutput()
	return string(out)
}

// outage turns the failure of the archive on or off.
func (s *server) outage(ctx context.Context, on bool) error {
	command := "rm"
	if on {
		command = "touch"
	}
	_, err := engine(ctx, "exec", s.id, command, "/tmp/outage")
	return err
}

// Recovery is the start after a kill.
type Recovery struct {
	// Seconds is the time from the start of the container to the first query.
	Seconds float64 `json:"seconds"`
	// Replay and Bytes come from the log of Postgres.
	Replay float64 `json:"replay_seconds"`
	Bytes  int64   `json:"replay_bytes"`
}

// crash kills the database, removes its files from the memory of the computer,
// and starts it again.
func (s *server) crash(ctx context.Context) (r Recovery, dsn string, err error) {
	if _, err = engine(ctx, "kill", s.id); err != nil {
		return r, "", err
	}
	if _, err = engine(ctx, "run", "--rm", "--label", label, "--network", "none", "--volumes-from", s.id, "--user", "postgres", "--entrypoint", "bash", s.image, "-ec",
		`cd /var/lib/postgresql/tuning; sync -f .; find . -type f -size +0 -exec sh -c 'for f; do dd if="$f" iflag=nocache count=0 status=none; done' sh {} +`); err != nil {
		return r, "", err
	}
	begin := time.Now()
	if _, err = engine(ctx, "start", s.id); err != nil {
		return r, "", err
	}
	if dsn, err = s.ready(ctx); err != nil {
		return r, "", err
	}
	r.Seconds = time.Since(begin).Seconds()
	log, err := s.logs(ctx)
	if err != nil {
		return r, "", err
	}
	r.Replay, r.Bytes, err = replay(log)
	return r, dsn, err
}

// replay reads the last repair from a log.
func replay(log string) (seconds float64, size int64, err error) {
	first := lastAfter(log, "redo starts at ")
	last := lastAfter(log, "redo done at ")
	elapsed := lastAfter(log, "elapsed: ")
	a, errA := position(first)
	b, errB := position(last)
	seconds, errC := strconv.ParseFloat(elapsed, 64)
	if errA != nil || errB != nil || errC != nil || b < a {
		return 0, 0, fmt.Errorf("the log has no complete repair: %q, %q, %q", first, last, elapsed)
	}
	return seconds, b - a, nil
}

// lastAfter returns the word after the last place of a text.
func lastAfter(log, text string) string {
	i := strings.LastIndex(log, text)
	if i < 0 {
		return ""
	}
	fields := strings.Fields(log[i+len(text):])
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// position reads a place in the changes, for example "1/2A000028".
func position(text string) (int64, error) {
	high, low, _ := strings.Cut(text, "/")
	h, err := strconv.ParseInt(high, 16, 32)
	if err != nil {
		return 0, err
	}
	l, err := strconv.ParseInt(low, 16, 64)
	return h<<32 | l, err
}

// stop ends the database cleanly, and tells how long it needs.
func (s *server) stop(ctx context.Context) (seconds float64, err error) {
	begin := time.Now()
	if _, err = engine(ctx, "stop", "-t", "600", s.id); err != nil {
		return 0, err
	}
	seconds = time.Since(begin).Seconds()
	code, err := engine(ctx, "inspect", "-f", "{{.State.ExitCode}}", s.id)
	if err == nil && code != "0" {
		err = fmt.Errorf("the database did not stop cleanly: code %s", code)
	}
	return seconds, err
}
