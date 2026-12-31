package quickstart

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/guides"
	"github.com/BunnyWay/magic-postgres/test/platform/quickstart/guidecmd"
)

const digest = "@sha256:a123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// TestText reads the texts of this repository. If it fails after a change of the README, the
// live test does not understand the new text: change the pieces in text.go too.
func TestText(t *testing.T) {
	text, err := Read("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if text.CLI == "" || text.Postgres == "" || text.Days != "14" || text.Good["Protection"] != "Protected" {
		t.Errorf("got %+v", text)
	}
}

// texts copies what the script reads.
func texts(t *testing.T) string {
	repo := t.TempDir()
	for _, name := range []string{readme, guide} {
		must(0, os.MkdirAll(filepath.Dir(filepath.Join(repo, name)), 0o700))
		must(0, os.WriteFile(filepath.Join(repo, name), must(os.ReadFile("../../../"+name)), 0o600))
	}
	must(0, os.CopyFS(filepath.Join(repo, "templates"), os.DirFS("../../../templates")))
	return repo
}

func edit(path, old, text string) {
	content := string(must(os.ReadFile(path)))
	if !strings.Contains(content, old) {
		panic(path + " does not have " + old)
	}
	must(0, os.WriteFile(path, []byte(strings.Replace(content, old, text, 1)), 0o600))
}

