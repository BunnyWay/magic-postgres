package image

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/BunnyWay/magic-postgres/test/check"
	"github.com/BunnyWay/magic-postgres/test/docker"
)

// refused expects a specific error from Postgres.
func refused(t *testing.T, what, dsn, code string) {
	t.Helper()
	var err *pgconn.PgError
	if got := try(dsn); !errors.As(got, &err) || err.Code != code {
		t.Errorf("%s: %v, want the error %s", what, got, code)
	}
}

const wrongPassword = "28P01"

// TestPasswordChange shows that the setting changes the password at a start,
// and that a start without the setting keeps it.
func TestPasswordChange(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	first := Start(t, Options{Volume: volume, Env: map[string]string{}})
	old := first.Password
	first.Query("create extension pg_stat_statements")
	first.Query("alter system set log_statement = 'all'")
	first.Query("alter system set log_min_duration_statement = 0")
	first.Query("alter system set log_transaction_sample_rate = 1")
	first.Stop()

	const changed = `new 'pass" \word$ ü`
	second := Start(t, Options{Volume: volume, Env: map[string]string{"POSTGRES_PASSWORD": changed}})
	second.Password = old
	refused(t, "the old password", second.Inside(), wrongPassword)
	second.Password = changed
	if got := second.Query("select count(*)::text from pg_stat_statements where query like '%word$%' and query not like '%count%'"); got != "0" {
		t.Error("the password is in the statistics")
	}
	second.Query("select 'after the rotation'")
	log := waitForLog(t, second, "after the rotation")
	for _, secret := range []string{"word$ ü", "SCRAM-SHA-256$", "alter role"} {
		if strings.Contains(log, secret) {
			t.Errorf("%q is in the log:\n%s", secret, log)
		}
	}
	second.Stop()

	third := Run(t, Options{Volume: volume, Env: map[string]string{}})
	third.Password = changed
	third.Wait()
	if strings.Contains(third.Logs(), "MP601") {
		t.Error("an old database got a generated password")
	}
}

// TestPasswordIsName gives the image the name of a secret of the CLI. A new
// volume stays empty, and an old database keeps its password.
func TestPasswordIsName(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	name := map[string]string{"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD"}
	t.Run("new database", func(t *testing.T) {
		t.Parallel()
		refusedUnchanged(t, Options{Volume: docker.Volume(t), Env: name}, "REFUSED MP105", "POSTGRES_PASSWORD", ".env")
	})
	t.Run("old database", func(t *testing.T) {
		t.Parallel()
		volume := docker.Volume(t)
		Start(t, Options{Volume: volume}).Stop()
		refusedUnchanged(t, Options{Volume: volume, Env: name}, "REFUSED MP105")
		// Without the setting, the image does not set the password again.
		d := Run(t, Options{Volume: volume, Env: map[string]string{}})
		d.Password = Password
		d.Wait()
		StandardCheck(t, d, nil)
	})
	// The first version accepted such a password. The advice of the message works.
	t.Run("real password", func(t *testing.T) {
		t.Parallel()
		const real = "SECRET_7P4J9X"
		o := Options{Volume: docker.Volume(t), Env: map[string]string{"POSTGRES_PASSWORD_FILE": "/password"},
			Files: map[string][]byte{"/password": []byte(real + "\n")}}
		first := o
		first.Image = firstVersion
		d := Run(t, first)
		d.Password = real
		d.Wait()
		d.Query("create table kept as select 7 as n")
		d.Stop()
		refusedUnchanged(t, o, "REFUSED MP105", "remove the setting")
		d = Run(t, Options{Volume: o.Volume, Env: map[string]string{}})
		d.Password = real
		d.Wait()
		if got := d.Query("select n from kept"); got != "7" {
			t.Errorf("the table has %q", got)
		}
	})
}

// TestNames uses names that need an escape, and a password from a file.
func TestNames(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Run(t, Options{
		Env: map[string]string{"POSTGRES_USER": `My shöp-user`, "POSTGRES_DB": `the 'data" base`, "POSTGRES_PASSWORD_FILE": "/password",
			// Options for clients must not confuse the image.
			"PGSERVICE": "missing", "PGHOST": "elsewhere", "PGPORT": "1"},
		Files: map[string][]byte{"/password": []byte("from-a-file\n")},
	})
	d.Password = "from-a-file"
	d.Wait()
	if got := d.Query("select rolsuper::text || current_user || current_database() from pg_roles where rolname = current_user"); got != `trueMy shöp-userthe 'data" base` {
		t.Errorf("got %s", got)
	}
	contains(t, waitForLog(t, d, "INFO MP201"), "@localhost:5432/the%20%27data%22%20base")
}

