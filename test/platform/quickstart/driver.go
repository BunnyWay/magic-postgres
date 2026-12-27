package quickstart

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Config is what the operator selects. It has no field for a secret.
type Config struct {
	// Dir is the folder of this run. It must not exist, and must not be in a repository.
	Dir, Repo string
	// CLI must have the version that the README names.
	CLI, Home, Profile string
	// Image is the image on Docker Hub, and PublicRegistry is Docker Hub without a login.
	Image, PublicRegistry string
	Region                string
	Templates             []string
	Log                   io.Writer
	Time                  Timing
	// Dial connects to a public address after the deletion of its app. Only tests set it.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// Timing has the limits. Only tests change them.
type Timing struct {
	Poll, Call, Change, Prompt time.Duration
	// Query only stops a run that hangs. The README gives five minutes as a target, and not as a promise.
	Query, Ready time.Duration
	// Late is how long an app can appear after a creation without an answer.
	Late, Gone time.Duration
}

// Normal is for a real run.
var Normal = Timing{Poll: 2 * time.Second, Call: time.Minute, Change: 5 * time.Minute, Prompt: 30 * time.Second,
	Query: 15 * time.Minute, Ready: 10 * time.Minute, Late: 15 * time.Minute, Gone: 10 * time.Minute}

// The app beside the database is a web client for PostgreSQL. It has psql, and uses DATABASE_URL.
const (
	appImage  = "docker.io/sosedoff/pgweb"
	appTag    = "latest"
	appDigest = "a5256d416e2e8b92d69a4459058e3eca33a9f075d8325491644411d0bc3bd70b"
)

// This computer needs no psql: the name "psql" of the text starts the one of this image.
const psqlImage = "postgres:19-trixie"

// Resource is an app or a zone of this run. Its name is on the disk before its creation.
type Resource struct {
	Kind   platform.Kind `json:"kind"`
	Name   string        `json:"name"`
	Began  time.Time     `json:"began"`
	ID     string        `json:"id,omitzero"`
	Volume string        `json:"volume,omitzero"`
	// Address is the public address of an app, or "none". It is empty if nobody could read it.
	Address string `json:"address,omitzero"`
	Gone    bool   `json:"gone"`
}

// Ledger is enough for a cleanup by a different process. It has no secret.
type Ledger struct {
	// Run is random, and each name has it.
	Run       string      `json:"run"`
	Profile   string      `json:"profile"`
	Resources []*Resource `json:"resources"`
}

// App is the result of one template.
type App struct {
	Result string `json:"result"`
	// Both times begin with the first command of the text.
	FirstQuery  float64 `json:"first_query_s,omitzero"`
	FirstBackup float64 `json:"first_backup_s,omitzero"`
	// The connection from this computer, through the public address. Only the standalone app has it.
	OwnComputer     string  `json:"own_computer,omitzero"`
	OwnComputerTime float64 `json:"own_computer_s,omitzero"`
	// Deletion is the line of the status before each change of a setting.
	Deletion string `json:"deletion,omitzero"`
	Days     string `json:"deletion_days,omitzero"`
	// Commands are the ones of the text that passed.
	Commands []string `json:"commands"`
	Proofs   []string `json:"proofs"`
}

// Summary is the evidence.
type Summary struct {
	Result string `json:"result"`
	Image  string `json:"image"`
	CLI    string `json:"cli_version"`
	Wanted string `json:"readme_cli_version"`
	// Sum is the one of the files with the text.
	Sum         string          `json:"text_sha256"`
	Revision    string          `json:"revision"`
	Uncommitted bool            `json:"uncommitted_changes"`
	Began       time.Time       `json:"began"`
	Ended       time.Time       `json:"ended"`
	Apps        map[string]*App `json:"apps"`
	Cleanup     string          `json:"cleanup"`
	Resources   []*Resource     `json:"resources"`
	Problems    []string        `json:"problems,omitzero"`
	NotProven   []string        `json:"not_proven"`
}

type run struct {
	Config
	text    *Text
	book    Ledger
	secrets []string
}

// Run does the quick start one time with each template, and always the cleanup. The end of
// ctx stops the test, but not the cleanup.
func Run(ctx context.Context, c Config) (s Summary, err error) {
	r := &run{Config: c, book: Ledger{Run: random(4), Profile: c.Profile}}
	if (platform.Spec{Image: c.Image}).Digest() == "" {
		return s, errors.New("the image needs the form " + platform.ImageForm)
	}
	switch {
	case !number.MatchString(c.PublicRegistry):
		return s, errors.New("the registry needs a number")
	case c.Profile == "" || c.Region == "" || len(c.Templates) == 0:
		return s, errors.New("the run needs a profile, a region, and a template")
	case !filepath.IsAbs(c.CLI) || !filepath.IsAbs(c.Home) || !filepath.IsAbs(c.Repo):
		return s, errors.New("the CLI, the home folder and the repository need absolute paths")
	}
	for _, name := range c.Templates {
		if startParts[name] == nil {
			return s, fmt.Errorf("the template %q is unknown", name)
		}
	}
	sum, err := Sum(c.Repo)
	if err != nil {
		return s, err
	}
	if r.text, err = Read(c.Repo); err != nil {
		return s, err
	}
	if r.Dir, err = outside(c.Dir); err != nil {
		return s, err
	}
	s = Summary{Image: c.Image, Wanted: r.text.CLI, Sum: sum, Began: time.Now().UTC(), Apps: map[string]*App{}, Cleanup: "nothing was created",
		NotProven: []string{"The time of a person who reads the text, and fills in the values of the guide.", "The steps to install the CLI and psql, and to add a registry.",
			"The sections \"The image\" and \"The volume\" of the guide, and the steps with a copied template.",
			"A restore of the backup of the standalone app. The row from before is only read in the running database.",
			"The registry that the CLI selects for the standalone app. Only the sidecar names the public one."}}
	// All of this is before the first change.
	if s.CLI, err = r.version(ctx); err != nil {
		return s, err
	}
	if s.CLI != s.Wanted {
		return s, fmt.Errorf("the CLI has the version %q, and the text needs %s. Nothing started", s.CLI, s.Wanted)
	}
	if err := r.noCredential(ctx); err != nil {
		return s, err
	}
	if s.Revision, s.Uncommitted, err = revision(ctx, c.Repo); err != nil {
		return s, err
	}
	if err := errors.Join(os.MkdirAll(filepath.Dir(r.Dir), 0o700), os.Mkdir(r.Dir, 0o700)); err != nil {
		return s, err
	}
	unlock, err := r.lock()
	if err != nil {
		return s, err
	}
	defer unlock()
	if err := errors.Join(r.save(), r.command(), r.client(ctx)); err != nil {
		return s, err
	}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("the script stopped: %v", p)
		}
		left := r.cleanup(ctx)
		if s.Cleanup = "complete"; left != nil {
			s.Cleanup = "incomplete"
		}
		err = errors.Join(err, left)
		if now, bad := Sum(c.Repo); bad != nil || now != sum {
			err = errors.Join(err, errors.New("the text changed during the run"))
		}
		if s.Result, s.Ended, s.Resources = "pass", time.Now().UTC(), r.book.Resources; err != nil {
			s.Result, s.Problems = "fail", strings.Split(r.redact(err.Error()), "\n")
		}
		text, bad := json.Marshal(s, jsontext.WithIndent("  "), json.Deterministic(true))
		if bad == nil && r.redact(string(text)) != string(text) {
			bad = errors.New("a secret is in the evidence, so it is not saved")
		}
		if bad == nil {
			bad = errors.Join(os.Mkdir(filepath.Join(r.Dir, "evidence"), 0o700), os.WriteFile(filepath.Join(r.Dir, "evidence", "summary.json"), append(text, '\n'), 0o600))
		}
		err = errors.Join(err, bad)
	}()
	var problems []error
	for _, name := range c.Templates {
		a := &App{Result: "fail", Commands: []string{}, Proofs: []string{}}
		s.Apps[name] = a
		if err := r.template(ctx, name, a); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
			continue
		}
		a.Result = "pass"
	}
	return s, errors.Join(problems...)
}

