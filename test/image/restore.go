package image

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// place is where the tests expect the backups in the zone.
const place = "magic-postgres/shop/repo/"

func uploaded(s *s3.Server, file string) bool {
	for key := range s.Objects() {
		if strings.HasPrefix(key, place+"archive/main/") && strings.Contains(key, "/"+file+"-") {
			return true
		}
	}
	return false
}

// copyOf restores the backups of a database into a new container, and returns
// the connection text. It uses only the backup tool and Postgres, and nothing of
// our program. So it proves the backups, and not the restore of the image.
func copyOf(t *testing.T, d *Database) string {
	t.Helper()
	return copyAt(t, d, "")
}

// copyAt restores a copy of one moment. An empty moment means the newest data.
func copyAt(t *testing.T, d *Database, moment string) string {
	t.Helper()
	target := ""
	if moment != "" {
		target = " --type=time --target='" + moment + "' --target-action=promote"
	}
	const data = "/var/lib/postgresql/19/docker"
	script := `
			install -d -o postgres -g postgres -m 700 /var/lib/postgresql/19 ` + data + `
			printf '%s\n' "local all all trust" "host all all all trust" > /tmp/hba.conf
			gosu postgres pgbackrest --stanza=main` + target + ` restore || exit 1
			exec gosu postgres postgres -D ` + data + ` -c listen_addresses='*' -c hba_file=/tmp/hba.conf \
				-c archive_mode=off -c shared_preload_libraries=pg_cron,pg_stat_statements \
				-c cron.launch_active_jobs=off`
	c := docker.Start(t, copyOptions(t, d, script))
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		address, err := c.Address()
		dsn := fmt.Sprintf("postgres://%s@%s/%s?sslmode=disable", d.User, address, d.Name)
		if err == nil {
			err = recovered(dsn)
		}
		if err == nil {
			return dsn
		}
		if time.Now().After(deadline) || c.Stopped() {
			t.Fatalf("the copy does not start: %v\n%s", err, c.Logs())
		}
	}
}

// copyOptions are for a container that can read the backups of a database.
func copyOptions(t *testing.T, d *Database, script string) docker.Options {
	t.Helper()
	image, _ := build(t)
	o := docker.Options{Image: image, Entrypoint: "bash", Args: []string{"-c", script}, Env: map[string]string{
		"PGBACKREST_PG1_PATH":            "/var/lib/postgresql/19/docker",
		"PGBACKREST_REPO1_TYPE":          "s3",
		"PGBACKREST_REPO1_PATH":          "/" + strings.TrimSuffix(place, "/"),
		"PGBACKREST_REPO1_S3_ENDPOINT":   s3Host,
		"PGBACKREST_REPO1_STORAGE_PORT":  fmt.Sprint(d.s3.Port),
		"PGBACKREST_REPO1_S3_BUCKET":     s3Zone,
		"PGBACKREST_REPO1_S3_KEY":        s3Zone,
		"PGBACKREST_REPO1_S3_KEY_SECRET": s3Key,
		"PGBACKREST_REPO1_S3_REGION":     s3.Region,
		"PGBACKREST_REPO1_S3_URI_STYLE":  "path",
		"PGBACKREST_LOG_LEVEL_FILE":      "off",
	}}
	if d.passphrase != "" {
		o.Env["PGBACKREST_REPO1_CIPHER_TYPE"] = "aes-256-cbc"
		o.Env["PGBACKREST_REPO1_CIPHER_PASS"] = d.passphrase
	}
	connect(&o, d.s3, false)
	return o
}

func recovered(dsn string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	var recovery bool
	if err := c.QueryRow(ctx, "select pg_is_in_recovery()").Scan(&recovery); err != nil {
		return err
	}
	if recovery {
		return fmt.Errorf("the restore is not complete")
	}
	return nil
}