func TestChangedText(t *testing.T) {
	for _, c := range []struct{ name, file, old, text, problem string }{
		{"no section", guide, "### Check that it works", "### Look at it", `"Check that it works" is there 0 times`},
		{"no command", guide, "grep REPLACE_ bunny.jsonc .env\n", "", `expects the command "grep REPLACE_ bunny.jsonc .env"`},
		{"no command in the guide", guide, "   sh templates/check.sh ~/my-db\n", "", `expects the command "sh templates/check.sh ~/NAME"`},
		{"the last command is gone", guide, "create database app owner app;\n", "", `the command "create database app owner app;" is missing`},
		{"a different command", guide, "bunny apps deploy --container db", "bunny apps up", `does not understand "bunny apps up"`},
		{"a new command", guide, "psql -U postgres\n```\n\n```sql", "psql -U postgres\nbunny apps restart\n```\n\n```sql", `does not understand "bunny apps restart"`},
		{"no version", readme, "`npm install -g @bunny.net/cli@", "`npm install -g @bunny.net/cli-", "version of the CLI is missing"},
		{"no good value", guide, "| `Protection` | `Protected` |", "", `the line "Protection" is missing`},
		{"the guide", guide, "env push changed.env --container app\n", "env push changed.env\n", "The password of the user `app`"},
		{"an absolute path", guide, "&& cd ~/my-db &&", "&& cd /srv/app &&", `does not understand "mkdir -m 700 ~/my-db && cd /srv/app &&`},
		{"a path with ..", guide, "&& cd ~/my-db &&", "&& cd ~/../app &&", `does not understand "mkdir -m 700 ~/my-db && cd ~/../app &&`},
		{"a different folder", guide, "&& cd ~/my-db &&", "&& cd ~/other &&", `does not understand "mkdir -m 700 ~/my-db && cd ~/other &&`},
		{"a different folder in the guide", guide, "check.sh ~/my-db", "check.sh ~/other", `"sh templates/check.sh ~/other" needs the folder ~/my-db`},
		{"a backslash", guide, "bunny apps deploy --container db", "bunny apps deploy \\\n   --container db", "must be on one line"},
		{"a backslash and a space", guide, "bunny apps deploy --container db", "bunny apps deploy \\ \n   --container db", "must be on one line"},
		{"a split option", guide, "bunny apps deploy --dry-run", "bunny apps deploy --dry\\\n   -run", "must be on one line"},
		{"a new value", "templates/standalone/env.template", "REPLACE_BACKUP_PASSPHRASE", "REPLACE_NEW", "REPLACE_NEW of the template standalone is missing"},
		{"a different bunny.jsonc", guide, `"max": 1`, `"max": 2`, "bunny.jsonc is not equal to the template sidecar"},
		{"a different template", "templates/sidecar/app.template.jsonc", `"BACKUPS": "on"`, `"BACKUPS": "auto"`, "bunny.jsonc is not equal to the template sidecar"},
		{"a damaged bunny.jsonc", guide, `"max": 1 }`, `"max": 1`, "bunny.jsonc is not equal to the template sidecar"},
		{"no bunny.jsonc", guide, "```jsonc", "```", "code block of the type"},
		{"a different .env", guide, "SECRET_BACKUP_PASSPHRASE=$(openssl rand -hex 24)", "SECRET_BACKUP_PASSPHRASE=secret", ".env is not equal to the template sidecar"},
		{"a different template of .env", "templates/sidecar/env.template", "@localhost:5432", "@localhost:6432", ".env is not equal to the template sidecar"},
		{"no end of .env", guide, "\nEND\n", "\n", "the line END is missing"},
		{"no first query", guide, "bunny apps console -- psql", "bunny apps console -- echo psql", `"Check a standalone database"`},
		{"a different first deploy", readme, "\nbunny apps deploy\n", "\nbunny apps up\n", `does not understand "bunny apps up"`},
		{"no first query at the prompt", readme, "try `SELECT version();`", "try a query", "the first query is missing"},
		{"no TLS", readme, "sslmode=require", "sslmode=disable", `"Connect"`},
		{"no version of the query", guide, "The result includes PostgreSQL 19", "Look at the query", "version of a good query is missing"},
		{"no default of the days", readme, "| `BACKUP_DAYS` | `14` |", "| `BACKUP_DAYS` | None |", "the default of BACKUP_DAYS is missing"},
		{"two instances", readme, `"max": 1`, `"max": 2`, "not the simple form"},
		{"wrong certificate port", readme, `"public": 80`, `"public": 81`, "not the simple form"},
		{"no volume", readme, `/var/lib/postgresql", "size"`, `/data", "size"`, "not the simple form"},
		{"a password in the file", readme, `"SECRET_POSTGRES_PASSWORD" }`, `"secret" }`, "not the simple form"},
		{"one more setting", readme, `"SECRET_POSTGRES_PASSWORD" }`, `"SECRET_POSTGRES_PASSWORD", "ALLOWED_IPS": "" }`, "not the simple form"},
		{"a damaged file", readme, `"max": 1 }`, `"max": 1`, "not the simple form"},
		{"a different open template", "templates/standalone/external.template.jsonc", `"max": 1`, `"max": 2`, "not the simple form"},
		{"no password", readme, ` > .env)`, ` > password.txt)`, `"Configure the database"`},
		{"a fixed password", readme, "$(openssl rand -hex 24)", "secret", `"Configure the database"`},
		{"no standalone config", readme, "```jsonc", "```", "code block of the type"},
		{"backups stay off", guide, "<<END\nBACKUPS=on\n", "<<END\n", `"Turn on backups"`},
		{"no empty link", readme, "echo '{}' > .bunny/app.json", "true", `"Configure the database"`},
		{"a different setting for backups", guide, "S3_BUCKET=REPLACE", "S3_ZONE=REPLACE", `"Turn on backups"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := texts(t)
			edit(filepath.Join(repo, c.file), c.old, c.text)
			if _, err := Read(repo); err == nil || !strings.Contains(err.Error(), c.problem) {
				t.Errorf("got %v", err)
			}
		})
	}
}

// TestChangedCommand changes each command of the text a little. For example, "echo bunny apps
// deploy" ends with the code 0, but deploys nothing.
func TestChangedCommand(t *testing.T) {
	files := map[string]string{readme: string(must(os.ReadFile("../../../" + readme))), guide: string(must(os.ReadFile("../../../" + guide)))}
	inside := func(option string) func(string) string { // Before the command of the container.
		return func(s string) string {
			before, after, console := strings.Cut(s, " -- ")
			if console {
				after = " -- " + after
			}
			return before + " " + option + after
		}
	}
	add := func(before, after string) func(string) string {
		return func(s string) string { return before + s + after }
	}
	changes := []func(string) string{add("echo ", ""), add("true || ", ""), add(": ", ""), add("# ", ""), add("X=1 ", ""), add("-- ", ""),
		add("", `\`), add("", `\ `), add("", " \\\n--dry-run"), add("", " --dry\\\n-run"), add("", " --dry\\ \n  -run"),
		add("", " || true"), add("", "; true"), add("", " &"), add("", " >/dev/null"), add("", " # x"), add("", " x"),
		inside("--dry-run"), inside("--help"), inside("-o json"),
		func(s string) string { first, rest, _ := strings.Cut(s, " "); return first + " --help " + rest },
		func(s string) string { return strings.Replace(s, "&& ", "&& echo ", 1) }}
	for _, p := range slices.Concat([]part{queryPart, computerPart, templatePart, backupPart, zonePart, checkPart, connectPart, settingPart, secretPart, passwordPart}, startParts[Sidecar], startParts[Standalone]) {
		body := must(guidecmd.Find(files[p.file], p.file, p.section))
		for i, command := range must(p.commands(files[p.file])) {
			all := changes
			if words, shape := strings.Fields(command), strings.Fields(p.shapes[i]); slices.Contains(shape, "*") {
				for _, value := range []string{"--dry-run", "$(true)", "`true`", "a;b"} {
					all = append(slices.Clone(all), func(string) string {
						changed := slices.Clone(words)
						changed[slices.Index(shape, "*")] = value
						return strings.Join(changed, " ")
					})
				}
			}
			if folder, _ := guidecmd.Fits(p.shapes[i], command); folder != "" { // Each value is only in this one command.
				for _, value := range []string{"--dry-run", "$(true)", "a;b", "/srv/app", "~", "~/", "~/..", "~/../app", "app", folder + "/..", folder + "/app", folder + "2"} {
					all = append(slices.Clone(all), func(s string) string { return strings.Replace(s, folder, value, 1) })
				}
			}
			for _, change := range all {
				line := change(command)
				if line == command {
					continue
				}
				text := strings.Replace(files[p.file], body, strings.Replace(body, command+"\n", line+"\n", 1), 1)
				if text == files[p.file] {
					t.Fatalf("no change of %q", command)
				}
				if _, err := p.commands(text); err == nil {
					t.Errorf("%s, %q: accepts %q", p.file, p.section, line)
				}
			}
		}
	}
}

type rig struct {
	*testing.T
	Config
	home string
	out  *bytes.Buffer
}

func newRig(t *testing.T, mode string) *rig {
	t.Parallel()
	return serial(t, mode)
}

// serial is for a test that changes the setting of the regions.
func serial(t *testing.T, mode string) *rig {
	home := t.TempDir()
	r := &rig{T: t, home: home, out: &bytes.Buffer{}}
	cli := filepath.Join(home, "the cli") // Also the quotes in the command "bunny" must be correct.
	// With -race, each process sleeps one second at its end. The stand-in has no goroutines.
	must(0, program(cli, "#!/bin/sh\nGORACE=atexit_sleep_ms=0 STANDIN='"+home+"' exec '"+must(os.Executable())+"' \"$@\"\n"))
	must(0, os.WriteFile(filepath.Join(home, "mode"), []byte(mode), 0o600))
	r.Config = config(home)
	r.Log = r.out
	return r
}

func config(home string) Config {
	return Config{Dir: filepath.Join(home, "run"), Repo: must(filepath.Abs("../../..")), CLI: filepath.Join(home, "the cli"), Home: home, Profile: "test",
		Image: platform.PublicRepository + ":19.0-v2.rc1" + digest, PublicRegistry: "7", Region: platform.Regions[0].Apps,
		Templates: []string{Sidecar, Standalone}, Dial: dial(home), Time: Timing{Poll: 10 * time.Millisecond, Call: 30 * time.Second, Change: 30 * time.Second,
			Prompt: time.Minute, Query: time.Minute, Ready: time.Minute, Late: 100 * time.Millisecond, Gone: time.Minute, Work: 10 * time.Minute}}
}

func (r *rig) account() *account { return change(r.home, func(*account) {}) }

// clean proves that nothing is left, also no secret.
func (r *rig) clean() {
	r.Helper()
	a := r.account()
	if len(a.Apps) > 0 || len(a.Zones) > 0 {
		r.Errorf("left: %v, %v\n%s", a.Apps, a.Zones, r.out)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "private")); err == nil {
		r.Error("the folder with the secrets is still there")
	}
}

func (r *rig) summary() (s Summary) {
	r.Helper()
	must(0, json.Unmarshal(must(os.ReadFile(filepath.Join(r.Dir, "evidence", "summary.json"))), &s))
	return s
}

func TestPass(t *testing.T) {
	r := newRig(t, "")
	seen := map[string]bool{}
	r.Log = watch{r.out, func() { // All secrets that ever exist in a file.
		filepath.WalkDir(filepath.Join(r.Dir, "private"), func(path string, e fs.DirEntry, err error) error {
			if err == nil && strings.HasSuffix(path, ".env") {
				for name, value := range variables(path) {
					if name != "BACKUPS" && name != "S3_ENDPOINT" && name != "S3_BUCKET" && !strings.HasPrefix(value, "REPLACE_") && !strings.HasPrefix(value, "postgres://") {
						seen[value] = true
					}
				}
			}
			return nil
		})
	}}
	if _, err := Run(t.Context(), r.Config); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	r.clean()
	s := r.summary()
	side, alone := s.Apps[Sidecar], s.Apps[Standalone]
	if s.Region != r.Region || !strings.Contains(r.out.String(), "--region "+string(platform.Regions[0].Zone)+" ") {
		t.Errorf("the evidence has the region %q", s.Region)
	}
	if s.Result != "pass" || s.Cleanup != "complete" || s.Image != r.Image || s.CLI != fakeVersion || s.Sum != must(guides.Sum(r.Repo)) || side.Result != "pass" || alone.Result != "pass" ||
		side.FirstQuery <= 0 || side.FirstBackup < side.FirstQuery || side.OwnComputer != "" || alone.Days != "14" || len(s.Resources) != 4 ||
		alone.FirstQuery <= 0 || alone.OwnComputer != "pass" || alone.TLSWrite != "pass" || alone.OwnComputerTime < alone.FirstQuery || alone.FirstBackup < alone.OwnComputerTime {
		t.Errorf("got %+v", s)
	}
	addresses := map[string]string{}
	for _, x := range s.Resources {
		if x.Kind == platform.App {
			addresses[strings.TrimPrefix(x.Name, "mpg-qs-")[9:]] = x.Address
		}
	}
	if addresses[Sidecar] != "none" || addresses[Standalone] != publicHost {
		t.Errorf("got the addresses %q", addresses)
	}
	if n := slices.Index(r.account().Calls, "dial "+publicHost+":5432"); n < 0 {
		t.Error("nobody looked at the public address after the deletion")
	}
	// The live list reads its stand-in for this evidence, so both must have the same names.
	for _, name := range []string{"quickstart", "quickstart-standalone", "quickstart-secret-name"} {
		must(0, json.Unmarshal(must(os.ReadFile("../live/testdata/"+name+"/summary.json")), &Summary{}, json.RejectUnknownMembers(true)))
	}
	// Exactly the commands of the text, and only the name of the zone is different.
	for _, c := range []struct {
		app  *App
		want []string
	}{
		{side, []string{secretCheck, "grep REPLACE_ bunny.jsonc .env", "bunny apps deploy --container db", `\password app`, "bunny apps env push changed.env --container app"}},
		{alone, []string{"bunny apps deploy", "bunny apps console -- psql -U postgres -P pager=off -c 'select version()'", "bunny apps endpoints list",
			`psql "host=ADDRESS user=postgres dbname=postgres sslmode=require"`, "SELECT version();", "bunny apps env push changed.env --container db", "bunny apps env set BACKUP_DAYS 30 --container db", "bunny apps env push changed.env --container db"}},
	} {
		for _, line := range c.want {
			if !slices.Contains(c.app.Commands, line) {
				t.Errorf("%q is not in %q", line, c.app.Commands)
			}
		}
	}
	if !strings.Contains(strings.Join(side.Proofs, " "), "The user app logs in with the new password, and not with the old one.") {
		t.Errorf("got %q", side.Proofs)
	}
	if len(seen) < 6 {
		t.Errorf("the test saw only %d secrets", len(seen))
	}
	seen["key-"+strings.Repeat("0a1b", 8)] = true
	filepath.WalkDir(r.Dir, func(path string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			r.out.Write(must(os.ReadFile(path)))
		}
		return err
	})
	for secret := range seen {
		if strings.Contains(r.out.String(), secret) {
			t.Error("a secret is in the log or in a file")
		}
	}
	if !strings.Contains(r.out.String(), "<secret>") {
		t.Error("the stand-in showed no password, so this test proves nothing")
	}
}

// TestSetting has a different setting. The text has DE for the app and for the zone.
func TestSetting(t *testing.T) {
	old := platform.Regions
	t.Cleanup(func() { platform.Regions = old })
	platform.Regions = []platform.Region{{Apps: "XA", Zone: "XB"}}
	r := serial(t, "")
	r.Templates = []string{Standalone, SecretName}
	apps := map[string]bool{}
	r.Log = watch{r.out, func() {
		for _, app := range r.account().Apps {
			apps[app.Region] = true
		}
	}}
	if _, err := Run(t.Context(), r.Config); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	r.clean()
	zones := slices.Collect(maps.Values(r.account().Places))
	if s := r.summary(); !maps.Equal(apps, map[string]bool{"XA": true}) || !slices.Equal(zones, []string{"XB"}) || s.Region != "XA" || s.Result != "pass" {
		t.Errorf("apps in %v, zones in %q, and the evidence has %s in %q", apps, zones, s.Result, s.Region)
	}
	for _, region := range []platform.Place{"", "DE", old[0].Apps} {
		r := serial(t, "")
		r.Region = region
		if _, err := Run(t.Context(), r.Config); err == nil || !strings.Contains(err.Error(), "must be one of [XA]") || len(r.account().Calls) > 0 {
			t.Errorf("%q: got %v, with %q", region, err, r.account().Calls)
		}
	}
}

// watch calls look before each line of the log.
type watch struct {
	*bytes.Buffer
	look func()
}

func (w watch) Write(p []byte) (int, error) { w.look(); return w.Buffer.Write(p) }

// line gets each line of the log.
type line func(string)

func (l line) Write(p []byte) (int, error) { l(string(p)); return len(p), nil }

func TestRegistry(t *testing.T) {
	r := newRig(t, "")
	r.Templates = []string{Sidecar} // Only its file names a registry.
	image, registry := "", ""
	var second error
	r.Log = watch{r.out, func() {
		for _, x := range r.account().Apps {
			if image == "" { // Only one time.
				c := r.Config
				c.Log = &bytes.Buffer{}
				second = Cleanup(t.Context(), c)
			}
			image, registry = x.Image, x.Registry
		}
	}}
	if _, err := Run(t.Context(), r.Config); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if second == nil || !strings.Contains(second.Error(), "a different process") {
		t.Errorf("a cleanup during the run: got %v", second)
	}
	if r.clean(); image != r.Image || registry != "7" {
		t.Errorf("the app used %s with the registry %s", image, registry)
	}
	r.Dir, r.PublicRegistry = r.Dir+"2", "42"
	if _, err := Run(t.Context(), r.Config); err == nil || !strings.Contains(err.Error(), "without a login") {
		t.Errorf("a registry with a login: got %v", err)
	}
}

// TestRefused has everything that stops the run before its first change.
func TestRefused(t *testing.T) {
	r := newRig(t, "old")
	refused := func(what, problem string, change func(*Config)) {
		c := r.Config
		change(&c)
		if _, err := Run(t.Context(), c); err == nil || !strings.Contains(err.Error(), problem) {
			t.Errorf("%s: got %v", what, err)
		}
	}
	refused("an old CLI", `"0.22.0", and the text needs `+fakeVersion, func(*Config) {})
	refused("a changed text", "does not understand", func(c *Config) {
		c.Repo = texts(t)
		edit(filepath.Join(c.Repo, guide), "bunny apps deploy --container db", "bunny apps up")
	})
	refused("an unknown image", "needs the form", func(c *Config) { c.Image = "postgres:19" + digest })
	refused("a repository", "in a repository", func(c *Config) { c.Dir = filepath.Join(c.Repo, "run") })
	// The state folder can be a link into a repository, and the CLI looks for its settings above.
	repo, link := filepath.Join(r.home, "repo"), filepath.Join(r.home, "state")
	must(0, os.MkdirAll(filepath.Join(repo, ".git"), 0o700))
	must(0, os.MkdirAll(filepath.Join(repo, "sub"), 0o700))
	must(0, os.Symlink(filepath.Join(repo, "sub"), link))
	refused("a link into a repository", "in a repository", func(c *Config) { c.Dir = filepath.Join(link, "new", "run") })
	must(0, os.Symlink(filepath.Join(r.home, "nothing"), filepath.Join(r.home, "dead")))
	refused("a link to nothing", "leads to nothing", func(c *Config) { c.Dir = filepath.Join(r.home, "dead", "run") })
	must(0, os.MkdirAll(filepath.Join(r.home, "linked", ".bunny"), 0o700))
	refused("a linked app above", "has .bunny", func(c *Config) { c.Dir = filepath.Join(r.home, "linked", "run") })
	// A colon splits PATH, also if only the target of a link has it.
	must(0, os.Mkdir(filepath.Join(r.home, "a:b"), 0o700))
	must(0, os.Symlink(filepath.Join(r.home, "a:b"), filepath.Join(r.home, "plain")))
	refused("a colon", "must not have a colon", func(c *Config) { c.Dir = filepath.Join(r.home, "new:1", "run") })
	refused("a link to a colon", "must not have a colon", func(c *Config) { c.Dir = filepath.Join(r.home, "plain", "run") })
	if left := must(os.ReadDir(filepath.Join(repo, "sub"))); len(left) > 0 {
		t.Error("a refused run wrote into the repository")
	}
	for _, call := range r.account().Calls {
		if call != "--version" {
			t.Errorf("a refused run started %q", call)
		}
	}
}

// TestTextChanges changes the README during the run, so nobody knows which text passed.
func TestTextChanges(t *testing.T) {
	r := newRig(t, "")
	r.Repo, r.Templates = texts(t), []string{Standalone}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t", "commit", "-q", "--allow-empty", "-m", "t"}} {
		must(exec.Command("git", append([]string{"-C", r.Repo}, args...)...).Output())
	}
	path := filepath.Join(r.Repo, readme)
	text := must(os.ReadFile(path))
	r.Log = watch{r.out, func() {
		if len(r.account().Apps) > 0 {
			must(0, os.WriteFile(path, append(text, "new\n"...), 0o600))
		}
	}}
	if _, err := Run(t.Context(), r.Config); err == nil || !strings.Contains(err.Error(), "the text changed during the run") || r.summary().Result != "fail" {
		t.Errorf("got %v", err)
	}
	r.clean()
}

// TestLiteralFolder has a run with the name of a pattern. It must not touch the run that fits it.
func TestLiteralFolder(t *testing.T) {
	r := newRig(t, "")
	r.Dir, r.Templates = filepath.Join(r.home, "run[1]"), []string{Standalone}
	const text = `"image": "bunnyway/magic-postgres:foreign"`
	foreign := filepath.Join(r.home, "run1", "private", Standalone, "my-db")
	must(0, os.MkdirAll(foreign, 0o700))
	for _, name := range []string{"bunny.jsonc", ".env"} {
		must(0, os.WriteFile(filepath.Join(foreign, name), []byte(text), 0o600))
	}
	if _, err := Run(t.Context(), r.Config); err != nil {
		t.Errorf("%v\n%s", err, r.out)
	}
	for _, name := range []string{"bunny.jsonc", ".env"} {
		if got := string(must(os.ReadFile(filepath.Join(foreign, name)))); got != text {
			t.Errorf("the run changed %s of a different run: %s", name, got)
		}
	}
	r.clean()
}

// cleanup is for a test that starts only one part of a run, without a ledger on the disk.
func (r *run) cleanup(ctx context.Context) error {
	return r.session().CleanupWith(ctx, func() error { return nil })
}

// TestDeployFolder changes the commands after the check of the text. A deploy in a linked folder
// changes the app of this link.
func TestDeployFolder(t *testing.T) {
	for _, c := range []struct{ name, line, problem string }{
		{"a foreign folder", `cd "$HOME/../../../foreign"`, "the current folder is"},
		{"a linked app", `echo '{"id": "id-foreign"}' > .bunny/app.json`, "does not have an empty link"},
		{"no .bunny", "rm -r .bunny", "does not have an empty link"},
		{"a dead link .bunny", "rm -r .bunny && ln -s nothing .bunny", "does not have an empty link"},
		{"a link .bunny", "mv .bunny ../other && ln -s ../other .bunny", "does not have an empty link"},
		{"a link to the new folder", "ln -s ~/my-db ~/link && cd ~/link", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, "")
			must(0, os.MkdirAll(filepath.Join(r.home, "foreign", ".bunny"), 0o700))
			must(0, os.MkdirAll(r.Dir, 0o700))
			text := must(Read(r.Repo))
			lines := text.start[Standalone]
			text.start[Standalone] = slices.Insert(lines, slices.Index(lines, "bunny apps deploy"), c.line)
			x := &run{Config: r.Config, text: text, book: Ledger{Run: "0123abcd", Profile: "test"}}
			must(0, x.command())
			err := x.template(t.Context(), Standalone, &App{})
			if c.problem == "" && err != nil || c.problem != "" && (err == nil || !strings.Contains(err.Error(), c.problem)) {
				t.Errorf("got %v\n%s", err, r.out)
			}
			if started := slices.Contains(r.account().Calls, "apps deploy"); started != (c.problem == "") {
				t.Errorf("deploy started: %v", started)
			}
			// The cleanup waits for each app in the ledger, also for one that was never created.
			if known := slices.ContainsFunc(x.book.Resources, func(x *Resource) bool { return x.Kind == platform.App }); known != (c.problem == "") {
				t.Errorf("the ledger has an app: %v", known)
			}
			must(0, x.cleanup(t.Context()))
			r.clean()
		})
	}
}

// TestWrongSecret damages one line of .env. The CLI would send the name of the secret, so the
// check of the README must name it before the deploy.
func TestWrongSecret(t *testing.T) {
	for _, c := range []struct{ name, old, text, wrong string }{
		{"no line", "SECRET_BACKUP_PASSPHRASE=$(openssl rand -hex 24)\n", "", "SECRET_BACKUP_PASSPHRASE"},
		{"a wrong name", "SECRET_S3_SECRET_KEY=", "SECRET_S3_SECRT_KEY=", "SECRET_S3_SECRET_KEY"},
		{"no value", "=REPLACE_S3_SECRET_KEY", "=", "SECRET_S3_SECRET_KEY"},
		{"an open quote", "=REPLACE_S3_SECRET_KEY", `="REPLACE_S3_SECRET_KEY`, "SECRET_S3_SECRET_KEY"},
		{"a space", "=REPLACE_S3_SECRET_KEY", "= REPLACE_S3_SECRET_KEY", "SECRET_S3_SECRET_KEY"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, "")
			must(0, os.MkdirAll(r.Dir, 0o700))
			text := must(Read(r.Repo))
			write := &text.start[Sidecar][0]
			if !strings.Contains(*write, c.old) {
				t.Fatalf("%q is not in %q", c.old, *write)
			}
			*write = strings.Replace(*write, c.old, c.text, 1)
			x := &run{Config: r.Config, text: text, book: Ledger{Run: "0123abcd", Profile: "test"}}
			must(0, x.command())
			if err := x.template(t.Context(), Sidecar, &App{}); err == nil || !strings.Contains(err.Error(), `shows "WRONG: `+c.wrong+`\n"`) {
				t.Errorf("got %v\n%s", err, r.out)
			}
			if slices.Contains(r.account().Calls, "apps deploy --container db") {
				t.Error("the deploy started")
			}
			must(0, x.cleanup(t.Context()))
			r.clean()
		})
	}
}

