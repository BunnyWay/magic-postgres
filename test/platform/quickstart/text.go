// Package quickstart does the quick start on Magic Containers with the commands from the
// text of the README. README.md has the commands, and what a result does not prove.
package quickstart

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// The template names. Each one has its own copy commands in the text.
const (
	Sidecar    = "sidecar"
	Standalone = "standalone"

	readme = "README.md"
	guide  = "docs/magic-containers.md"
)

// part is one section of the text. Each command of the section must have its shape, in this
// order. A star is one plain value. ~/NAME is one folder in the home folder, and the same one in
// all commands of the section: a deploy in a different folder can change a foreign app. All else
// must be equal, because one more word can change what a command does, for example "echo" or
// --dry-run. A shape only checks: the script always starts the text of the file.
type part struct {
	file, section string
	shapes        []string
}

var (
	zonePart   = part{guide, "Storage zone", []string{"bunny storage zones create * --region * --tier * --s3 --force", "bunny storage zones credentials * --connection s3 --show-secret"}}
	startParts = map[string]part{
		Sidecar: {readme, "Quick start", []string{"mkdir -m 700 ~/NAME", "cp templates/sidecar/app.template.jsonc ~/NAME/bunny.jsonc", "install -m 600 templates/sidecar/env.template ~/NAME/.env",
			"sh templates/check.sh ~/NAME", "cd ~/NAME", "bunny apps deploy --dry-run", "bunny apps deploy --container db"}},
		Standalone: {guide, "Deploy", []string{"mkdir -m 700 ~/NAME", "cp templates/standalone/app.template.jsonc ~/NAME/bunny.jsonc", "install -m 600 templates/standalone/env.template ~/NAME/.env",
			"sh templates/check.sh ~/NAME", "cd ~/NAME && bunny apps deploy --dry-run", "bunny apps deploy --container db", "bunny apps console --container db -- magic-postgres status"}},
	}
	checkPart = part{readme, "Check that it works", []string{"bunny apps console --container db -- magic-postgres status",
		`bunny apps console --container db -- bash -c "psql -U postgres -P pager=off -c 'select version()'"`}}
	connectPart  = part{readme, "Connect your app", []string{"bunny apps console --container db", "psql -U postgres", "create role app login;", `\password app`, "create database app owner app;"}}
	settingPart  = part{guide, "A setting that is not a secret", []string{"bunny apps env set BACKUP_DAYS * --container db", "bunny apps env remove BACKUP_DAYS --container db", "bunny apps env set RESTORE_APPROVAL * --container db"}}
	secretPart   = part{guide, "A secret", []string{"install -m 600 /dev/null changed.env", "bunny apps env push changed.env --container db --dry-run", "bunny apps env push changed.env --container db"}}
	passwordPart = part{guide, "The password of the user `app`", []string{"bunny apps console --container db", "psql -U postgres", `\password app`, "bunny apps env push changed.env --container app --dry-run", "bunny apps env push changed.env --container app"}}
)

// Text is everything that the script takes from the files.
type Text struct {
	// CLI is the necessary version, and Postgres the major version of a good query.
	CLI, Postgres string
	// Days is the default of BACKUP_DAYS.
	Days string
	// Good has the good value of each line of the status. Empty is a name and a time.
	Good map[string]string
	// labels has the name of an S3 value in the output of the CLI.
	labels map[string]string

	zone, check, connect, setting, secret, password []string
	start                                           map[string][]string
}

var (
	fence       = regexp.MustCompile("^\\s*```\\s*([a-z]*)")
	heading     = regexp.MustCompile(`^#+ (.+?)\s*$`)
	replace     = regexp.MustCompile(`REPLACE_[A-Z0-9_]+`)
	cliVersion  = regexp.MustCompile("`npm install -g @bunny.net/cli@([0-9]+\\.[0-9]+\\.[0-9]+)`")
	goodQuery   = regexp.MustCompile(`The query must show PostgreSQL ([0-9]+)`)
	defaultDays = regexp.MustCompile("(?m)^\\| `BACKUP_DAYS` \\| `([0-9]+)` \\|")
	goodLine    = regexp.MustCompile("(?m)^\\| `([^`]+)` \\| (?:`([^`]+)`|A name and a time) \\|$")
)

