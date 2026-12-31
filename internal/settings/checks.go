package settings

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BunnyWay/magic-postgres/internal/alerts"
	"github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// Each check returns the end of the sentence "<NAME> ...", or an empty string.
// A check never repeats the value, because the value can be a secret.

var (
	zonePattern     = regexp.MustCompile(`^[A-Za-z0-9-]{4,}$`)
	namePattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)
	hostPattern     = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)
	languagePattern = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)
	secretPattern   = regexp.MustCompile(`^SECRET_[A-Z0-9_]+$`)
)

const isName = "is the name of a secret, and not its value"

// PasswordIsName is the problem of a password that is only a name of the file
// .env. The CLI sends the name if this file does not have it. The supervisor
// gives this problem its own message.
const PasswordIsName = Password + " " + isName + "."

// IsSecretName tells if a value has the form of a name in the file .env.
func IsSecretName(v string) bool { return secretPattern.MatchString(v) }

func password(v string) string {
	if IsSecretName(v) {
		return isName
	}
	return ""
}

const (
	tooShort              = "must have at least 16 characters"
	ReplicaPasswordIsName = ReplicaPassword + " " + isName + "."
	ReplicaPasswordShort  = ReplicaPassword + " " + tooShort + "."
)

func replicaPassword(v string) string {
	if IsSecretName(v) {
		return isName
	}
	if utf8.RuneCountInString(v) < 16 {
		return tooShort
	}
	return ""
}

// These problems have their own messages too.
const (
	ReplicaBackups    = ReplicaOf + " needs backups off."
	ReplicaNoPassword = ReplicaOf + " needs " + ReplicaPassword + "."
)

// FromPrimary are the settings without an effect on a replica, because the
// primary has these values.
var FromPrimary = []string{Password, Database}

// ReplicaRestore is the problem of a replica with a setting for a restore.
func ReplicaRestore(name string) string {
	return ReplicaOf + " and " + name + " must not be set together."
}

// primary has no IPv6 address, because ALLOWED_IPS of the primary has none.
func primary(v string) string {
	host, port, found := strings.Cut(v, ":")
	if n, err := strconv.ParseUint(port, 10, 16); found && (err != nil || n == 0) || !hostPattern.MatchString(host) {
		return "must be a host name or an IPv4 address, with an optional port, for example `203.0.113.7:5432`"
	}
	return ""
}

func identifier(v string) string {
	if len(v) > 63 {
		return "must have 63 bytes or less"
	}
	if strings.HasPrefix(v, "pg_") {
		return "must not start with `pg_`, because Postgres reserves these names"
	}
	if strings.ContainsAny(v, "\x00\r\n") {
		return "must be one line"
	}
	return ""
}

// userName also refuses the characters that Postgres does not permit for the
// owner of an extension.
func userName(v string) string {
	if strings.ContainsAny(v, `"$'\`) {
		return "must not contain a quote, `$`, or `\\`"
	}
	return identifier(v)
}

// oneLine is for a value in the file of the backup tool. This tool removes
// spaces at the ends.
func oneLine(v string) string {
	if strings.ContainsFunc(v, unicode.IsControl) || strings.TrimSpace(v) != v {
		return "must be one line, without a space at the start or the end"
	}
	return ""
}

func oneOf(allowed ...string) func(string) string {
	return func(v string) string {
		for _, a := range allowed {
			if v == a {
				return ""
			}
		}
		return "must be one of: " + strings.Join(allowed, ", ")
	}
}

func wholeNumber(low, high int) func(string) string {
	return func(v string) string {
		if n, err := strconv.Atoi(v); err != nil || n < low || n > high {
			return fmt.Sprintf("must be a whole number from %d to %d", low, high)
		}
		return ""
	}
}

func interval(v string) string {
	d, err := time.ParseDuration(v)
	if err != nil || d < 5*time.Second || d > time.Hour || d%time.Second != 0 {
		return "must be whole seconds, minutes, or `1h`, from `5s` to `1h`"
	}
	return ""
}

// trimEndpoint accepts the address with or without "https://", because the
// bunny.net dashboard shows it with the scheme.
func trimEndpoint(v string) string {
	return strings.TrimSuffix(strings.TrimPrefix(v, "https://"), "/")
}

func endpoint(v string) string {
	u, err := url.Parse("https://" + trimEndpoint(v))
	if err != nil || !hostPattern.MatchString(u.Hostname()) || u.Host != trimEndpoint(v) {
		return "must be a host name, for example `de-s3.storage.bunnycdn.com`"
	}
	return ""
}

func zone(v string) string {
	if !zonePattern.MatchString(v) {
		return "must have 4 or more letters, numbers, or dashes"
	}
	return ""
}

func backupName(v string) string {
	if !namePattern.MatchString(v) {
		return "must have 1 to 63 letters, numbers, dashes, or underscores, and start with a letter or a number"
	}
	return ""
}

func moment(v string) string {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return "must be a date and time with a time zone, for example `2025-01-31T10:00:00Z`"
	}
	if t.After(time.Now()) {
		return "must be in the past"
	}
	return ""
}

// approved checks only the form. The volume has the facts.
func approved(v string) string {
	if _, err := restore.ParseApproval(v); err != nil {
		return "must be the complete text `APP/NAME/ID` from the message MP416"
	}
	return ""
}

func addresses(v string) string {
	_, err := tlsconfig.ParseNetworks(v)
	if err == nil {
		return ""
	}
	wrong := "must be IPv4 addresses or ranges, for example `203.0.113.7, 198.51.100.0/24`"
	if p, ok := errors.AsType[*tlsconfig.Problem](err); ok && p.Detail != "" {
		wrong += ": " + p.Detail
	}
	return wrong
}

func domain(v string) string {
	if !strings.Contains(v, ".") || !hostPattern.MatchString(v) {
		return "must be a domain name, for example `db.example.com`"
	}
	if _, err := netip.ParseAddr(v); err == nil {
		return "must be a domain name, and not an IP address"
	}
	return ""
}

func pemBlock(v string) string {
	if !strings.Contains(v, "-----BEGIN ") || !strings.Contains(v, "-----END ") {
		return "must be in PEM format, with the BEGIN and END lines"
	}
	return ""
}

// webhook has the same rules as the webhook itself. It connects to nobody.
func webhook(v string) string {
	if _, err := alerts.New(alerts.Config{URL: v}); err != nil {
		return "cannot work: " + err.Error()
	}
	return ""
}

// sortOrder lets the code of a language pass. The start refuses it with MP209,
// but only before it creates a database.
func sortOrder(v string) string {
	if v != "builtin" && !languagePattern.MatchString(v) {
		return "must be `builtin`. Only this value works in this version. The image refuses a language"
	}
	return ""
}