// TestPaste pastes the commands for .env into a shell, which continues after an error. They must
// not change a file that already exists.
func TestPaste(t *testing.T) {
	for _, app := range []string{Sidecar, Standalone} {
		paste(t, must(Read("../../..")).start[app][0]+"\n")
	}
	// If password generation fails, setup must stop before it writes a credential.
	home := t.TempDir()
	cmd := exec.Command("bash")
	cmd.Dir, cmd.Env = home, []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader("openssl() { return 1; }\n" + must(Read("../../..")).start[Standalone][0] + "\n")
	if cmd.Run() == nil {
		t.Fatal("setup succeeded after password generation failed")
	}
	if _, err := os.Stat(filepath.Join(home, "my-db", ".bunny", "app.json")); err != nil {
		t.Fatal("setup did not reach password generation", err)
	}
	if _, err := os.Stat(filepath.Join(home, "my-db", ".env")); !os.IsNotExist(err) {
		t.Error("expected no password file after password generation failed", err)
	}
}

func paste(t *testing.T, block string) {
	for name, before := range map[string]string{
		"the folder exists": "mkdir ~/my-db; echo mine >~/my-db/.env\n",
		"cd fails":          "cd() { return 1; }\n",
		"no home folder":    "HOME=/dev/null\n",
	} {
		home := t.TempDir()
		here := filepath.Join(home, "here")
		must(0, os.Mkdir(here, 0o700))
		must(0, os.WriteFile(filepath.Join(here, ".env"), []byte("mine\n"), 0o600))
		cmd := exec.Command("bash")
		cmd.Dir, cmd.Env = here, []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
		cmd.Stdin = strings.NewReader(before + block)
		out, _ := cmd.CombinedOutput()
		for _, path := range []string{filepath.Join(here, ".env"), filepath.Join(home, "my-db", ".env"), filepath.Join(here, "bunny.jsonc"), filepath.Join(home, "my-db", "bunny.jsonc")} {
			if got, err := os.ReadFile(path); err == nil && string(got) != "mine\n" {
				t.Errorf("%s: %s changed\n%s", name, path, out)
			}
		}
	}
}

