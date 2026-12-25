package tuning

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/tuning"
	"github.com/BunnyWay/magic-postgres/test/docker"
)

// layered starts a database with the order of the product: the file on the
// volume, then $EXTRA (POSTGRES_CONFIG), then the command in $COMMAND.
const layered = `
D=/var/lib/postgresql/tuning
if [ ! -e $D/PG_VERSION ]; then
	initdb -D $D --wal-segsize=1 --auth=trust "$@" >/dev/null
	echo 'host all all all trust' >> $D/pg_hba.conf
fi
printf "include_if_exists '%s'\n%s\nlisten_addresses = '*'\n" $D/postgresql.conf "$EXTRA" > /tmp/main.conf
exec postgres $COMMAND -D $D -c config_file=/tmp/main.conf
`

func connect(t *testing.T, c *docker.Container) *pgx.Conn {
	t.Helper()
	var last error
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		address, err := c.Address()
		if last = err; err != nil {
			continue
		}
		var conn *pgx.Conn
		if conn, last = pgx.Connect(t.Context(), "postgres://postgres@"+address+"/postgres?sslmode=disable"); last == nil {
			t.Cleanup(func() { conn.Close(context.Background()) })
			return conn
		}
	}
	t.Fatal(last)
	return nil
}

func limits(t *testing.T, conn *pgx.Conn) (high, low string) {
	t.Helper()
	if err := conn.QueryRow(t.Context(), "select current_setting('max_wal_size'), current_setting('min_wal_size')").Scan(&high, &low); err != nil {
		t.Fatal(err)
	}
	return high, low
}

// The recommendation goes only into initdb, so each value of the administrator
// wins, and a database that exists keeps its own.
func TestFreshInPostgres(t *testing.T) {
	docker.Need(t)
	args := tuning.InitArgs(tuning.Fresh(100<<30, 1<<20, nil))
	for name, c := range map[string]struct {
		args           []string
		extra, command string
		high, low      string
	}{
		"new database":           {args: args, high: "256MB", low: "64MB"},
		"without recommendation": {high: "64MB", low: "5MB"},
		"POSTGRES_CONFIG wins":   {args: args, extra: "max_wal_size = 512MB", high: "512MB", low: "64MB"},
		"smaller value wins":     {args: args, extra: "max_wal_size = 64MB\nmin_wal_size = 5MB", high: "64MB", low: "5MB"},
		"command wins over both": {args: args, extra: "max_wal_size = 512MB", command: "-c max_wal_size=2GB", high: "2GB", low: "64MB"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := docker.Start(t, docker.Options{Image: "postgres:19-trixie", User: "postgres", Entrypoint: "bash",
				Env: map[string]string{"EXTRA": c.extra, "COMMAND": c.command}, Args: append([]string{"-ec", layered, "bash"}, c.args...)})
			if high, low := limits(t, connect(t, d)); high != c.high || low != c.low {
				t.Errorf("got %s and %s, want %s and %s", high, low, c.high, c.low)
			}
		})
	}
	t.Run("ALTER SYSTEM wins, and stays after a restart", func(t *testing.T) {
		t.Parallel()
		d := docker.Start(t, docker.Options{Image: "postgres:19-trixie", User: "postgres", Entrypoint: "bash", Args: append([]string{"-ec", layered, "bash"}, args...)})
		if _, err := connect(t, d).Exec(t.Context(), "alter system set max_wal_size = '96MB'"); err != nil {
			t.Fatal(err)
		}
		d.Signal("SIGINT")
		d.Wait(30 * time.Second)
		d.Restart()
		if high, low := limits(t, connect(t, d)); high != "96MB" || low != "64MB" {
			t.Errorf("got %s and %s", high, low)
		}
	})
}