// Read reads the texts and the templates below repo. An error names what is missing or unknown.
func Read(repo string) (*Text, error) {
	files := map[string]string{}
	for _, name := range []string{readme, guide} {
		text, err := os.ReadFile(filepath.Join(repo, name))
		if err != nil {
			return nil, err
		}
		files[name] = string(text)
	}
	t := &Text{start: map[string][]string{}, Good: map[string]string{}, labels: map[string]string{}}
	var err error
	take := func(p part) (commands []string) {
		if err == nil {
			commands, err = p.commands(files[p.file])
		}
		return commands
	}
	t.zone, t.check, t.connect = take(zonePart), take(checkPart), take(connectPart)
	t.setting, t.secret, t.password = take(settingPart), take(secretPart), take(passwordPart)
	for name, p := range startParts {
		t.start[name] = take(p)
	}
	fact := func(section, what string, pattern *regexp.Regexp) string {
		if err != nil {
			return ""
		}
		var body string
		if body, err = find(files[readme], readme, section); err != nil {
			return ""
		}
		m := pattern.FindStringSubmatch(body)
		if m == nil {
			err = fmt.Errorf("%s, %q: %s is missing", readme, section, what)
			return ""
		}
		return m[1]
	}
	t.CLI = fact("Quick start", "the install command with the version of the CLI", cliVersion)
	t.Postgres = fact("Check that it works", "the version of a good query", goodQuery)
	t.Days = fact("Settings", "the default of BACKUP_DAYS", defaultDays)
	if err != nil {
		return nil, err
	}
	body, _ := find(files[readme], readme, checkPart.section)
	for _, m := range goodLine.FindAllStringSubmatch(body, -1) {
		t.Good[m[1]] = m[2]
	}
	for _, line := range []string{"Database", "Protection", "Last backup"} {
		if _, ok := t.Good[line]; !ok {
			return nil, fmt.Errorf("%s, %q: the good value of the line %q is missing", readme, checkPart.section, line)
		}
	}
	return t, t.values(repo, files[guide])
}

// values looks for each REPLACE_ of the templates in the table of the guide.
func (t *Text) values(repo, text string) error {
	const section = "The values"
	table, err := find(text, guide, section)
	if err != nil {
		return err
	}
	for _, name := range []string{Sidecar, Standalone} {
		for _, file := range []string{"app.template.jsonc", "env.template"} {
			content, err := os.ReadFile(filepath.Join(repo, "templates", name, file))
			if err != nil {
				return err
			}
			for _, value := range replace.FindAllString(string(content), -1) {
				if !strings.Contains(table, "`"+value+"`") {
					return fmt.Errorf("%s, %q: %s of the template %s is missing", guide, section, value, name)
				}
			}
		}
	}
	for _, value := range []string{"REPLACE_S3_ENDPOINT", "REPLACE_STORAGE_ZONE", "REPLACE_S3_SECRET_KEY"} {
		m := regexp.MustCompile("(?m)^\\| `" + value + "` \\| `([^`]+)`").FindStringSubmatch(table)
		if m == nil {
			return fmt.Errorf("%s, %q: the name of %s in the output of the CLI is missing", guide, section, value)
		}
		t.labels[value] = m[1]
	}
	return nil
}

// find returns the text from a heading to the next one.
func find(text, file, section string) (string, error) {
	var body []string
	found, inside, code := 0, false, false
	for line := range strings.Lines(text) {
		if fence.MatchString(line) {
			code = !code
		}
		if m := heading.FindStringSubmatch(line); m != nil && !code {
			if inside = m[1] == section; inside {
				found++
			}
			continue
		}
		if inside {
			body = append(body, line)
		}
	}
	if found != 1 {
		return "", fmt.Errorf("%s: the section %q is there %d times, and not one time", file, section, found)
	}
	return strings.Join(body, ""), nil
}