func TestSecretName(t *testing.T) {
	r := newRig(t, "")
	r.Templates = []string{SecretName}
	if _, err := Run(t.Context(), r.Config); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	r.clean()
	s := r.summary()
	a := s.Apps[SecretName]
	if s.Result != "pass" || s.Cleanup != "complete" || a.Result != "pass" || a.Refusal != "MP105" ||
		len(s.Resources) != 1 || s.Resources[0].Address != "none" || s.Resources[0].State != base.Gone {
		t.Errorf("got %+v", s)
	}
	if err := Cleanup(t.Context(), r.Config); err != nil {
		t.Fatal(err)
	}
}

func TestFailure(t *testing.T) {
	for _, c := range []struct{ name, mode, template, problem string }{
		{"wrong image", "wrong digest", Standalone, "does not match the requested digest"},
		{"no TLS", "no TLS", Standalone, "does not show TLS"},
		{"create fails", "no table", Standalone, "cannot create a table"},
		{"wrong insert result", "wrong row", Standalone, "did not return the inserted row"},
		{"secret name changed", "other password", SecretName, "does not have the secret name"},
		{"public refusal", "public", SecretName, "no proof that the app has no endpoint"},
		{"missing refusal", "no MP105", SecretName, "must show REFUSED MP105"},
		{"no exit", "no exit", SecretName, "must show REFUSED MP105"},
		{"server starts", "postgres starts", SecretName, "PostgreSQL accepts connections"},
		{"database starts", "MP201", SecretName, "log shows MP201"},
		{"database creation", "MP202", SecretName, "log shows MP202"},
		{"password generation", "MP601", SecretName, "log shows MP601"},
		{"password in log", "value in log", SecretName, "log shows a password"},
		{"connection in log", "connection in log", SecretName, "log shows a password"},
		{"full log", "full log", SecretName, "answer is full"},
		{"dry run", "fail:apps deploy --dry-run", Sidecar, `"bunny apps deploy --dry-run" ended with the code 1`},
		{"no end of the dry run", "no-dry-run", Sidecar, `does not show "Dry run complete"`},
		{"deploy", "fail:apps deploy", Standalone, `"bunny apps deploy" ended with the code 1`},
		{"zone", "fail:storage zones create", Standalone, "ended with the code 1"},
		{"push", "fail:apps env push", Sidecar, "--dry-run\" ended with the code 1"},
		{"deploy of the sidecar", "fail:apps deploy --container", Sidecar, `"bunny apps deploy --container db" ended with the code 1`},
		{"backups", "fail:apps env push", Standalone, `"bunny apps env push changed.env --container db" ended with the code 1`},
		{"no query", "slow", Standalone, "no good query in 2s"},
		{"backups before the change", "backups before", Standalone, "no status without backups in 2s"},
		{"a new database", "data lost", Standalone, "no row from before the backups in 2s"},
		{"no number of days", "no-days", Standalone, "not the default of 14 days"},
		{"time limit", "slow", Standalone, "stop"},
		{"public app", "public", Sidecar, "no proof that the app has no endpoint"},
		{"pull zone", "pull zone", Sidecar, "no proof that it has no pull zone"},
		{"app in a different region", "app elsewhere", Standalone, "the app can run in a different region"},
		{"volume in a different region", "volume elsewhere", Standalone, "a volume is in a different region"},
		{"instance in a different region", "app runs elsewhere", Standalone, "the app runs in a different region"},
		{"no instance of the app", "no instance", Standalone, "shows no instance of the app"},
		{"no region of the instance", "no location", Sidecar, "does not name the region of the pod"},
		{"no region of the volume", "volume without a location", Sidecar, "does not name the region of the volume"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.mode)
			r.Templates = []string{c.template}
			if c.name == "time limit" {
				r.Time.Work = 5 * time.Second
			} else if c.mode == "slow" {
				r.Time.Query = 2 * time.Second
			}
			if slices.Contains([]string{"no MP105", "no exit", "full log", "backups before", "data lost", "no instance", "no location", "volume without a location"}, c.mode) {
				r.Time.Ready = 2 * time.Second
			}
			if _, err := Run(t.Context(), r.Config); err == nil || !strings.Contains(err.Error(), c.problem) {
				t.Errorf("got %v\n%s", err, r.out)
			}
			if c.template == SecretName {
				for _, value := range []string{"SECRET_POSTGRES_PASSWORD", "postgres://postgres:unexpected"} {
					if strings.Contains(r.out.String()+string(must(json.Marshal(r.summary()))), value) {
						t.Error("the log or evidence shows the password")
					}
				}
			}
			if s := r.summary(); s.Result != "fail" || s.Cleanup != "complete" || s.Apps[c.template].Result != "fail" {
				t.Errorf("got %+v", s)
			}
			r.clean()
		})
	}
}

