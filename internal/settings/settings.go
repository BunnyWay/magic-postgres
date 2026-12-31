// Package settings is the single source of all customer settings.
//
// The tables of the README and of the page on Docker Hub, ENV in the Dockerfile, and
// the check at start all come from All. To add a setting, add one entry there and run "make generate".
package settings

import "slices"

// groups are the starts of names that only this image uses. An unknown name in
// a group is probably a typing error, or a setting of a different tool.
var groups = []string{"S3_", "BACKUP_", "RESTORE_", "REPLICA_", "TLS_", "ACME_"}

// Setting describes one environment variable.
type Setting struct {
	Name string
	// Default is the value that applies when the customer sets nothing.
	Default string
	// DefaultText replaces Default in the documentation, for a default that
	// the image calculates.
	DefaultText string
	// Help is one or two short sentences for the tables.
	Help string
	// Secret values never appear in logs, problems, or documentation.
	Secret bool
	// First puts the setting into the first table, for what people probably change.
	First bool
	// Test marks a setting that only tests use. The tables and ENV do not
	// have it.
	Test bool
	// check returns what is wrong with a value, or an empty string.
	check func(value string) string
}

// Names of all settings.
const (
	User             = "POSTGRES_USER"
	Password         = "POSTGRES_PASSWORD"
	Database         = "POSTGRES_DB"
	S3Endpoint       = "S3_ENDPOINT"
	S3Bucket         = "S3_BUCKET"
	S3SecretKey      = "S3_SECRET_KEY"
	Backups          = "BACKUPS"
	BackupDays       = "BACKUP_DAYS"
	BackupInterval   = "BACKUP_INTERVAL"
	BackupName       = "BACKUP_NAME"
	BackupPassphrase = "BACKUP_PASSPHRASE"
	AutoRestore      = "AUTO_RESTORE"
	RestoreFrom      = "RESTORE_FROM"
	RestoreTo        = "RESTORE_TO"
	RestoreApproval  = "RESTORE_APPROVAL"
	ReplicaOf        = "REPLICA_OF"
	ReplicaPassword  = "REPLICA_PASSWORD"
	AllowedIPs       = "ALLOWED_IPS"
	TLSAutoCert      = "TLS_AUTO_CERTIFICATE"
	TLSDomain        = "TLS_DOMAIN"
	TLSCertificate   = "TLS_CERTIFICATE"
	TLSKey           = "TLS_KEY"
	WebhookURL       = "WEBHOOK_URL"
	SortOrder        = "SORT_ORDER"
	PostgresConfig   = "POSTGRES_CONFIG"
)

// All lists every setting, in the order of the tables and of ENV.
var All = []Setting{
	{Name: User, First: true, Default: "postgres", check: userName,
		Help: "The administrator of the database. Create a different user for your app."},
	{Name: Password, First: true, DefaultText: "Generated", Secret: true, check: password,
		Help: "The password of the user. A generated password appears in the logs one time."},
	{Name: Database, First: true, DefaultText: "Same as the user", check: identifier,
		Help: "The name of the database."},

	{Name: S3Endpoint, First: true, check: endpoint,
		Help: "The S3 address of the storage region, for example `de-s3.storage.bunnycdn.com`."},
	{Name: S3Bucket, First: true, check: zone,
		Help: "The name of the storage zone. This is also the access key."},
	{Name: S3SecretKey, First: true, Secret: true, check: oneLine,
		Help: "The password of the storage zone."},

	{Name: Backups, Default: "auto", check: oneOf("auto", "on", "off"),
		Help: "`auto` turns backups on when the three S3 settings exist. `on` and `off` force it."},
	{Name: BackupDays, First: true, Default: "14", check: wholeNumber(1, 365),
		Help: "The recovery window in days: how far back you can restore."},
	{Name: BackupInterval, Default: "30s", check: interval,
		Help: "After changes, PostgreSQL closes a write-ahead log (WAL) segment that is not full after this time, from `5s` to `1h`. The upload to S3 follows."},
	{Name: BackupName, DefaultText: "From the app", check: backupName,
		Help: "The backup ID. It selects the backup location of this database in the storage zone. Set it only for a new app with an old database, or for a second database in one app."},
	{Name: BackupPassphrase, First: true, Secret: true, check: oneLine,
		Help: "Encrypts the backups. Without it, or with only the name of a secret, new backups are not encrypted. If you lose it, nobody can read them."},

	{Name: AutoRestore, Default: "on", check: oneOf("on", "off"),
		Help: "Never restores without `RESTORE_APPROVAL`. With `off`, a request must have both `RESTORE_FROM` and `RESTORE_TO`."},
	{Name: RestoreFrom, DefaultText: "Own backup", check: backupName,
		Help: "The backup ID of the database to copy."},
	{Name: RestoreTo, DefaultText: "Latest data", check: moment,
		Help: "The recovery target time for point-in-time recovery, for example `2025-01-31T10:00:00Z`."},
	{Name: RestoreApproval, check: approved,
		Help: "The approval of an operator for one restore to an empty volume, from the message `MP416`. It works one time."},

	{Name: ReplicaOf, check: primary,
		Help: "Makes this app a read-only replica. The value is the address of the primary, with an optional port. The first start needs an empty volume. Set `REPLICA_PASSWORD`, and no S3 settings."},
	{Name: ReplicaPassword, Secret: true, check: replicaPassword,
		Help: "On the primary, permits physical replication over TLS when external access is open. On a replica, it is the same password. Use a separate random password of at least 16 characters."},
	{Name: AllowedIPs, First: true, Default: "0.0.0.0/0", check: addresses,
		Help: "Who can connect from outside: IPv4 addresses or ranges, separated by commas. The default permits everybody with TLS and the password, if the public port is 5432."},
	{Name: TLSAutoCert, Default: "on", check: oneOf("on", "off"),
		Help: "Set `off` to leave port 80 to your web app. PostgreSQL uses your certificate or a self-signed one for TLS."},
	{Name: TLSDomain, check: domain,
		Help: "A domain name for the automatic certificate, instead of the public address. Its A record must have this address."},
	{Name: TLSCertificate, check: pemBlock,
		Help: "Your own TLS certificate, in PEM format. It replaces the automatic one."},
	{Name: TLSKey, Secret: true, check: pemBlock,
		Help: "The private key of your certificate, in PEM format."},
	{Name: ACMEDirectory, Default: "https://acme-v02.api.letsencrypt.org/directory", Test: true, check: directory,
		Help: "The authority for the automatic certificate."},

	{Name: WebhookURL, First: true, Secret: true, check: webhook,
		Help: "Receives the alerts. It must be a public address with `https://`."},
	{Name: SortOrder, Default: "builtin", check: sortOrder,
		Help: "The default collation (sort order of text) in a new database. Only `builtin` works in this version. The image refuses a language."},
	{Name: PostgresConfig,
		Help: "Extra lines for `postgresql.conf`."},
}

// customer lists the settings that a customer uses, in the same order.
func customer() []Setting {
	return slices.DeleteFunc(slices.Clone(All), func(s Setting) bool { return s.Test })
}

func find(name string) (Setting, bool) {
	for _, s := range All {
		if s.Name == name {
			return s, true
		}
	}
	return Setting{}, false
}
