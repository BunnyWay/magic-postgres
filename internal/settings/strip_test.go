package settings

import (
	"slices"
	"testing"
)

func TestStrip(t *testing.T) {
	env := []string{"PATH=/bin", "TZ=UTC", "LANG=C"}
	secret := []string{"POSTGRES_PASSWORD=x", "POSTGRES_PASSWORD_FILE=/x", "S3_SECRET_KEY=x", "BACKUP_PASSPHRASE=x",
		"TLS_KEY=x", "WEBHOOK_URL=x", "POSTGRES_INITDB_ARGS=x", "PGPASSWORD=x"}
	if got := Strip(append(slices.Clone(env), secret...)); !slices.Equal(got, env) {
		t.Errorf("got %v", got)
	}
}

// TestStripMisspelled shows that a typing error in a name does not give the
// secret to Postgres.
func TestStripMisspelled(t *testing.T) {
	for _, name := range []string{
		"S3_SECRET_KY", "S3SECRET_KEY", "S3_SECRET", "BACKUP_PASPHRASE", "BACKUPS_PASSPHRASE", "TLSKEY", "TLS_KYE",
		"WEBHOK_URL", "WEBHOOKURL", "WEB_HOOK_URL_FILE", "POSTGRESS_PASSWORD", "POSGRES_PASWORD",
		"postgres_password", "s3_secret_key", "Webhook_Url", "s3_secret_ky", "S3-SECRET-KEY",
	} {
		env := []string{name + "=x"}
		if got := Strip(env); len(got) != 0 {
			t.Errorf("Postgres gets %s", name)
		}
		if _, _, warnings := Load(env); len(warnings) != 1 {
			t.Errorf("%s: the warnings are %v", name, warnings)
		}
	}
}

// TestStripKeepsOthers has names that Postgres, its extensions, and programs of
// the customer can need.
func TestStripKeepsOthers(t *testing.T) {
	var env []string
	for _, name := range []string{
		"PATH", "HOME", "HOSTNAME", "PWD", "TZ", "TZDIR", "LANG", "LANGUAGE", "LC_ALL", "LC_COLLATE", "LC_TIME", "TMPDIR",
		"LD_PRELOAD", "LD_LIBRARY_PATH", "MALLOC_ARENA_MAX", "GOSU_VERSION", "SSL_CERT_FILE", "OPENSSL_CONF", "KRB5_KTNAME",
		"POSTGIS_GDAL_ENABLED_DRIVERS", "POSTGIS_ENABLE_OUTDB_RASTERS", "GDAL_DATA", "PROJ_LIB", "PROJ_DATA",
		"AWS_REGION", "http_proxy", "https_proxy", "no_proxy", "BUNNYNET_MC_REGION", "DATABASE_URL", "EMPTY",
	} {
		env = append(env, name+"=1")
	}
	if got := Strip(env); !slices.Equal(got, env) {
		t.Errorf("got %v", got)
	}
}

// TestNothingIsIgnoredInSilence shows that each setting has an effect, or is
// on the list for the warning.
func TestNothingIsIgnoredInSilence(t *testing.T) {
	used := []string{User, Password, Database, S3Endpoint, S3Bucket, S3SecretKey, Backups, BackupDays, BackupInterval, BackupName, BackupPassphrase,
		AutoRestore, RestoreFrom, RestoreTo, RestoreApproval, AllowedIPs, TLSCertificate, TLSKey, ACMEDirectory, ACMEAcceptTerms, ACMEListen, ACMEPublicIPs, ACMEProfile, WebhookURL, SortOrder, PostgresConfig}
	for _, s := range All {
		if slices.Contains(used, s.Name) == slices.Contains(notReady, s.Name) {
			t.Errorf("%s must be on exactly one list", s.Name)
		}
	}
}