// TestClosedImage has an image that is closed by default, or that does not answer a query. Only the step for the own computer fails.
func TestClosedImage(t *testing.T) {
	for mode, problem := range map[string]string{"closed": "no login and first query from the own computer", "no answer": "no login and first query from the own computer", "no address": "no public address with the port 5432"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t, mode)
			r.Templates, r.Time.Ready = []string{Standalone}, 3*time.Second
			if _, err := Run(t.Context(), r.Config); err == nil || !strings.Contains(err.Error(), `README.md, "Connect": `+problem) {
				t.Errorf("got %v\n%s", err, r.out)
			}
			s := r.summary()
			a := s.Apps[Standalone]
			if a.Result != "fail" || a.FirstQuery <= 0 || a.OwnComputer != "fail" || a.OwnComputerTime < a.FirstQuery || !slices.Contains(a.Commands, "bunny apps console -- psql -U postgres -P pager=off -c 'select version()'") {
				t.Errorf("got %+v", a)
			}
			// Without the address, nobody can prove that it is closed.
			if want := map[string]string{"closed": "complete", "no answer": "complete", "no address": "incomplete"}[mode]; s.Cleanup != want {
				t.Errorf("the cleanup is %s, and not %s", s.Cleanup, want)
			}
			// The live runner repeats the cleanup. This must not hide the missing proof.
			if err := Cleanup(t.Context(), r.Config); (err == nil) != (mode != "no address") {
				t.Errorf("the second cleanup: got %v", err)
			}
			r.clean()
		})
	}
}

func TestInterruption(t *testing.T) {
	r := newRig(t, "wait")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		defer cancel()
		for t.Context().Err() == nil {
			if _, err := os.Stat(filepath.Join(r.home, "deployed")); err == nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	if _, err := Run(ctx, r.Config); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Errorf("got %v", err)
	}
	if s := r.summary(); s.Result != "fail" || s.Cleanup != "complete" {
		t.Errorf("got %+v", s)
	}
	r.clean()
}

// TestCleanup removes what a killed run left, and does not end well while something is left.
func TestCleanup(t *testing.T) {
	r := newRig(t, "left")
	const name = "mpg-qs-0123abcd-sidecar"
	change(r.home, func(a *account) {
		a.Apps["id-1"], a.Zones[name] = &fakeApp{ID: "id-1", Name: name}, "key"
	})
	must(0, os.MkdirAll(filepath.Join(r.Dir, "private", Sidecar), 0o700))
	must(0, os.WriteFile(filepath.Join(r.Dir, "ledger.json"), []byte(`{"run": "0123abcd", "profile": "test", "resources": [
		{"kind": "zone", "name": "`+name+`", "began": "2026-12-26T10:00:00Z", "gone": false},
		{"kind": "app", "name": "`+name+`", "began": "2026-12-26T10:00:00Z", "gone": false}]}`), 0o600))
	limit := r.Time.Gone
	r.Time.Gone = 300 * time.Millisecond
	if err := Cleanup(t.Context(), r.Config); err == nil || !strings.Contains(err.Error(), "NOT REMOVED: app") {
		t.Errorf("got %v", err)
	}
	must(0, os.Remove(filepath.Join(r.home, "mode")))
	r.Time.Gone = limit
	if err := Cleanup(t.Context(), r.Config); err != nil {
		t.Errorf("%v\n%s", err, r.out)
	}
	r.clean()
}