var number = regexp.MustCompile(`^[0-9]{1,18}\z`)

// outside returns the real folder of the run, without links. It refuses a folder in a repository,
// because the run writes secrets there for a short time. It also refuses one below settings of the
// CLI: the CLI looks in the folders above too, and could change a foreign app.
func outside(dir string) (string, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", errors.New("the folder of the run needs an absolute path")
	}
	// The last folders do not exist yet.
	there, rest := dir, ""
	for {
		if _, err := os.Lstat(there); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		there, rest = filepath.Dir(there), filepath.Join(filepath.Base(there), rest)
	}
	there, err := filepath.EvalSymlinks(there)
	if err != nil {
		return "", errors.New("the folder of the run has a link that leads to nothing")
	}
	for up := there; ; up = filepath.Dir(up) {
		for _, name := range []string{".git", ".env", ".bunny", "bunny.jsonc"} {
			if _, err := os.Lstat(filepath.Join(up, name)); !errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("the folder of the run must not be in a repository, or below settings of the CLI: %s has %s", up, name)
			}
		}
		if up == filepath.Dir(up) {
			dir = filepath.Join(there, rest)
			if strings.Contains(dir, ":") {
				return "", fmt.Errorf("the folder of the run must not have a colon, because it is in PATH: %s", dir)
			}
			return dir, nil
		}
	}
}

func revision(ctx context.Context, repo string) (string, bool, error) {
	head, err := exec.CommandContext(ctx, "git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", false, errors.New("the revision of the repository is unknown")
	}
	changes, err := exec.CommandContext(ctx, "git", "-C", repo, "status", "--porcelain").Output()
	return strings.TrimSpace(string(head)), len(changes) > 0, err
}

// lock stops a cleanup during the run, and a second cleanup.
func (r *run) lock() (func(), error) {
	f, err := os.OpenFile(filepath.Join(r.Dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("a different process uses this run")
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN) // A child between fork and exec has the file too.
		f.Close()
	}, nil
}

func (r *run) save() error {
	text, err := json.Marshal(r.book, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	path := filepath.Join(r.Dir, "ledger.json")
	return errors.Join(os.WriteFile(path+".new", append(text, '\n'), 0o600), os.Rename(path+".new", path))
}

// private has all files with secrets, and is the home folder of the commands.
func (r *run) private() string { return filepath.Join(r.Dir, "private") }

func random(bytes int) string {
	b := make([]byte, bytes)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (r *run) secret() string {
	s := random(24)
	r.secrets = append(r.secrets, s)
	return s
}

func (r *run) redact(text string) string {
	for _, s := range r.secrets {
		text = strings.ReplaceAll(text, s, "<secret>")
	}
	return text
}

func (r *run) log(format string, args ...any) {
	text := strings.TrimRight(r.redact(fmt.Sprintf(format, args...)), "\n")
	fmt.Fprintf(r.Log, "%s %s\n", time.Now().UTC().Format(time.TimeOnly), text)
}

// The commands ----------------------------------------------------------------

// command makes the name "bunny" for the text. It starts the given CLI, with its login and
// its account. The text stays as it is.
func (r *run) command() error {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	text := "#!/bin/sh\nexport HOME=" + quote(r.Home) + "\nexec " + quote(r.CLI) + " --profile " + quote(r.Profile) + " \"$@\"\n"
	// The time limit is for an address that does not answer. A killed command leaves its container.
	psql := "#!/bin/sh\nexec docker run --rm -it -e PGCONNECT_TIMEOUT=10 " + psqlImage + " psql \"$@\"\n"
	bin := filepath.Join(r.Dir, "path")
	return errors.Join(os.Mkdir(bin, 0o700), os.WriteFile(filepath.Join(bin, "bunny"), []byte(text), 0o700), os.WriteFile(filepath.Join(bin, "psql"), []byte(psql), 0o700))
}

// client downloads psql before the first change, so the time of the download does not count.
func (r *run) client(ctx context.Context) error {
	if !slices.Contains(r.Templates, Standalone) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, r.Time.Change)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "pull", "-q", psqlImage)
	cmd.WaitDelay = time.Second
	group(cmd)
	if cmd.Run() != nil {
		return errors.New("Docker cannot download " + psqlImage + ", which has psql. Nothing started")
	}
	return nil
}

