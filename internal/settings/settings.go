// Package settings is the single source of all customer settings.
//
// The README table, the check at start, and the dashboard template all come
// from All. To add a setting, add one entry there and run "make generate".
package settings

// Prefix marks the settings that belong to this image. An unknown name with
// this prefix is probably a typing error.
const Prefix = "MAGIC_"

// Setting describes one environment variable.
type Setting struct {
	Name string
	// Default is the value that applies when the customer sets nothing.
	Default string
	// DefaultText replaces Default in the documentation, for a default that
	// the image calculates.
	DefaultText string
	// Help is one or two short sentences for the README.
	Help string
	// Secret values never appear in logs, problems, or documentation.
	Secret bool
	// check returns what is wrong with a value, or an empty string.
	check func(value string) string
}

// Names of all settings.
const (
	User             = "POSTGRES_USER"
	Password         = "POSTGRES_PASSWORD"
	Database         = "POSTGRES_DB"
	S3Endpoint       = "MAGIC_S3_ENDPOINT"
	S3Zone           = "MAGIC_S3_ZONE"
	S3Key            = "MAGIC_S3_KEY"
	Backups          = "MAGIC_BACKUPS"
	BackupDays       = "MAGIC_BACKUP_DAYS"
	BackupInterval   = "MAGIC_BACKUP_INTERVAL"
	BackupName       = "MAGIC_BACKUP_NAME"
	BackupPassphrase = "MAGIC_BACKUP_PASSPHRASE"
	AutoRestore      = "MAGIC_AUTO_RESTORE"
	RestoreFrom      = "MAGIC_RESTORE_FROM"
	RestoreTo        = "MAGIC_RESTORE_TO"
	AllowedIPs       = "MAGIC_ALLOWED_IPS"
	Domain           = "MAGIC_DOMAIN"
	TLSCertificate   = "MAGIC_TLS_CERTIFICATE"
	TLSKey           = "MAGIC_TLS_KEY"
	WebhookURL       = "MAGIC_WEBHOOK_URL"
	SortOrder        = "MAGIC_SORT_ORDER"
	PostgresConfig   = "MAGIC_POSTGRES_CONFIG"
)

// All lists every setting, in the order of the README.
var All = []Setting{
	{Name: User, Default: "postgres", check: identifier,
		Help: "The user that your app connects with."},
	{Name: Password, DefaultText: "Generated", Secret: true,
		Help: "The password of the user. A generated password appears in the logs one time."},
	{Name: Database, DefaultText: "Same as the user", check: identifier,
		Help: "The name of the database."},

	{Name: S3Endpoint, check: endpoint,
		Help: "The S3 address of the storage region, for example `de-s3.storage.bunnycdn.com`."},
	{Name: S3Zone, check: zone,
		Help: "The name of the storage zone."},
	{Name: S3Key, Secret: true,
		Help: "The password of the storage zone."},

	{Name: Backups, Default: "auto", check: oneOf("auto", "on", "off"),
		Help: "`auto` turns backups on when the three S3 settings exist. `on` and `off` force it."},
	{Name: BackupDays, Default: "14", check: wholeNumber(1, 365),
		Help: "How many days back you can restore."},
	{Name: BackupInterval, Default: "30s", check: interval,
		Help: "The longest time before a change goes to S3, from `5s` to `1h`."},
	{Name: BackupName, DefaultText: "From the app", check: backupName,
		Help: "The name of this database in the storage zone. Set it for two databases in one app."},
	{Name: BackupPassphrase, Secret: true,
		Help: "Encrypts the backups. If you lose it, nobody can read them."},

	{Name: AutoRestore, Default: "on", check: oneOf("on", "off"),
		Help: "Restores the newest backup when the volume is empty."},
	{Name: RestoreFrom, DefaultText: "Own backup", check: backupName,
		Help: "The backup name of a different database to copy."},
	{Name: RestoreTo, DefaultText: "Newest data", check: moment,
		Help: "The moment to restore, for example `2026-12-24T10:00:00Z`."},

	{Name: AllowedIPs, DefaultText: "All", check: addresses,
		Help: "IP addresses or ranges that can connect from outside, separated by commas."},
	{Name: Domain, check: domain,
		Help: "The domain name for the TLS certificate."},
	{Name: TLSCertificate, check: pemBlock,
		Help: "Your own TLS certificate, in PEM format."},
	{Name: TLSKey, Secret: true, check: pemBlock,
		Help: "The private key of your certificate, in PEM format."},

	{Name: WebhookURL, Secret: true, check: webURL,
		Help: "Receives the alerts."},
	{Name: SortOrder, Default: "builtin", check: sortOrder,
		Help: "The default order of text: `builtin`, or a language such as `sv` or `de-AT`. Applies only to a new database."},
	{Name: PostgresConfig,
		Help: "Extra lines for `postgresql.conf`."},
}

func find(name string) (Setting, bool) {
	for _, s := range All {
		if s.Name == name {
			return s, true
		}
	}
	return Setting{}, false
}
