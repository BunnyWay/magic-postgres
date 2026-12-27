package settings

import (
	"os"
	"slices"
	"strings"
)

// Values holds the checked settings.
type Values struct {
	values map[string]string
	set    map[string]bool
	// outside is the answer of Outside.
	outside bool
}

// Get returns the value of a setting, or its default.
func (v Values) Get(name string) string { return v.values[name] }

// IsSet tells if the customer gave a value that is not the default. ENV of the
// image has each default, so nobody can tell who set this value.
func (v Values) IsSet(name string) bool { return v.set[name] }

// Outside tells if AllowedIPs applies, so that Postgres accepts connections from
// outside. The default applies only to an app with a public port for Postgres.
// Without one, only a different list shows that the customer wants them.
func (v Values) Outside() bool { return v.outside }

// BackupsOn tells if this database makes backups.
func (v Values) BackupsOn() bool {
	switch v.Get(Backups) {
	case "on":
		return true
	case "off":
		return false
	}
	return v.IsSet(S3Endpoint) && v.IsSet(S3Bucket) && v.IsSet(S3SecretKey)
}

// Load reads and checks all settings from an environment such as os.Environ().
//
// It reports every problem at one time. If there is a problem, the image must
// not start. A warning does not stop the start.
func Load(environ []string) (v Values, problems, warnings []string) {
	v = Values{values: map[string]string{}, set: map[string]bool{}}
	env := map[string]string{}
	for _, line := range environ {
		name, value, _ := strings.Cut(line, "=")
		env[name] = value
	}

	for _, s := range All {
		value := env[s.Name]
		// The official Postgres image reads "<NAME>_FILE" for secrets.
		if path := env[s.Name+"_FILE"]; path != "" {
			if value != "" && value != s.Default {
				problems = append(problems, s.Name+" and "+s.Name+"_FILE must not both have a value.")
				continue
			}
			content, err := os.ReadFile(path)
			if err != nil {
				problems = append(problems, s.Name+"_FILE must name a file that the image can read.")
				continue
			}
			value = strings.TrimRight(string(content), "\r\n")
		}
		// An empty value is the same as no value, because ENV of the image and a
		// template can contain an empty field.
		if value == "" || value == s.Default {
			v.values[s.Name] = s.Default
			continue
		}
		v.set[s.Name] = true
		if s.check != nil {
			if wrong := s.check(value); wrong != "" {
				problems = append(problems, s.Name+" "+wrong+".")
				continue
			}
		}
		if s.Name == S3Endpoint {
			value = trimEndpoint(value)
		}
		v.values[s.Name] = value
	}
	if v.values[Database] == "" {
		v.values[Database] = v.values[User]
	}

	_, public := v.Public(environ)
	v.outside = public || v.IsSet(AllowedIPs)

	problems = append(problems, v.combinations()...)
	return v, problems, unknown(environ)
}

// combinations finds settings that are correct alone, but not together.
func (v Values) combinations() (problems []string) {
	var missing []string
	for _, name := range []string{S3Endpoint, S3Bucket, S3SecretKey} {
		if !v.IsSet(name) {
			missing = append(missing, name)
		}
	}
	s3 := len(missing) == 0
	switch {
	case !s3 && len(missing) < 3 && v.Get(Backups) != "off":
		problems = append(problems, "The S3 settings are not complete. Set also: "+strings.Join(missing, ", ")+".")
	case !s3 && v.Get(Backups) == "on":
		problems = append(problems, Backups+" is `on`, so the S3 settings are necessary: "+strings.Join(missing, ", ")+".")
	}
	if len(missing) == 3 {
		for _, name := range []string{RestoreFrom, RestoreTo, RestoreApproval} {
			if v.IsSet(name) {
				problems = append(problems, name+" needs the S3 settings: "+strings.Join(missing, ", ")+".")
			}
		}
	}
	if v.IsSet(TLSCertificate) != v.IsSet(TLSKey) {
		problems = append(problems, TLSCertificate+" and "+TLSKey+" must be set together.")
	}
	if v.IsSet(TLSCertificate) && v.IsSet(TLSDomain) {
		problems = append(problems, TLSDomain+" and "+TLSCertificate+" must not be set together. Select one.")
	}
	if v.IsSet(TLSCertificate) && v.IsSet(ACMEDirectory) {
		problems = append(problems, ACMEDirectory+" and "+TLSCertificate+" must not be set together. Select one.")
	}
	return problems
}

// known tells if a name is a setting, or the "_FILE" name of one.
func known(name string) bool {
	_, ok := find(strings.TrimSuffix(name, "_FILE"))
	return ok
}

// misspelled finds names that are probably typing errors: an unknown name in
// one of our groups, or a name that is almost the same as a setting. "near" is
// this setting, or empty.
func misspelled(name string) (near string, ok bool) {
	if known(name) {
		return "", false
	}
	name = strings.ToUpper(name)
	near = nearest(strings.TrimSuffix(name, "_FILE"))
	return near, near != "" || slices.ContainsFunc(groups, func(g string) bool { return strings.HasPrefix(name, g) })
}

// unknown warns about each misspelled name.
func unknown(environ []string) (warnings []string) {
	for _, line := range environ {
		name, _, _ := strings.Cut(line, "=")
		near, wrong := misspelled(name)
		if !wrong {
			continue
		}
		warning := name + " is not a known setting."
		if near != "" {
			warning += " Did you mean " + near + "?"
		}
		warnings = append(warnings, warning)
	}
	return warnings
}

// nearest returns the setting that differs by two letters at most, or an empty
// string.
func nearest(name string) string {
	best, bestDistance := "", 3
	for _, s := range All {
		if d := distance(name, s.Name); d < bestDistance {
			best, bestDistance = s.Name, d
		}
	}
	return best
}

// distance counts the single-letter edits between two names.
func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		diagonal := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := diagonal
			if a[i-1] != b[j-1] {
				cost++
			}
			diagonal = row[j]
			row[j] = min(cost, row[j]+1, row[j-1]+1)
		}
	}
	return row[len(b)]
}