// environment has no variable of the caller except PATH, so the CLI sees no API key.
func (r *run) environment(home string) []string {
	return []string{"HOME=" + home, "PATH=" + filepath.Join(r.Dir, "path") + ":" + os.Getenv("PATH"), "NO_COLOR=1", "TERM=xterm", "LC_ALL=C.UTF-8"}
}

// read starts the CLI for a command that is not in the text. It returns only stdout.
func (r *run) read(ctx context.Context, args ...string) (out []byte, code int, err error) {
	ctx, cancel := context.WithTimeout(ctx, r.Time.Call)
	defer cancel()
	if args[0] != "--version" {
		args = append(args, "--profile", r.Profile, "--output", "json")
	}
	r.log("bunny %s", strings.Join(args, " "))
	cmd := exec.CommandContext(ctx, r.CLI, args...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = "/", r.environment(r.Home), time.Second
	group(cmd)
	out, err = cmd.Output()
	if e, ok := errors.AsType[*exec.ExitError](err); ok && e.Exited() {
		return out, e.ExitCode(), nil
	}
	if err != nil {
		err = fmt.Errorf("bunny %s did not end normally", args[0])
	}
	return out, 0, err
}

// group stops a command together with its children. Ctrl-C does not reach it.
func group(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}

func (r *run) version(ctx context.Context) (string, error) {
	out, code, err := r.read(ctx, "--version")
	words := strings.Fields(string(out))
	if err != nil || code != 0 || len(words) == 0 {
		return "", errors.New("the CLI does not show its version")
	}
	return words[0], nil
}

// noCredential proves that the pull of the image uses no login.
func (r *run) noCredential(ctx context.Context) error {
	out, _, err := r.read(ctx, "apps", "registries", "list")
	if err != nil {
		return err
	}
	var list []struct {
		ID     int64   `json:"id"`
		Host   string  `json:"hostname"`
		User   *string `json:"username"`
		Public bool    `json:"public"`
	}
	if json.Unmarshal(out, &list) != nil {
		return errors.New("the list of the registries is not readable")
	}
	for _, x := range list {
		if strconv.FormatInt(x.ID, 10) == r.PublicRegistry && x.Public && x.User == nil && x.Host == "docker.io" {
			return nil
		}
	}
	return errors.New("the image needs the registry of Docker Hub without a login. Nothing started")
}

var errTwice = errors.New("more than one app or zone has this name. A person must look at it")

// find returns the ID of a resource in the complete list, or nothing. With two of the same name,
// nobody knows which one is from this run, so it selects none.
func (r *run) find(ctx context.Context, x *Resource) (string, error) {
	op, args := platform.ListApps, []string{"apps", "list"}
	if x.Kind == platform.Zone {
		op, args = platform.ListZones, []string{"storage", "zones", "list"}
	}
	out, code, err := r.read(ctx, args...)
	if err != nil || code != 0 {
		return "", errors.Join(err, errors.New("the list of the account is not readable"))
	}
	list, err := platform.ParseList(op, out)
	if err != nil {
		return "", err
	}
	found := ""
	for _, y := range list {
		if y.Name == x.Name || x.ID != "" && y.ID == x.ID {
			if y.Name != x.Name || x.ID != "" && y.ID != x.ID {
				return "", fmt.Errorf("%s: the name and the ID do not belong together. A person must look at it", x.Name)
			}
			if found != "" {
				return "", fmt.Errorf("%s: %w", x.Name, errTwice)
			}
			found = y.ID
		}
	}
	return found, nil
}

func (r *run) volumes(ctx context.Context, x *Resource) (ids []string, err error) {
	out, code, err := r.read(ctx, "apps", "volumes", "list", "--id", x.ID)
	var list []struct {
		ID string `json:"id"`
	}
	if err != nil || code != 0 || json.Unmarshal(out, &list) != nil || list == nil {
		return nil, errors.Join(err, errors.New("the list of the volumes is not readable"))
	}
	for _, v := range list {
		ids = append(ids, v.ID)
	}
	return ids, nil
}

// address reads the public address of an app. An endpoint without one is an error, and "none" is
// an app without an endpoint.
func (r *run) address(ctx context.Context, x *Resource) error {
	out, code, err := r.read(ctx, "apps", "endpoints", "list", "--id", x.ID)
	var list []struct {
		Host string `json:"host"`
	}
	if err != nil || code != 0 || json.Unmarshal(out, &list) != nil || list == nil {
		return errors.Join(err, errors.New("the list of the endpoints is not readable"))
	}
	if len(list) == 0 {
		x.Address = "none"
		return r.save()
	}
	m := publicAddress.FindStringSubmatch(list[0].Host)
	if len(list) > 1 || m == nil {
		return errors.New("the app does not have exactly one public address with the port 5432")
	}
	x.Address = m[1]
	return r.save()
}

// until looks again until look is true. The error is the one of the last look. A second resource
// with the same name does not go away, so it stops at once.
func (r *run) until(ctx context.Context, limit time.Duration, what string, look func() (bool, error)) error {
	for end := time.Now().Add(limit); ; {
		ok, err := look()
		if ok && err == nil {
			return nil
		}
		if errors.Is(err, errTwice) {
			return err
		}
		if ctx.Err() != nil {
			return fmt.Errorf("stopped during the wait for %s", what)
		}
		if time.Now().After(end) {
			return errors.Join(fmt.Errorf("no %s in %s", what, limit.Round(time.Second)), err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(r.Time.Poll):
		}
	}
}

// One template ----------------------------------------------------------------

// person is the shell of a customer: one home folder, and one current folder.
type person struct {
	*run
	app       *App
	home, dir string
}

// result is the end of one command of the text.
type result struct {
	out  string
	code int
}

// try does one command of the text exactly as it is, in the current folder.
func (p *person) try(ctx context.Context, line string, limit time.Duration, hidden bool) (result, error) {
	if ctx.Err() != nil {
		return result{}, errors.New("stopped before " + line)
	}
	// A stop does not cut a change that started.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	folder := filepath.Join(p.home, ".folder")
	cmd := exec.CommandContext(ctx, "bash", "-c", line+"\ncode=$?\npwd >\"$FOLDER\"\nexit $code")
	var out bytes.Buffer
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = p.dir, append(p.environment(p.home), "FOLDER="+folder), &out, &out, time.Second
	group(cmd)
	err := cmd.Run()
	text := strings.ReplaceAll(escape.ReplaceAllString(out.String(), ""), "\r", "\n")
	shown := text
	if hidden {
		shown = "(the output can have a secret)"
	}
	p.log("$ %s\n%s", line, shown)
	if e, ok := errors.AsType[*exec.ExitError](err); ok && e.Exited() {
		return result{text, e.ExitCode()}, nil
	}
	if err != nil {
		return result{}, fmt.Errorf("%q did not end normally", line)
	}
	if now, err := os.ReadFile(folder); err == nil {
		p.dir = strings.TrimSpace(string(now))
	}
	return result{out: text}, nil
}

func (p *person) passed(line string) {
	if !slices.Contains(p.app.Commands, line) {
		p.app.Commands = append(p.app.Commands, line)
	}
}

// must does one command of the text. A person stops at a failed command, and so does the script.
func (p *person) must(ctx context.Context, line string, hidden bool) (string, error) {
	got, err := p.try(ctx, line, p.Time.Change, hidden)
	if err != nil {
		return "", err
	}
	if got.code != 0 {
		return "", fmt.Errorf("%q ended with the code %d", line, got.code)
	}
	p.passed(line)
	return got.out, nil
}

func (p *person) all(ctx context.Context, lines ...string) error {
	for _, line := range lines {
		if _, err := p.must(ctx, line, false); err != nil {
			return err
		}
	}
	return nil
}

// begin proves that the name is free, and writes it on the disk before the creation. So each
// name in the ledger belongs to this run.
func (r *run) begin(ctx context.Context, kind platform.Kind, name string) (*Resource, error) {
	x := &Resource{Kind: kind, Name: name}
	if id, err := r.find(ctx, x); err != nil {
		return nil, err
	} else if id != "" {
		return nil, fmt.Errorf("a different %s already has the name %s", kind, name)
	}
	x.Began = time.Now().UTC()
	r.book.Resources = append(r.book.Resources, x)
	return x, r.save()
}

func (r *run) created(ctx context.Context, x *Resource) error {
	return r.until(ctx, r.Time.Ready, "sign of "+x.Name, func() (_ bool, err error) {
		if x.ID, err = r.find(ctx, x); err != nil || x.ID == "" {
			return false, err
		}
		if x.Kind == platform.App {
			ids, err := r.volumes(ctx, x)
			if err != nil || len(ids) != 1 {
				return false, errors.Join(err, fmt.Errorf("the app has %d volumes, and not one", len(ids)))
			}
			x.Volume = ids[0]
		}
		return true, r.save()
	})
}

func (r *run) template(ctx context.Context, name string, a *App) error {
	r.log("# The template %s", name)
	p := &person{run: r, app: a, home: filepath.Join(r.private(), name), dir: r.Repo}
	if err := os.MkdirAll(p.home, 0o700); err != nil {
		return err
	}
	resource := r.book.name(name)
	if name == Standalone {
		return p.standalone(ctx, resource)
	}
	values, err := p.newZone(ctx, resource)
	if err != nil {
		return err
	}
	maps.Copy(values, map[string]string{"REPLACE_APP_NAME": resource, "REPLACE_REGION": r.Region, "REPLACE_SIZE_GB": "1",
		"REPLACE_DOCKERHUB_REGISTRY_ID": r.PublicRegistry, "REPLACE_POSTGRES_PASSWORD": r.secret(), "REPLACE_BACKUP_PASSPHRASE": r.secret(),
		"REPLACE_APP_IMAGE": appImage, "REPLACE_APP_TAG": appTag, "REPLACE_APP_DIGEST": appDigest, "REPLACE_APP_REGISTRY_ID": r.PublicRegistry})
	began := time.Now()
	x, secrets, err := p.deploy(ctx, name, resource, p.text.check[1], values)
	if err != nil {
		return err
	}
	if err := p.protected(ctx, began); err != nil {
		return err
	}
	if err := errors.Join(p.address(ctx, x), os.Remove(filepath.Join(p.dir, ".env"))); err != nil { // The guide says: then delete .env.
		return err
	}
	if x.Address != "none" {
		return errors.New("the app of the guide has a public endpoint")
	}
	return p.connect(ctx, secrets["SECRET_DATABASE_URL"])
}

// standalone does the quick start of the README, and then turns the backups on with the guide.
func (p *person) standalone(ctx context.Context, resource string) error {
	began := time.Now()
	x, secrets, err := p.deploy(ctx, Standalone, resource, p.text.query[0], nil)
	if err != nil {
		return err
	}
	password := secrets["SECRET_POSTGRES_PASSWORD"]
	err = p.ownComputer(ctx, x, password)
	p.app.OwnComputer, p.app.OwnComputerTime = "pass", seconds(began)
	if err != nil {
		p.app.OwnComputer = "fail"
		return fmt.Errorf("%s, %q: %w", readme, computerPart.section, err)
	}
	row, err := p.before(ctx)
	if err != nil {
		return err
	}
	folder := p.dir
	values, err := p.newZone(ctx, resource)
	if err != nil {
		return err
	}
	p.dir = folder
	if err := p.all(ctx, p.text.backup[0]); err != nil {
		return err
	}
	file := filepath.Join(p.dir, "changed.env")
	defer os.Remove(file)
	if _, err := p.complete(file, "", values); err != nil {
		return err
	}
	if err := errors.Join(onlyMine(file), p.all(ctx, p.text.backup[1]), os.Remove(file)); err != nil {
		return err
	}
	if err := p.protected(ctx, began); err != nil {
		return err
	}
	if err := p.sql(ctx, "row from before the backups", "select run from before_backups", row); err != nil {
		return err
	}
	p.app.Proofs = append(p.app.Proofs, "The status showed first that backups are off. After the steps of the guide, there is a backup, and a row from before is still there.")
	return p.settings(ctx, password)
}

// The status of a database without backups.
var backupsOff = regexp.MustCompile(`(?m)^Protection\s+Backups are off\.`)

// before proves that the database has no backups, and writes a row. An empty new database cannot
// have this row after the change.
func (p *person) before(ctx context.Context) (row string, err error) {
	if err := p.until(ctx, p.Time.Ready, "status without backups", func() (bool, error) {
		got, err := p.try(ctx, p.text.check[0], p.Time.Call, false)
		return err == nil && got.code == 0 && backupsOff.MatchString(got.out), err
	}); err != nil {
		return "", err
	}
	n, err := strconv.ParseUint(p.book.Run, 16, 32)
	if err != nil {
		return "", err
	}
	row = strconv.FormatUint(1<<32+n, 10)
	return row, p.sql(ctx, "row before the backups", "create table if not exists before_backups as select "+row+" as run", "")
}

// sql is not from the text: it is the first query of the README with different SQL.
func (p *person) sql(ctx context.Context, what, sql, want string) error {
	line := strings.Replace(p.text.query[0], "select version()", sql, 1)
	return p.until(ctx, p.Time.Ready, what, func() (bool, error) {
		got, err := p.try(ctx, line, p.Time.Call, false)
		return err == nil && got.code == 0 && strings.Contains(got.out, want), err
	})
}

var publicAddress = regexp.MustCompile(`\b((?:[0-9]{1,3}\.){3}[0-9]{1,3}):5432\b`)

// ownComputer connects from this computer to the public address, with the address and the
// password that the commands show.
func (p *person) ownComputer(ctx context.Context, x *Resource, password string) error {
	list, show, connect := p.text.computer[0], p.text.computer[1], p.text.computer[2]
	if err := p.until(ctx, p.Time.Ready, "public address with the port 5432", func() (bool, error) {
		got, err := p.try(ctx, list, p.Time.Call, false)
		m := publicAddress.FindStringSubmatch(got.out)
		if err != nil || got.code != 0 || m == nil {
			return false, err
		}
		x.Address = m[1]
		return true, p.save()
	}); err != nil {
		return err
	}
	p.passed(list)
	if out, err := p.must(ctx, show, true); err != nil {
		return err
	} else if strings.TrimSpace(out) != "SECRET_POSTGRES_PASSWORD="+password {
		return fmt.Errorf("%q does not show only the password", show)
	}
	if err := p.until(ctx, p.Time.Ready, "login from the own computer", func() (ok bool, err error) {
		err = p.console(ctx, strings.Replace(connect, "ADDRESS", x.Address, 1), func(t *terminal) error { ok, err = t.answer(password); return err })
		return ok, err
	}); err != nil {
		return err
	}
	p.passed(connect)
	return nil
}

// newZone makes the zone with the commands of the guide. It says: choose your own name.
func (p *person) newZone(ctx context.Context, name string) (map[string]string, error) {
	words := strings.Fields(p.text.zone[0])
	example := words[slices.Index(words, "create")+1]
	if !strings.Contains(p.text.zone[1], " "+example+" ") {
		return nil, fmt.Errorf("%s, %q: the two commands have different names", guide, zonePart.section)
	}
	line := func(i int) string { return strings.Replace(p.text.zone[i], " "+example+" ", " "+name+" ", 1) }
	x, err := p.begin(ctx, platform.Zone, name)
	if err != nil {
		return nil, err
	}
	p.dir = p.home
	defer func() { p.dir = p.Repo }()
	if _, err := p.must(ctx, line(0), true); err != nil {
		return nil, err
	}
	if err := p.created(ctx, x); err != nil {
		return nil, err
	}
	out, err := p.must(ctx, line(1), true)
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for value, label := range p.text.labels {
		m := regexp.MustCompile(`(?m)^[\s|│]*` + regexp.QuoteMeta(label) + `[\s|│:]+(\S+)`).FindStringSubmatch(out)
		if m == nil {
			return nil, fmt.Errorf("the CLI does not show %q of the zone", label)
		}
		values[value] = m[1]
	}
	p.secrets = append(p.secrets, values["REPLACE_S3_SECRET_KEY"])
	return values, nil
}

// complete writes the image and the values into a file, as a person does. It returns the secrets
// of the file.
func (p *person) complete(path, image string, values map[string]string) (map[string]string, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	full, err := fill(string(text), image, values)
	if err != nil {
		return nil, err
	}
	if strings.Contains(full, "BACKUP_DAYS") {
		return nil, errors.New("the text sets BACKUP_DAYS, so the run cannot show the default")
	}
	secrets := map[string]string{}
	for _, m := range secretLine.FindAllStringSubmatch(full, -1) {
		secrets[m[1]] = m[2]
		p.secrets = append(p.secrets, m[2])
	}
	return secrets, os.WriteFile(path, []byte(full), 0o600)
}

// onlyMine proves that nobody else can read a file with secrets.
func onlyMine(path string) error {
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		return fmt.Errorf("%s does not have the mode 600", filepath.Base(path))
	}
	return nil
}

// deploy does the steps to write the files and to deploy, and then the first query. It returns the
// secrets of .env.
func (p *person) deploy(ctx context.Context, name, resource, query string, values map[string]string) (*Resource, map[string]string, error) {
	lines := p.text.start[name]
	deploy := slices.IndexFunc(lines, func(s string) bool {
		return strings.HasPrefix(s, "bunny apps deploy") && !strings.Contains(s, "--dry-run")
	})
	// The first command makes the files. In the guide, a person then fills them in.
	const check = 1
	began := time.Now()
	if err := p.all(ctx, lines[:check]...); err != nil {
		return nil, nil, err
	}
	// Read proved that all commands of the section use this folder.
	chosen, ok := fits(startParts[name][0].shapes[0], lines[0])
	if !ok || chosen == "" {
		return nil, nil, fmt.Errorf("%q names no folder", lines[0])
	}
	folder := filepath.Join(p.home, strings.TrimPrefix(chosen, "~/"))
	config, env := filepath.Join(folder, "bunny.jsonc"), filepath.Join(folder, ".env")
	if name == Sidecar { // The guide says: save this.
		if err := os.WriteFile(config, []byte(p.text.Config), 0o600); err != nil {
			return nil, nil, err
		}
	} else if err := example(config, resource, p.Region); err != nil {
		return nil, nil, err
	}
	if _, err := p.complete(config, p.Image, values); err != nil {
		return nil, nil, err
	}
	secrets, err := p.complete(env, "", values)
	if err != nil {
		return nil, nil, err
	}
	if m := urlPassword.FindStringSubmatch(secrets["SECRET_DATABASE_URL"]); m != nil {
		p.secrets = append(p.secrets, m[1])
	}
	if err := onlyMine(env); err != nil {
		return nil, nil, err
	}
	for _, line := range lines[check:deploy] {
		if line == secretCheck || strings.HasPrefix(line, "grep ") { // A person reads the output, and not the code.
			got, err := p.try(ctx, line, p.Time.Change, false)
			if err != nil {
				return nil, nil, err
			}
			if got.out != "" {
				return nil, nil, fmt.Errorf("%q must show nothing, and shows %q", line, got.out)
			}
			p.passed(line)
			continue
		}
		out, err := p.must(ctx, line, false)
		if err != nil {
			return nil, nil, err
		}
		if strings.Contains(line, "--dry-run") && !strings.Contains(out, "Dry run complete") {
			return nil, nil, fmt.Errorf("%q does not show \"Dry run complete\"", line)
		}
	}
	// Before begin: the cleanup waits a long time for an app in the ledger that nobody sees.
	if err := fresh(p.dir, folder); err != nil {
		return nil, nil, err
	}
	x, err := p.begin(ctx, platform.App, resource)
	if err != nil {
		return nil, nil, err
	}
	if err := p.all(ctx, lines[deploy]); err != nil {
		return nil, nil, err
	}
	if err := p.until(ctx, p.Time.Query, "good query", func() (bool, error) {
		got, err := p.try(ctx, query, p.Time.Call, false)
		return err == nil && got.code == 0 && strings.Contains(got.out, "PostgreSQL "+p.text.Postgres), err
	}); err != nil {
		return nil, nil, err
	}
	p.app.FirstQuery = seconds(began)
	p.passed(query)
	return x, secrets, p.created(ctx, x)
}

// example writes the name of the run and its region into the file of the README.
func example(path, name, region string) error {
	text, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for old, own := range map[string]string{exampleApp: `"name": "` + name + `"`, exampleRegion: `"regions": ["` + region + `"]`} {
		if bytes.Count(text, []byte(old)) != 1 {
			return fmt.Errorf("bunny.jsonc does not have %s one time", old)
		}
		text = bytes.Replace(text, []byte(old), []byte(own), 1)
	}
	return os.WriteFile(path, text, 0o600)
}

// protected waits for the first backup, and reads the days of the deletion.
func (p *person) protected(ctx context.Context, began time.Time) error {
	good, err := p.status(ctx, "good status with a backup", nil)
	if err != nil {
		return err
	}
	p.app.FirstBackup = seconds(began)
	p.passed(p.text.check[0])
	// The guide says: write down these lines.
	for _, line := range []string{"Storage zone", "Backup ID"} {
		if good[line] == "" || strings.HasPrefix(good[line], "not known") {
			return fmt.Errorf("the status does not show %q", line)
		}
	}
	p.app.Deletion, p.app.Days = good["Deletion"], days(good)
	if p.app.Days != p.text.Days {
		return fmt.Errorf("the line Deletion says %q, and not the default of %s days", good["Deletion"], p.text.Days)
	}
	p.app.Proofs = append(p.app.Proofs, "The status shows the default days of the backups, and no file has the setting.")
	return nil
}

// fresh proves that a deploy in the folder dir makes the new app. The CLI changes the app of
// .bunny, and this can be a foreign one. Without .bunny, it takes the one of a folder above.
func fresh(dir, template string) error {
	here, err := filepath.EvalSymlinks(dir)
	there, bad := filepath.EvalSymlinks(template)
	if err := errors.Join(err, bad); err != nil {
		return err
	}
	if here != there {
		return fmt.Errorf("the current folder is %s, and the new template is in %s. No deploy started", here, there)
	}
	info, err := os.Lstat(filepath.Join(here, ".bunny"))
	link, bad := os.ReadFile(filepath.Join(here, ".bunny", "app.json"))
	if err != nil || bad != nil || !info.IsDir() || strings.TrimSpace(string(link)) != "{}" {
		return fmt.Errorf("%s does not have an empty link in .bunny/app.json. No deploy started", here)
	}
	return nil
}

func seconds(began time.Time) float64 {
	return float64(time.Since(began).Round(10*time.Millisecond)) / float64(time.Second)
}

var (
	secretLine  = regexp.MustCompile(`(?m)^(SECRET_[A-Z0-9_]+|S3_SECRET_KEY|BACKUP_PASSPHRASE)=(.+)$`)
	urlPassword = regexp.MustCompile(`://app:([^@]+)@`) // The guide says: it is between "app:" and "@".

	statusLine = regexp.MustCompile(`(?m)^(\S.*?)\s{2,}(\S.*?)\s*$`)
	nameTime   = regexp.MustCompile(`^\S+, from \S+`)
	activeDays = regexp.MustCompile(`^on, .*\(([0-9]+)\)`)
)

// days returns the number in the line Deletion. A text without the number is not enough.
func days(status map[string]string) string {
	if m := activeDays.FindStringSubmatch(status["Deletion"]); m != nil {
		return m[1]
	}
	return ""
}

// status repeats the status of the guide until all its lines are good.
func (p *person) status(ctx context.Context, what string, also func(map[string]string) bool) (lines map[string]string, err error) {
	return lines, p.until(ctx, p.Time.Ready, what, func() (bool, error) {
		got, err := p.try(ctx, p.text.check[0], p.Time.Call, false)
		if err != nil || got.code != 0 {
			return false, err
		}
		lines = map[string]string{}
		for _, m := range statusLine.FindAllStringSubmatch(got.out, -1) {
			lines[m[1]] = m[2]
		}
		for name, good := range p.text.Good {
			if good != "" && !strings.HasPrefix(lines[name], good) || good == "" && !nameTime.MatchString(lines[name]) {
				return false, fmt.Errorf("the status shows %q: %q", name, lines[name])
			}
		}
		return also == nil || also(lines), nil
	})
}

// settings does "A setting that is not a secret" and "A secret" with the standalone template.
func (p *person) settings(ctx context.Context, old string) error {
	m := regexp.MustCompile(`BACKUP_DAYS ([0-9]+)`).FindStringSubmatch(p.text.setting[0])
	if m == nil || m[1] == p.text.Days {
		return fmt.Errorf("%s, %q: the example needs a number that is not the default", guide, settingPart.section)
	}
	for i, want := range []string{m[1], p.text.Days} {
		if err := p.all(ctx, p.text.setting[i]); err != nil {
			return err
		}
		if _, err := p.status(ctx, "status with "+want+" days", func(s map[string]string) bool { return days(s) == want }); err != nil {
			return err
		}
	}
	p.app.Proofs = append(p.app.Proofs, "The commands for a setting change the days in the status, and then bring the default back.")
	password := p.secret()
	if err := p.push(ctx, "POSTGRES_PASSWORD="+password, p.text.secret[1:]); err != nil {
		return err
	}
	return p.logins(ctx, "postgres", old, password)
}

// push does the steps of "A secret": an empty file, the change, the commands, and no file.
func (p *person) push(ctx context.Context, setting string, lines []string) error {
	if err := p.all(ctx, p.text.secret[0]); err != nil {
		return err
	}
	file := filepath.Join(p.dir, "changed.env")
	if err := onlyMine(file); err != nil {
		return err
	}
	defer os.Remove(file)
	if err := os.WriteFile(file, []byte(setting+"\n"), 0o600); err != nil {
		return err
	}
	return p.all(ctx, lines...)
}

// logins proves that only the new password works. After a change, the old pod can still answer.
func (p *person) logins(ctx context.Context, user, old, password string) error {
	try := func(password string) (ok bool, err error) {
		err = p.console(ctx, p.text.connect[0], func(t *terminal) error { ok, err = t.login(user, password); return err })
		return ok, err
	}
	if err := p.until(ctx, p.Time.Ready, "login of "+user+" with the new password", func() (bool, error) { return try(password) }); err != nil {
		return err
	}
	refused := false
	if err := p.until(ctx, p.Time.Ready, "answer to the old password", func() (bool, error) {
		ok, err := try(old)
		refused = !ok
		return err == nil, err
	}); err != nil {
		return err
	}
	if !refused {
		return fmt.Errorf("the old password of %s still works", user)
	}
	p.app.Proofs = append(p.app.Proofs, "The user "+user+" logs in with the new password, and not with the old one.")
	return nil
}

// console opens the console with the command of the text, and lets do type in it.
func (p *person) console(ctx context.Context, line string, do func(*terminal) error) error {
	if ctx.Err() != nil {
		return errors.New("stopped before " + line)
	}
	cmd := exec.Command("bash", "-c", line)
	cmd.Dir, cmd.Env = p.dir, p.environment(p.home)
	t, err := open(cmd, p.Time.Prompt)
	if err != nil {
		return err
	}
	err = do(t)
	p.log("$ %s\n%s", line, t.close())
	return err
}

// connect does "Connect your app", and then "The password of the user app".
func (p *person) connect(ctx context.Context, url string) error {
	m := urlPassword.FindStringSubmatch(url)
	if m == nil {
		return errors.New("SECRET_DATABASE_URL does not have the password of the app")
	}
	old := m[1]
	typed := func(lines []string, password string) error {
		if err := p.console(ctx, lines[0], func(t *terminal) error { return t.typed(lines[1:], password) }); err != nil {
			return err
		}
		for _, line := range lines {
			p.passed(line)
		}
		return nil
	}
	// Not a command of the text: the container of the app uses its own DATABASE_URL.
	inApp := func() error {
		const line = `bunny apps console --container app -- sh -c 'psql "$DATABASE_URL" -Atc "select current_user"'`
		return p.until(ctx, p.Time.Ready, "login of the app with its DATABASE_URL", func() (bool, error) {
			got, err := p.try(ctx, line, p.Time.Call, false)
			return err == nil && got.code == 0 && slices.Contains(strings.Fields(got.out), "app"), err
		})
	}
	if err := typed(p.text.connect, old); err != nil {
		return err
	}
	if err := inApp(); err != nil {
		return err
	}
	p.app.Proofs = append(p.app.Proofs, "The container of the app connects with its DATABASE_URL.")
	password := p.secret()
	if err := typed(p.text.password[:3], password); err != nil {
		return err
	}
	if err := p.push(ctx, "DATABASE_URL="+strings.Replace(url, old, password, 1), p.text.password[3:]); err != nil {
		return err
	}
	if err := inApp(); err != nil {
		return err
	}
	return p.logins(ctx, "app", old, password)
}

// The cleanup -----------------------------------------------------------------

var (
	runID    = regexp.MustCompile(`^[0-9a-f]{8}\z`)
	identity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}\z`)
)

func (l *Ledger) name(template string) string { return "mpg-qs-" + l.Run + "-" + template }

// check refuses each resource that a run cannot make. The names come only from the run, so a
// changed ledger selects no foreign app or zone.
func (l *Ledger) check() error {
	if !runID.MatchString(l.Run) {
		return errors.New("the ledger is damaged: it has no run")
	}
	seen := map[string]bool{}
	for _, x := range l.Resources {
		if x == nil || x.Kind != platform.App && x.Kind != platform.Zone || x.Name != l.name(Sidecar) && x.Name != l.name(Standalone) ||
			seen[string(x.Kind)+x.Name] || x.Began.IsZero() || x.ID != "" && !identity.MatchString(x.ID) ||
			x.Address != "" && x.Address != "none" && !publicAddress.MatchString(x.Address+":5432") {
			return errors.New("the ledger has a resource that this run did not make. Nothing is deleted")
		}
		seen[string(x.Kind)+x.Name] = true
	}
	return nil
}

// Cleanup removes what a dead run left. It creates nothing.
func Cleanup(ctx context.Context, c Config) error {
	r := &run{Config: c}
	text, err := os.ReadFile(filepath.Join(c.Dir, "ledger.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(text, &r.book, json.RejectUnknownMembers(true)); err != nil {
		return errors.New("the ledger is damaged")
	}
	if err := r.book.check(); err != nil {
		return err
	}
	if r.book.Profile != c.Profile {
		return errors.New("the run used a different profile")
	}
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()
	return r.cleanup(ctx)
}

// cleanup removes the secrets, the apps, and then the zones. The end of ctx does not stop it.
func (r *run) cleanup(ctx context.Context) error {
	r.log("# Clean up")
	ctx = context.WithoutCancel(ctx)
	problems := []error{}
	if err := os.RemoveAll(r.private()); err != nil {
		problems = append(problems, errors.New("delete the folder private yourself: it has secrets"))
	}
	for _, kind := range []platform.Kind{platform.App, platform.Zone} {
		for _, x := range r.book.Resources {
			if x.Kind != kind || x.Gone {
				continue
			}
			if err := r.remove(ctx, x); err != nil {
				problems = append(problems, fmt.Errorf("NOT REMOVED: %s %s: %w", x.Kind, x.Name, err))
			}
		}
	}
	return errors.Join(append(problems, r.save())...)
}

// remove deletes one resource, and ends only after three looks in a row that prove its end.
func (r *run) remove(ctx context.Context, x *Resource) error {
	looks, asked, limit, unknown := 0, 0, r.Time.Gone, false
	if x.ID == "" { // It can still appear.
		limit += max(0, time.Until(x.Began.Add(r.Time.Late)))
	}
	err := r.until(ctx, limit, "proof that it is gone", func() (bool, error) {
		looks++
		id, err := r.find(ctx, x)
		if err == nil && id != "" {
			if looks, x.ID = 0, id; x.Kind == platform.Zone {
				_, _, err = r.read(ctx, "storage", "zones", "delete", id, "--force")
			} else {
				// The proof needs the address, which can come late. But the app must not stay open for long.
				if asked++; x.Address == "" && asked <= 5 {
					if err := r.address(ctx, x); err != nil {
						return false, err
					}
				}
				_, _, err = r.read(ctx, "apps", "delete", "--id", id, "--force")
			}
			return false, errors.Join(err, r.save())
		}
		if err == nil && x.Kind == platform.App && x.ID != "" {
			err = r.nothingLeft(ctx, x)
		}
		if err != nil {
			looks = 0
			return false, err
		}
		if x.ID == "" && time.Since(x.Began) < r.Time.Late {
			return false, nil
		}
		if looks < 3 {
			return false, nil
		}
		// Not gone in the ledger, so each later cleanup fails too.
		if unknown = x.Kind == platform.App && x.ID != "" && x.Address == ""; unknown {
			return true, nil
		}
		x.Gone = true
		r.log("%s %s is gone", x.Kind, x.Name)
		return true, nil
	})
	if unknown {
		return errors.New("the app is gone, but nobody could read its public address before. So nobody proved that it is closed")
	}
	return err
}

// nothingLeft wants the 404 for exactly this app, an empty list of its volumes, and no answer from
// its public address. It sends nothing, because the address can belong to a different customer then.
func (r *run) nothingLeft(ctx context.Context, x *Resource) error {
	out, code, err := r.read(ctx, "api", "GET", "/mc/apps/"+x.ID)
	if err != nil {
		return err
	}
	var no struct {
		Status int `json:"status"`
		Error  struct {
			Title    string `json:"title"`
			Instance string `json:"instance"`
		} `json:"error"`
	}
	if code != platform.NotFoundCode || json.Unmarshal(out, &no) != nil || no.Status != 404 ||
		no.Error.Title != "Not Found" || no.Error.Instance != "/v3/apps/"+x.ID {
		return errors.New("the platform does not say that the app is gone")
	}
	ids, err := r.volumes(ctx, x)
	if err == nil && len(ids) > 0 {
		err = errors.New("the volume still exists")
	}
	if err != nil || x.Address == "" || x.Address == "none" {
		return err
	}
	dial := r.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	}
	c, err := dial(ctx, "tcp", x.Address+":5432")
	if err == nil {
		c.Close()
		return errors.New("the public address still answers")
	}
	// A different error can come from this computer, and then proves nothing.
	if late, ok := errors.AsType[net.Error](err); errors.Is(err, syscall.ECONNREFUSED) || ok && late.Timeout() {
		return nil
	}
	return fmt.Errorf("nobody could look at the public address: %w", err)
}
