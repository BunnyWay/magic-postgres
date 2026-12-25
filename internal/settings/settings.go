// Package settings is the single source of all customer settings.
//
// The README table, the check at start, and the dashboard template all come
// from All. To add a setting, add one entry there and run "make generate".
package settings

// groups are the starts of names that only this image uses. An unknown name in
// a group is probably a typing error, or a setting of a different tool.
var groups = []string{"S3_", "BACKUP_", "RESTORE_", "TLS_", "ACME_"}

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
	AllowedIPs       = "ALLOWED_IPS"
	TLSDomain        = "TLS_DOMAIN"
	TLSCertificate   = "TLS_CERTIFICATE"
	TLSKey           = "TLS_KEY"
	WebhookURL       = "WEBHOOK_URL"
	SortOrder        = "SORT_ORDER"
	PostgresConfig   = "POSTGRES_CONFIG"
)

// All lists every setting, in the order of the README.
var All = []Setting{
	{Name: User, Default: "postgres", check: userName,
		Help: "The user that your app connects with."},
	{Name: Password, DefaultText: "Generated", Secret: true,
		Help: "The password of the user. A generated password appears in the logs one time."},
	{Name: Database, DefaultText: "Same as the user", check: identifier,
		Help: "The name of the database."},

	{Name: S3Endpoint, check: endpoint,
		Help: "The S3 address of the storage region, for example `de-s3.storage.bunnycdn.com`."},
	{Name: S3Bucket, check: zone,
		Help: "The name of the storage zone. This is also the access key."},
	{Name: S3SecretKey, Secret: true, check: oneLine,
		Help: "The password of the storage zone."},

	{Name: Backups, Default: "auto", check: oneOf("auto", "on", "off"),
		Help: "`auto` turns backups on when the three S3 settings exist. `on` and `off` force it."},
	{Name: BackupDays, Default: "14", check: wholeNumber(1, 365),
		Help: "How many days back you can restore."},
	{Name: BackupInterval, Default: "30s", check: interval,
		Help: "The longest time before a change goes to S3, from `5s` to `1h`."},
	{Name: BackupName, DefaultText: "From the app", check: backupName,
		Help: "The backup ID: the place of this database in the storage zone. Set it only for a new app with an old database, or for a second database in one app."},
	{Name: BackupPassphrase, Secret: true, check: oneLine,
		Help: "Encrypts the backups. If you lose it, nobody can read them."},

	{Name: AutoRestore, Default: "on", check: oneOf("on", "off"),
		Help: "Never restores without `RESTORE_APPROVAL`. With `off`, a request must have both `RESTORE_FROM` and `RESTORE_TO`."},
	{Name: RestoreFrom, DefaultText: "Own backup", check: backupName,
		Help: "The backup ID of the database to copy."},
	{Name: RestoreTo, DefaultText: "Newest data", check: moment,
		Help: "The moment to restore, for example `2026-12-24T10:00:00Z`."},
	{Name: RestoreApproval, check: approved,
		Help: "The approval of an operator for one restore to an empty volume, from the message `MP416`. It works one time."},

	{Name: AllowedIPs, DefaultText: "Nobody", check: addresses,
		Help: "IP addresses or ranges that can connect from outside, separated by commas. `0.0.0.0/0, ::/0` is everybody."},
	{Name: TLSDomain, check: domain,
		Help: "The domain name for the TLS certificate."},
	{Name: TLSCertificate, check: pemBlock,
		Help: "Your own TLS certificate for connections from outside, in PEM format."},
	{Name: TLSKey, Secret: true, check: pemBlock,
		Help: "The private key of your certificate, in PEM format."},
	{Name: ACMEDirectory, check: directory,
		Help: "Gets the TLS certificate from this ACME authority. It is the `https://` address of its directory. It needs the next two settings, and a name."},
	{Name: ACMEAcceptTerms, check: accepted,
		Help: "`yes` accepts the terms of the authority. Read them first."},
	{Name: ACMEListen, check: listen,
		Help: "Where the container answers the checks of the authority, for example `0.0.0.0:80`. Port 80 of the public address must lead to it."},
	{Name: ACMEPublicIPs, check: publicIPs,
		Help: "The public IP addresses for the certificate, separated by commas. Use `TLS_DOMAIN` instead if you have a domain."},
	{Name: ACMEProfile, check: profile,
		Help: "The type of the certificate, for example `shortlived`. Some authorities need it for an IP address."},

	{Name: WebhookURL, Secret: true, check: webhook,
		Help: "Receives the alerts. It must be a public address with `https://`."},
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