// commands returns all commands of the code blocks. A new, a changed or a missing one is an
// error, because the script does not know what it is for.
func (p part) commands(text string) (commands []string, err error) {
	body, err := find(text, p.file, p.section)
	if err != nil {
		return nil, err
	}
	code := false
	for line := range strings.Lines(body) {
		if m := fence.FindStringSubmatch(line); m != nil {
			if code = !code; code && !slices.Contains([]string{"sh", "sql"}, m[1]) {
				return nil, fmt.Errorf("%s, %q: the script does not know a code block of the type %q", p.file, p.section, m[1])
			}
			continue
		}
		if line = strings.TrimSpace(line); !code || line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasSuffix(line, `\`) {
			return nil, fmt.Errorf("%s, %q: a command must be on one line, and not end with a backslash: %q", p.file, p.section, line)
		}
		commands = append(commands, line)
	}
	folder := ""
	for i, shape := range p.shapes {
		if i == len(commands) {
			return nil, fmt.Errorf("%s, %q: the command %q is missing", p.file, p.section, shape)
		}
		name, ok := fits(shape, commands[i])
		if !ok {
			return nil, fmt.Errorf("%s, %q: the script expects the command %q, and does not understand %q", p.file, p.section, shape, commands[i])
		}
		if folder == "" {
			folder = name
		}
		if name != "" && name != folder {
			return nil, fmt.Errorf("%s, %q: %q needs the folder %s of the commands before it", p.file, p.section, commands[i], folder)
		}
	}
	if len(commands) > len(p.shapes) {
		return nil, fmt.Errorf("%s, %q: the script does not understand %q", p.file, p.section, commands[len(p.shapes)])
	}
	return commands, nil
}

// fits compares the complete command, and returns its folder ~/NAME, if it has one. A value is
// no option, and has no character of the shell.
func fits(shape, command string) (folder string, ok bool) {
	pattern := strings.NewReplacer(`\*`, `[A-Za-z0-9~/.][A-Za-z0-9~/._-]*`, `~/NAME`, `(~/[A-Za-z0-9_-]+)`).Replace(regexp.QuoteMeta(shape))
	m := regexp.MustCompile(`^` + pattern + `\z`).FindStringSubmatch(command)
	if len(m) == 2 {
		folder = m[1]
	}
	return folder, m != nil
}

// Sum is the SHA-256 of all files that the commands come from or use. A result counts only for
// the same text.
func Sum(repo string) (string, error) {
	h := sha256.New()
	for _, name := range []string{readme, guide, "templates/check.sh", "templates/sidecar/app.template.jsonc", "templates/sidecar/env.template",
		"templates/standalone/app.template.jsonc", "templates/standalone/env.template"} {
		text, err := os.ReadFile(filepath.Join(repo, name))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s %d\n%s", name, len(text), text)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// PublicImage is the name on Docker Hub.
const PublicImage = "bunnyway/magic-postgres"

var publicName = regexp.MustCompile(`^(?:docker\.io/)?` + PublicImage + `:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}@sha256:[0-9a-f]{64}\z`)

// Public tells if an image needs no login. It refuses each other name.
func Public(image string) (bool, error) {
	switch {
	case (platform.Spec{Image: image}).Digest() != "":
		return false, nil
	case publicName.MatchString(image):
		return true, nil
	}
	return false, fmt.Errorf("the image needs the form %s:TAG@sha256:DIGEST or %s:TAG@sha256:DIGEST", platform.Repository, PublicImage)
}

var templateImage = regexp.MustCompile(`"image":\s*"[^"]*magic-postgres[^"]*"`)

// fill replaces the image of the template, and each REPLACE_ value. The text of a comment stays.
func fill(text, image string, values map[string]string) (string, error) {
	if image != "" {
		if n := len(templateImage.FindAllString(text, -1)); n != 1 {
			return "", fmt.Errorf("the template has %d images of Magic Postgres, and not one", n)
		}
		text = templateImage.ReplaceAllLiteralString(text, `"image": "`+image+`"`)
	}
	// The guide says: for the size, also remove the quotes.
	text = strings.ReplaceAll(text, `"REPLACE_SIZE_GB"`, values["REPLACE_SIZE_GB"])
	var unknown []string
	text = replace.ReplaceAllStringFunc(text, func(name string) string {
		if values[name] == "" {
			unknown = append(unknown, name)
		}
		return values[name]
	})
	if len(unknown) > 0 {
		return "", fmt.Errorf("the script has no value for %s", strings.Join(unknown, ", "))
	}
	return text, nil
}