// TestOutside shows that no setting opens the database for connections without
// TLS from outside, or without a password from inside.
func TestOutside(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{
		Env: with(normal, "POSTGRES_HOST_AUTH_METHOD", "trust",
			"POSTGRES_CONFIG", "listen_addresses = '*'\nhba_file = '/open'\nssl = off"),
		Files: map[string][]byte{"/open": []byte("host all all all trust\n")},
		Args:  []string{"postgres", "-c", "listen_addresses=*", "-c", "hba_file=/open", "-c", "work_mem=9MB"},
	})
	if err := try(d.Outside()); err == nil {
		t.Error("a connection from outside works")
	}
	if got := d.Query("select current_setting('listen_addresses') || ' ' || current_setting('work_mem')"); got != "localhost 9MB" {
		t.Errorf("got %q", got)
	}
	d.Password = "wrong"
	refused(t, "a wrong password", d.Inside(), wrongPassword)
	if out, err := d.Exec("psql", "-Atc", "select 'console'"); err != nil || out != "console" {
		t.Errorf("the console does not work: %q %v", out, err)
	}
}

// TestSecretsStayInside shows that a database user cannot read the settings
// through the environment of Postgres.
func TestSecretsStayInside(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Env: with(normal, "BACKUP_PASSPHRASE", "a-passphrase", "TZ", "UTC",
		"BACKUP_PASPHRASE", "a-misspelled-one", "WEBHOK_URL", "https://example.com/token")})
	d.Query("create table env (line text)")
	d.Query("copy env from program 'env'")
	env := d.Query("select string_agg(line, ' ') from env")
	contains(t, env, "TZ=UTC")
	log := d.Logs()
	for _, secret := range []string{Password, "a-passphrase", "a-misspelled-one", "example.com"} {
		if strings.Contains(env, secret) || strings.Contains(log, secret) {
			t.Errorf("%q is in the environment of Postgres, or in the log", secret)
		}
	}
}

// TestUserDoesNotExist uses an old database without the user of the settings.
func TestUserDoesNotExist(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	Start(t, Options{Volume: volume, Env: with(normal, "POSTGRES_USER", "shop")}).Stop()

	// The image cannot set the password, so the app could not connect.
	contains(t, Refused(t, Options{Volume: volume, Env: normal}), "ERROR MP602", "postgres")

	d := Run(t, Options{Volume: volume, Env: map[string]string{}})
	d.User, d.Name, d.Password = "shop", "shop", Password
	d.Wait()
	log := waitForLog(t, d, "INFO MP201")
	contains(t, log, "WARNING MP603", "WARNING MP219", "Connection text: none")
	if strings.Contains(log, "postgres://") {
		t.Error("the log has a connection text that does not work")
	}
}

// TestDatabaseDoesNotExist selects a database that an old volume does not have.
func TestDatabaseDoesNotExist(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	volume := docker.Volume(t)
	Start(t, Options{Volume: volume}).Stop()

	d := Run(t, Options{Volume: volume, Env: with(normal, "POSTGRES_DB", "orders")})
	d.Name = "postgres"
	d.Wait()
	log := waitForLog(t, d, "INFO MP201")
	contains(t, log, "WARNING MP604", "WARNING MP219", "Connection text: none")
	if strings.Contains(log, "postgres://") {
		t.Error("the log has a connection text that does not work")
	}
	// pg_cron can report the error before the image sees the problem, but not
	// again and again.
	const failure = `database "orders" does not exist`
	before := strings.Count(d.Logs(), failure)
	time.Sleep(5 * time.Second)
	if after := strings.Count(d.Logs(), failure); after != before {
		t.Errorf("pg_cron repeats the error: %d, then %d", before, after)
	}
	if got := d.Query("select count(*)::text from pg_database where datname = 'orders'"); got != "0" {
		t.Error("the image created a database")
	}
	StandardCheck(t, d, nil)

	d.Query("create database orders")
	d.Stop()
	again := Start(t, Options{Volume: volume, Env: with(normal, "POSTGRES_DB", "orders")})
	log = waitForLog(t, again, "INFO MP201")
	contains(t, log, "@localhost:5432/orders")
	if strings.Contains(log, "MP604") || strings.Contains(log, "MP219") {
		t.Errorf("the database exists, but the log has a warning:\n%s", log)
	}
	if err := check.PrepareExtensions(t.Context(), again.Inside(), "pg_cron"); err != nil {
		t.Fatal(err)
	}
	StandardCheck(t, again, nil)
}

// TestBackslash uses a name that starts an escape in postgresql.conf.
func TestBackslash(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	const name = `new\table`
	d := Start(t, Options{Env: with(normal, "POSTGRES_DB", name)})
	if got := d.Query("select current_database() || ' ' || current_setting('cron.database_name')"); got != name+" "+name {
		t.Errorf("got %q", got)
	}
	if log := waitForLog(t, d, "INFO MP201"); strings.Contains(log, "MP604") || strings.Contains(log, "MP219") {
		t.Errorf("the image does not find the database:\n%s", log)
	}
}

// TestReload shows that a normal reload reports no error.
func TestReload(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{})
	d.Query("select pg_reload_conf()")
	if log := waitForLog(t, d, "received SIGHUP"); strings.Contains(log, "contains errors") || strings.Contains(log, "cannot be changed") {
		t.Errorf("the reload reports an error:\n%s", log)
	}
	log := d.Logs()
	if strings.Index(log, "received SIGHUP") > strings.Index(log, "INFO MP201") {
		t.Error("the database is ready before it accepts connections")
	}
}