// TestNotProvenCleanup has an account that does not prove the end. The run fails, and the ledger
// stays open for the next cleanup.
func TestNotProvenCleanup(t *testing.T) {
	const twice, other = "more than one app or zone has this name", "the name and the ID do not belong together"
	for _, c := range []struct {
		mode, kind, problem, app string
		left                     []string // The IDs after the cleanup, without the name of the app. The run made "id-" and 126.
	}{
		// The run stops before it makes the zone. In the other cases, the stand-in keeps the zone while an app is there.
		{"second app", "app", twice, "fail", []string{"app id-", "app second-"}},
		{"second app is first", "app", twice, "fail", []string{"app first-", "app id-"}},
		{"second zone", "zone", twice, "fail", []string{"zone 126", "zone 133"}},
		{"second zone is first", "zone", twice, "fail", []string{"zone 126", "zone 132"}},
		{"new app", "app", other, "pass", []string{"app new-", "zone 126"}},
		{"left", "app", "no proof that it is gone", "pass", []string{"app id-", "zone 126"}},
		{"zone stays", "zone", "no proof that it is gone", "pass", []string{"zone 126"}},
		{"volume stays", "app", "the volume still exists", "pass", nil},
		{"address stays", "app", "the public address still answers", "pass", nil},
		{"no network", "app", "nobody could look at the public address", "pass", nil},
		{"404 for a different app", "app", "the platform does not say that the app is gone", "pass", nil},
		{"404 with a different title", "app", "the platform does not say that the app is gone", "pass", nil},
		// The deletion has no good answer, and did nothing.
		{"fail:apps delete", "app", "no proof that it is gone", "pass", []string{"app id-", "zone 126"}},
		{"fail:storage zones delete", "zone", "no proof that it is gone", "pass", []string{"zone 126"}},
	} {
		t.Run(c.mode, func(t *testing.T) {
			r := newRig(t, c.mode)
			r.Templates = []string{Standalone}
			limit := r.Time.Gone
			r.Time.Gone = 100 * time.Millisecond
			_, err := Run(t.Context(), r.Config)
			s := r.summary()
			if len(s.Resources) == 0 {
				t.Fatalf("the ledger is empty: %v", err)
			}
			name := s.Resources[0].Name // The app and the zone have the same name.
			lost := "NOT REMOVED: " + c.kind + " " + name
			if err == nil || !strings.Contains(err.Error(), lost) {
				t.Errorf("got %v\n%s", err, r.out)
			}
			if s.Result != "fail" || s.Cleanup != "incomplete" || s.Apps[Standalone].Result != c.app {
				t.Errorf("got %+v", s)
			}
			// On a slow computer, the limit can end after the deletion. Then only the next cleanup sees the reason.
			if err := Cleanup(t.Context(), r.Config); err == nil || !strings.Contains(err.Error(), lost) || !strings.Contains(err.Error(), c.problem) {
				t.Errorf("got %v\n%s", err, r.out)
			}
			var left []string
			a := r.account()
			for id := range a.Apps {
				left = append(left, "app "+strings.TrimSuffix(id, name))
			}
			for zone := range a.Zones {
				left = append(left, "zone "+zoneID(zone))
			}
			if slices.Sort(left); !slices.Equal(left, c.left) {
				t.Errorf("%q are left, and not %q", left, c.left)
			}
			if t.Failed() { // The last cleanup would only wait for its long limit.
				return
			}
			// A person removes the app or the zone that is not from the run.
			change(r.home, func(a *account) {
				maps.DeleteFunc(a.Zones, func(zone, _ string) bool { return zone != name })
				maps.DeleteFunc(a.Apps, func(id string, _ *fakeApp) bool { return id != "id-"+name })
			})
			must(0, os.Remove(filepath.Join(r.home, "mode")))
			r.Time.Gone = limit
			if err := Cleanup(t.Context(), r.Config); err != nil {
				t.Errorf("%v\n%s", err, r.out)
			}
			r.clean()
		})
	}
}

// TestLostAnswers has commands without an answer. A lost creation fails the run, and never repeats.
// A lost deletion does not fail it: the proof is the three looks after the last deletion, and not
// the answer. A deletion repeats only if the resource is still there. TestNotProvenCleanup has the
// deletions that never work.
func TestLostAnswers(t *testing.T) {
	zoneLooks, appLooks := []string{"storage zones list"}, []string{"apps list", "api GET /mc/apps/id-", "apps volumes list --id id-"}
	for _, c := range []struct {
		// With "lose" and "hang", the command works. With "once", only the second one works. A command
		// that hangs reaches the limit of the tool, so it has no exit code.
		mode, command, problem string
		times                  int
		looks                  []string
	}{
		{"lose", "storage zones create", `--force" ended with the code 1`, 1, nil},
		{"lose", "apps deploy", `"bunny apps deploy" ended with the code 1`, 1, nil},
		{"lose", "storage zones delete", "", 1, zoneLooks},
		{"lose", "apps delete", "", 1, appLooks},
		{"fail once", "storage zones delete", "", 2, zoneLooks},
		{"fail once", "apps delete", "", 2, appLooks},
		{"hang", "storage zones create", `--force" did not end normally`, 1, nil},
		{"hang", "apps deploy", `"bunny apps deploy" did not end normally`, 1, nil},
		{"hang", "storage zones delete", "", 1, zoneLooks},
		{"hang", "apps delete", "", 1, appLooks},
		{"hang once", "storage zones delete", "", 2, zoneLooks},
		{"hang once", "apps delete", "", 2, appLooks},
	} {
		t.Run(c.mode+":"+c.command, func(t *testing.T) {
			r := newRig(t, c.mode+":"+c.command)
			r.Templates = []string{Standalone}
			if strings.HasPrefix(c.mode, "hang") {
				r.Time.Call, r.Time.Change = 10*time.Second, 10*time.Second
			}
			result := map[bool]string{true: "pass", false: "fail"}[c.problem == ""]
			if _, err := Run(t.Context(), r.Config); (err == nil) != (c.problem == "") || err != nil && !strings.Contains(err.Error(), c.problem) {
				t.Errorf("got %v\n%s", err, r.out)
			}
			if s := r.summary(); s.Result != result || s.Cleanup != "complete" {
				t.Errorf("got %+v", s)
			}
			parts := strings.Split(strings.Join(r.account().Calls, " \n")+" ", c.command+" ")
			if len(parts) != c.times+1 {
				t.Errorf("%q started %d times, and not %d", c.command, len(parts)-1, c.times)
			}
			for _, look := range c.looks {
				if n := strings.Count(parts[len(parts)-1], look); n < 3 {
					t.Errorf("%q after the last deletion: %d times", look, n)
				}
			}
			r.clean()
		})
	}
}

// TestKilled kills the process of the tool after the deploy, and before its answer. A different
// process then removes everything, only with the files on the disk.
func TestKilled(t *testing.T) {
	r := newRig(t, "kill")
	tool := exec.Command(must(os.Executable()))
	tool.Env = append(os.Environ(), "QUICKSTART_TOOL="+r.home)
	out, _ := tool.CombinedOutput()
	if by, ok := tool.ProcessState.Sys().(syscall.WaitStatus); !ok || by.Signal() != syscall.SIGKILL {
		t.Fatalf("the tool ended with %v\n%s", tool.ProcessState, out)
	}
	a := r.account()
	if _, err := os.Stat(filepath.Join(r.Dir, "private")); err != nil || len(a.Apps) != 1 || len(a.Zones) != 1 {
		t.Fatalf("the kill left %v, %v, %v", a.Apps, a.Zones, err)
	}
	if err := Cleanup(t.Context(), r.Config); err != nil {
		t.Errorf("%v\n%s", err, r.out)
	}
	for _, call := range r.account().Calls[len(a.Calls):] {
		if strings.Contains(call, "create") || strings.Contains(call, "deploy") {
			t.Errorf("the cleanup started %q", call)
		}
	}
	r.clean()
}

// answers changes what the stand-in says.
type answers struct {
	base.CLI
	change func(command string, reply *base.Reply)
}

func (a answers) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	reply, err := a.CLI.Run(ctx, dir, args)
	a.change(strings.Join(args, " "), &reply)
	return reply, err
}

// opened is a run with one app and one zone. change can change each answer to a command of the base.
func opened(r *rig, change func(command string, reply *base.Reply)) *run {
	const name = "mpg-qs-0123abcd-sidecar"
	began := time.Now()
	must(0, os.Mkdir(r.Dir, 0o700))
	x := &run{Config: r.Config, book: Ledger{Run: "0123abcd", Profile: "test", Resources: []*Resource{
		{base.Resource{Kind: platform.Zone, Name: name, State: base.Owned, ID: zoneID(name), Began: began}, ""},
		{base.Resource{Kind: platform.App, Name: name, State: base.Owned, ID: "id-" + name, Volume: "v-id-" + name, Began: began}, "none"}}}}
	s := x.session()
	s.CLI = answers{s.CLI, change}
	r.fill(func(a *account) { a.Apps["id-"+name], a.Zones[name] = &fakeApp{ID: "id-" + name, Name: name}, "key" })
	return x
}

