package settings

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Each check returns the end of the sentence "<NAME> ...", or an empty string.
// A check never repeats the value, because the value can be a secret.

var (
	zonePattern     = regexp.MustCompile(`^[A-Za-z0-9-]{4,}$`)
	namePattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)
	hostPattern     = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)
	languagePattern = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)
)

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
		return "must be a date and time with a time zone, for example `2026-12-24T10:00:00Z`"
	}
	if t.After(time.Now()) {
		return "must be in the past"
	}
	return ""
}

func addresses(v string) string {
	if _, err := parseAddresses(v); err != nil {
		return "must be IP addresses or ranges, for example `203.0.113.7, 2001:db8::/32`"
	}
	return ""
}

func parseAddresses(v string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if a, err := netip.ParseAddr(part); err == nil && a.Zone() == "" {
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Masked())
	}
	return out, nil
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

func webURL(v string) string {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "must be a web address that starts with `https://` or `http://`"
	}
	return ""
}

func sortOrder(v string) string {
	if v != "builtin" && !languagePattern.MatchString(v) {
		return "must be `builtin`, or a language such as `sv` or `de-AT`"
	}
	return ""
}