func (r *rig) fill(do func(*account)) { change(r.home, do) }

// TestWrongAnswers changes one answer during a cleanup. The cleanup must not end well, and must not
// delete what it does not know.
func TestWrongAnswers(t *testing.T) {
	const noDelete, noZone = "apps delete", "storage zones delete"
	for _, c := range []struct {
		name, command, old, text string // Without old, the text is the complete answer.
		code                     int    // The new exit code, or -1.
		problem, never           string
	}{
		{"the ID has a different name", "apps list", `"name":"mpg-qs-0123abcd-sidecar"`, `"name":"other"`, -1, "do not belong together", noDelete},
		{"an option as an ID", "storage zones list", `"Id":123`, `"Id":"--force"`, -1, "the ID does not have the known form", noZone},
		{"a list with an error", "apps list", "", "", 1, "ended with the code 1", noDelete},
		{"no list of the volumes", "apps volumes list", "[", `{"error":[`, -1, "does not have the known form", noDelete},
		{"an unknown volume", "apps volumes list", "postgres-data", "other", -1, "a volume that is not planned", noDelete},
		{"a different volume", "apps volumes list", `"id":"v-`, `"id":"w-`, -1, "a volume that is not planned", noDelete},
		{"404 with the code 0", "api GET", "", "", 0, "does not say that the app is gone", ""},
		{"a different status", "api GET", "", `{"status":500,"error":{"title":"Not Found","status":404,"instance":"/v3/apps/id-mpg-qs-0123abcd-sidecar"}}`, -1, "does not say that the app is gone", ""},
		{"a different status of the error", "api GET", "", `{"status":404,"error":{"title":"Not Found","status":500,"instance":"/v3/apps/id-mpg-qs-0123abcd-sidecar"}}`, -1, "does not say that the app is gone", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, "")
			r.Time.Gone = 300 * time.Millisecond
			x := opened(r, func(command string, reply *base.Reply) {
				if !strings.HasPrefix(command, c.command) {
					return
				}
				if c.old != "" {
					reply.Out = bytes.Replace(reply.Out, []byte(c.old), []byte(c.text), 1)
				} else if c.text != "" {
					reply.Out = []byte(c.text)
				}
				if c.code >= 0 {
					reply.Code = c.code
				}
			})
			if err := x.cleanup(t.Context()); err == nil || !strings.Contains(err.Error(), c.problem) {
				t.Errorf("got %v\n%s", err, r.out)
			}
			if c.never != "" && slices.ContainsFunc(r.account().Calls, func(call string) bool { return strings.HasPrefix(call, c.never) }) {
				t.Errorf("%q started", c.never)
			}
		})
	}
	t.Run("a secret in a command", func(t *testing.T) {
		r := newRig(t, "")
		r.Time.Gone = 300 * time.Millisecond
		x := opened(r, func(string, *base.Reply) {})
		x.hide("id-mpg-qs-0123abcd-sidecar")
		if err := x.cleanup(t.Context()); err == nil || !strings.Contains(err.Error(), "a secret must not be in a command") {
			t.Errorf("got %v", err)
		}
	})
	t.Run("a deletion that hangs", func(t *testing.T) { // The stand-in ends it after a minute.
		r, began := newRig(t, "hang:apps delete"), time.Now()
		r.Time.Change = time.Second
		x := opened(r, func(string, *base.Reply) {})
		if err := x.cleanup(t.Context()); err != nil || time.Since(began) > 40*time.Second {
			t.Errorf("got %v after %s", err, time.Since(began))
		}
		r.clean()
	})
	t.Run("the third deletion loses its answer", func(t *testing.T) {
		r, tries := newRig(t, ""), 0
		x := opened(r, func(command string, reply *base.Reply) {
			if strings.HasPrefix(command, "apps delete") {
				reply.Code = 1
			}
		})
		s := x.session()
		permit := s.Permit
		s.Permit = func(dir string, args []string) error { // The first two deletions do nothing.
			if strings.HasPrefix(strings.Join(args, " "), "apps delete") {
				if tries++; tries < 3 {
					return errors.New("no answer")
				}
			}
			return permit(dir, args)
		}
		if err := x.cleanup(t.Context()); err != nil || tries != 3 {
			t.Errorf("%d deletions: %v", tries, err)
		}
		r.clean()
	})
	t.Run("a bad look between good ones", func(t *testing.T) {
		r, looks := newRig(t, ""), 0
		x := opened(r, func(command string, reply *base.Reply) {
			if strings.HasPrefix(command, "api GET") {
				if looks++; looks == 3 {
					reply.Code = 0
				}
			}
		})
		if err := x.cleanup(t.Context()); err != nil || looks != 6 {
			t.Errorf("%d looks, and not 6: %v", looks, err)
		}
		r.clean()
	})
	t.Run("a late app", func(t *testing.T) {
		r, lists := newRig(t, ""), 0
		r.Time.Late = time.Minute
		x := opened(r, func(command string, reply *base.Reply) {
			if strings.HasPrefix(command, "apps list") {
				if lists++; lists <= 5 {
					reply.Out = []byte("[]")
				}
			}
		})
		x.book.Resources[1].ID, x.book.Resources[1].State = "", base.Creating
		if err := x.cleanup(t.Context()); err != nil {
			t.Errorf("%v\n%s", err, r.out)
		}
		r.clean()
	})
}

// TestStoppedCleanup stops a cleanup before its first command. It must still remove everything.
func TestStoppedCleanup(t *testing.T) {
	r := newRig(t, "")
	x := opened(r, func(string, *base.Reply) {})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := x.cleanup(ctx); err != nil {
		t.Errorf("%v\n%s", err, r.out)
	}
	r.clean()
}

// TestCleanupDuringDownload starts a cleanup before the run creates something. If it ends well, the
// run still creates an app after it.
func TestCleanupDuringDownload(t *testing.T) {
	r := newRig(t, "")
	r.Templates = []string{Standalone}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var tried bool
	var second error
	r.Log = line(func(text string) {
		if strings.Contains(text, "# Download psql") {
			c := r.Config
			c.Log = &bytes.Buffer{}
			tried, second = true, Cleanup(t.Context(), c)
			cancel()
		}
	})
	if _, err := Run(ctx, r.Config); err == nil {
		t.Error("the run passed without psql")
	}
	if !tried || second == nil || !strings.Contains(second.Error(), "a different process") {
		t.Errorf("tried: %v, got %v", tried, second)
	}
	r.clean()
}

// TestWrongZone changes the answer after the creation of the zone.
func TestWrongZone(t *testing.T) {
	const name = "mpg-qs-0123abcd-sidecar"
	for _, c := range []struct{ name, old, text, problem string }{
		{"good", "", "", ""},
		{"a different region", `"Region":"` + string(platform.Regions[0].Zone) + `"`, `"Region":"XX"`, "the zone has a different region"},
		{"no zone", `"Id":123`, `"Id":124`, "the zone is not in the list"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, lists := newRig(t, ""), 0
			x := opened(r, func(command string, reply *base.Reply) {
				if strings.HasPrefix(command, "storage zones list") {
					if lists++; lists == 3 { // The name is free, the ID is known, and now the proof.
						reply.Out = bytes.ReplaceAll(reply.Out, []byte(c.old), []byte(c.text))
					}
				}
			})
			r.fill(func(a *account) { clear(a.Zones); clear(a.Apps) })
			x.book.Resources, x.text = nil, must(Read(r.Repo))
			p := &person{run: x, app: &App{}, home: filepath.Join(x.private(), Sidecar), dir: r.Repo}
			must(0, errors.Join(os.MkdirAll(p.home, 0o700), x.command()))
			if _, err := p.newZone(t.Context(), name); (err == nil) != (c.problem == "") || err != nil && !strings.Contains(err.Error(), c.problem) {
				t.Errorf("got %v\n%s", err, r.out)
			}
			if !strings.Contains(string(must(os.ReadFile(filepath.Join(r.Dir, "ledger.json")))), `"id": "123"`) {
				t.Error("the ID of the zone is not on the disk")
			}
		})
	}
}

// TestPermitted has commands that no moment of the run permits, and a deletion before the cleanup.
func TestPermitted(t *testing.T) {
	r := newRig(t, "")
	x := opened(r, func(string, *base.Reply) {})
	try := func(command string) error {
		return x.session().Change(t.Context(), base.EmptyDir, time.Minute, append(strings.Fields(command), "--profile", "test", "--output", "json"))
	}
	const deletion = "apps delete --id id-mpg-qs-0123abcd-sidecar --force"
	for _, command := range []string{deletion, "storage zones delete 123 --force", "apps deploy", "apps volumes list --id foreign", "apps undeploy --id id-mpg-qs-0123abcd-sidecar --force"} {
		if err := try(command); err == nil || !strings.Contains(err.Error(), "not permitted") {
			t.Errorf("%s: got %v", command, err)
		}
	}
	x.session().Closing = true
	for _, command := range []string{"apps delete --id foreign --force", "storage zones delete 1 --force"} {
		if err := try(command); err == nil || !strings.Contains(err.Error(), "not permitted") {
			t.Errorf("%s: got %v", command, err)
		}
	}
	if n := len(r.account().Calls); n > 0 {
		t.Errorf("%d commands started", n)
	}
	if err := try(deletion); err != nil {
		t.Error(err)
	}
}

// TestSecretInEvidence has a status that shows a secret.
func TestSecretInEvidence(t *testing.T) {
	r := newRig(t, "secret in the status")
	r.Templates = []string{Sidecar}
	if _, err := Run(t.Context(), r.Config); err == nil || !strings.Contains(err.Error(), "a secret is in the evidence") {
		t.Errorf("got %v\n%s", err, r.out)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "evidence", "summary.json")); err == nil {
		t.Error("the evidence is saved")
	}
	r.clean()
}

// TestPanic stops the script after the deploy. The run must fail, and must clean up.
func TestPanic(t *testing.T) {
	r := newRig(t, "")
	r.Templates = []string{Standalone}
	stopped := false
	r.Log = watch{r.out, func() {
		if !stopped && len(r.account().Apps) > 0 {
			stopped = true
			panic("planted")
		}
	}}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("no panic")
			}
		}()
		Run(t.Context(), r.Config)
	}()
	if s := r.summary(); s.Result != "fail" || s.Cleanup != "complete" || !strings.Contains(strings.Join(s.Problems, " "), "the test did not end") {
		t.Errorf("got %+v", s)
	}
	r.clean()
}

// TestOldRuns cleans up runs of an older build, which has no folder "empty". It wrote the ledgers in
// testdata/old: never write them again.
func TestOldRuns(t *testing.T) {
	for _, name := range []string{"open", "closed"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "")
			text := must(os.ReadFile(filepath.Join("testdata", "old", name, "ledger.json")))
			must(0, os.Mkdir(r.Dir, 0o700))
			must(0, os.WriteFile(filepath.Join(r.Dir, "ledger.json"), text, 0o600))
			var book Ledger
			must(0, json.Unmarshal(text, &book))
			change(r.home, func(a *account) {
				for _, x := range book.Resources {
					switch {
					case name == "closed":
					case x.Kind == platform.Zone:
						a.Zones[x.Name] = "key"
					default:
						a.Apps["id-"+x.Name] = &fakeApp{ID: "id-" + x.Name, Name: x.Name}
					}
				}
			})
			if err := Cleanup(t.Context(), r.Config); err != nil {
				t.Errorf("%v\n%s", err, r.out)
			}
			r.clean()
			must(0, json.Unmarshal(must(os.ReadFile(filepath.Join(r.Dir, "ledger.json"))), &book))
			for _, x := range book.Resources {
				if x.State != base.Gone {
					t.Errorf("%s %s is %s in the ledger", x.Kind, x.Name, x.State)
				}
			}
			calls := r.account().Calls
			if name == "closed" && (!bytes.Equal(must(os.ReadFile(filepath.Join(r.Dir, "ledger.json"))), text) || !slices.Equal(calls, []string{"--version"})) {
				t.Errorf("the form of a closed run changed, or it got the commands %q", calls)
			}
			// A second process, a different profile, and a different version of the CLI change nothing.
			must(0, os.WriteFile(filepath.Join(r.Dir, "ledger.json"), text, 0o600))
			lock := must(os.Open(filepath.Join(r.Dir, "lock")))
			defer lock.Close()
			must(0, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
			busy := Cleanup(t.Context(), r.Config)
			must(0, syscall.Flock(int(lock.Fd()), syscall.LOCK_UN))
			c := r.Config
			c.Profile = "other"
			foreign := Cleanup(t.Context(), c)
			must(0, os.WriteFile(filepath.Join(r.home, "mode"), []byte("old"), 0o600))
			old := Cleanup(t.Context(), r.Config)
			c = r.Config
			c.Dir = "run"
			relative := Cleanup(t.Context(), c)
			for want, err := range map[string]error{"an absolute path": relative, "a different process": busy, "a different profile": foreign, "does not have the version": old} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s: got %v", want, err)
				}
			}
		})
	}
}

// TestForeignLedger proves that a cleanup deletes only what its run can make.
func TestForeignLedger(t *testing.T) {
	r := newRig(t, "")
	const own = "mpg-qs-0123abcd-sidecar"
	change(r.home, func(a *account) {
		for id, name := range map[string]string{"id-1": "production", "id-2": "mpg-qs-ffffffff-sidecar"} {
			a.Apps[id], a.Zones[name] = &fakeApp{ID: id, Name: name}, "key"
		}
	})
	must(0, os.MkdirAll(r.Dir, 0o700))
	const began = `"began": "2026-12-26T10:00:00Z", "gone": false`
	for name, resource := range map[string]string{
		"a foreign app":             `{"kind": "app", "name": "production", ` + began + `}`,
		"a foreign zone":            `{"kind": "zone", "name": "production", ` + began + `}`,
		"an app of a different run": `{"kind": "app", "name": "mpg-qs-ffffffff-sidecar", ` + began + `}`,
		"a foreign ID":              `{"kind": "app", "name": "` + own + `", "id": "id-1", ` + began + `}`,
		"an option as an ID":        `{"kind": "app", "name": "` + own + `", "id": "--id", ` + began + `}`,
		"an unknown address":        `{"kind": "app", "name": "` + own + `", "id": "id-9", "address": "example.com", ` + began + `}`,
		"an unknown kind":           `{"kind": "volume", "name": "` + own + `", ` + began + `}`,
	} {
		c := r.Config
		c.Time.Gone = 100 * time.Millisecond
		must(0, os.WriteFile(filepath.Join(r.Dir, "ledger.json"), []byte(`{"run": "0123abcd", "profile": "test", "resources": [`+resource+`]}`), 0o600))
		if err := Cleanup(t.Context(), c); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	a := r.account()
	for _, call := range a.Calls {
		if strings.Contains(call, "delete") {
			t.Errorf("the cleanup started %q", call)
		}
	}
	if len(a.Apps) != 2 || len(a.Zones) != 2 {
		t.Errorf("a foreign resource is gone: %v, %v", a.Apps, a.Zones)
	}
}

// TestTakenName stops before the creation, so the cleanup never gets a foreign resource.
func TestTakenName(t *testing.T) {
	r := newRig(t, "")
	change(r.home, func(a *account) { a.Zones["mpg-qs-0123abcd-sidecar"] = "key" })
	must(0, os.MkdirAll(r.Dir, 0o700))
	x := &run{Config: r.Config, book: Ledger{Run: "0123abcd", Profile: "test"}}
	if _, err := x.begin(t.Context(), "zone", "mpg-qs-0123abcd-sidecar"); err == nil || len(x.book.Resources) > 0 {
		t.Errorf("got %v and %v", err, x.book.Resources)
	}
}
