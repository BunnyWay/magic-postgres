package live

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/guides"
	"github.com/BunnyWay/magic-postgres/test/platform/quickstart/guidecmd"
)

// Config is what the operator selects. It has no field for a secret.
type Config struct {
	Image string // NAME:TAG@sha256:DIGEST
	// Previous is the last release, in the same form. Only the runs with an update need it.
	Previous string
	Commit   string // The commit of the image.
	Root     string
	// Profile and the registries are of the account. Both registries are Docker Hub without a login.
	Profile, Registry, PublicRegistry string
	Parallel                          int
	// Only has names of tests or runs. Empty means all.
	Only []string
	// Restore80GB selects the run with 80 GB, or not. Nil is no answer, and never a "no".
	Restore80GB *Answer
	// Regions are a part of the setting, for this round. Empty means the ones of the root folder, or all.
	Regions         []base.Place
	CLI, Home, Repo string
	Out             io.Writer `json:"-"`
	// Bin has the tools. Without it, Run builds them.
	Bin string
	// Poll is the time between two looks at a run of a different process.
	Poll time.Duration `json:"-"`
}

// The test restore-size needs an Answer, because its largest run is not in each round.
const (
	sizes = "restore-size/"
	large = sizes + "80gb"
)

// Only the runs of restore-size can continue after an interruption. All others are short, and
// start again. The drill ends with the code stays if it stopped and kept its resources.
const (
	continuing = "{bin}/drill continue -dir {dir} {program} -repo {repo}"
	stays      = 3
)

// suspended is the cause of an end without a decision of a person, like in the drill.
var suspended = errors.New("the command stops, perhaps with the computer")

// Answer tells if this round has the run with 80 GB, and why. The reason is a public text.
type Answer struct {
	Yes    bool
	Reason string
}

// ParseAnswer reads "yes: REASON" or "no: REASON".
func ParseAnswer(text string) (*Answer, error) {
	word, reason, _ := strings.Cut(text, ":")
	a := &Answer{Yes: word == "yes", Reason: strings.TrimSpace(reason)}
	if word != "yes" && word != "no" || !a.good() {
		return nil, errors.New(`the answer about 80 GB is "yes: REASON" or "no: REASON", with a reason in one line`)
	}
	return a, nil
}

func (a *Answer) good() bool {
	return strings.TrimSpace(a.Reason) != "" && !strings.ContainsFunc(a.Reason, func(r rune) bool { return !unicode.IsPrint(r) })
}

// selects tells if a new attempt of this run can start.
func (c Config) selects(r *Run) bool {
	return r.Key != large || c.Restore80GB != nil && c.Restore80GB.Yes
}

// Attempt is one start of a run, or a result by hand. It is on the disk before the start.
type Attempt struct {
	Key      string `json:"key"`
	Image    string `json:"image"`
	Previous string `json:"previous,omitzero"`
	Commit   string `json:"commit"`
	Tools    string `json:"tools_commit,omitzero"`
	// Text identifies the guide inputs of the run.
	Text string `json:"text_sha256,omitzero"`
	// The cleanup must look in the same account.
	Profile  string `json:"profile"`
	Registry string `json:"registry"`
	// Region has all apps of the attempt. Only an older record has none: see platform.Place.Code.
	Region base.Place `json:"region,omitzero"`
	// PreviousRegistry is only in older attempts. Without it, their files are not readable.
	PreviousRegistry string    `json:"previous_registry,omitzero"`
	Began            time.Time `json:"began"`
	Ended            time.Time `json:"ended,omitzero"`
	USD              float64   `json:"allowance_usd"`
	Result           string    `json:"result"`
	// Continued counts the starts of the command that continues, without the refused ones.
	Continued int `json:"continued,omitzero"`
	// Gone tells what proved that no resource is left. Empty is no proof.
	Gone     string     `json:"gone,omitzero"`
	Evidence string     `json:"evidence,omitzero"`
	Values   []Measured `json:"values,omitzero"`
	Problems []string   `json:"problems,omitzero"`

	dir string
}

// The results of an attempt. After a kill, it stays running until the next start.
const (
	running     = "running"
	passed      = "pass"
	failed      = "fail"
	interrupted = "interrupted"
)

var (
	profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}\z`)
	registryID  = regexp.MustCompile(`^[0-9]{1,18}\z`)
)

// Check refuses everything that is wrong before the first change.
func (c Config) Check() error {
	switch {
	case platform.Spec{Image: c.Image}.Digest() == "" || c.Previous != "" && platform.Spec{Image: c.Previous}.Digest() == "":
		return errors.New("the image and the previous image need the form " + platform.ImageForm)
	case digest(c.Image) == digest(c.Previous):
		return errors.New("both images have the same digest, so there is no update")
	case len(c.Commit) != 40 || strings.Trim(c.Commit, "0123456789abcdef") != "":
		return errors.New("the commit needs 40 characters")
	case !profileName.MatchString(c.Profile) || !registryID.MatchString(c.Registry) || !registryID.MatchString(c.PublicRegistry):
		return errors.New("the profile needs a name, and each registry a number")
	case c.Registry != c.PublicRegistry:
		return errors.New("the image is on Docker Hub, so it needs the public registry")
	case c.Parallel < 1 || c.Parallel > 4:
		return errors.New("1 to 4 runs at the same time")
	case !filepath.IsAbs(c.Root) || strings.ContainsAny(c.Root+c.Repo, " \n"):
		return errors.New("the root folder needs an absolute path without spaces")
	case c.Restore80GB != nil && !c.Restore80GB.good():
		return errors.New("the answer about 80 GB needs a reason in one line")
	}
	return checkRegions(c.Regions)
}

// Round returns the release checks, or an explicit long run with its prerequisites.
// Plan, execution and verdict must use the same list. Each round has its own root.
func (c Config) Round(runs []*Run) ([]*Run, error) {
	const limit = 120
	var release []*Run
	inRelease := map[string]bool{}
	for _, r := range runs { // Prerequisites come first.
		if r.Minutes > limit {
			if slices.Contains(c.Only, r.Key) {
				if len(c.Only) != 1 {
					return nil, errors.New("give one long run with -only and a separate root")
				}
				chosen, _, err := c.selected(runs)
				return chosen, err
			}
			continue
		}
		for _, key := range r.Needs {
			if !inRelease[key] {
				return nil, fmt.Errorf("release test %s needs long run %s", r.Key, key)
			}
		}
		release = append(release, r)
		inRelease[r.Key] = true
	}
	if c.Restore80GB != nil && c.Restore80GB.Yes {
		return nil, errors.New("use -only restore-size/80gb with a separate root")
	}
	return release, nil
}

// selected returns the named runs, and all that they need. named has only the first ones. With
// the answer "no", the run with 80 GB stays in it: its old attempts can need a cleanup.
func (c Config) selected(runs []*Run) (chosen, named []*Run, err error) {
	defer func() {
		if i := slices.IndexFunc(chosen, (*Run).previous); c.Previous == "" && i >= 0 {
			chosen, named, err = nil, nil, fmt.Errorf("%s needs the previous image. Give it with -previous", chosen[i].Key)
		} else if c.Restore80GB == nil && slices.ContainsFunc(chosen, func(r *Run) bool { return r.Key == large }) {
			chosen, named, err = nil, nil, errors.New("restore-size needs an answer: does this round restore 80 GB, and why? Give it with -restore-80gb")
		} else if c.Restore80GB != nil && !c.Restore80GB.Yes && slices.Contains(c.Only, large) {
			chosen, named, err = nil, nil, errors.New("-only names "+large+", but the answer of -restore-80gb is no")
		}
	}()
	if len(c.Only) == 0 {
		return runs, nil, nil
	}
	keys := map[string]bool{}
	for _, name := range c.Only {
		found := false
		for _, r := range runs {
			if test, _, _ := strings.Cut(r.Key, "/"); name == r.Key || name == test {
				named, found, keys[r.Key] = append(named, r), true, true
			}
		}
		if !found {
			return nil, nil, fmt.Errorf("no test has the name %q", name)
		}
	}
	for _, r := range slices.Backward(runs) { // A need is always earlier in the list.
		if keys[r.Key] {
			for _, need := range r.Needs {
				keys[need] = true
			}
			chosen = append(chosen, r)
		}
	}
	slices.Reverse(chosen)
	return chosen, named, nil
}

func (c Config) folder(key string) string {
	return filepath.Join(c.Root, strings.ReplaceAll(key, "/", "-"))
}

const attemptFile = "attempt.json"

// attempts returns all starts of a run, also with other images.
func (c Config) attempts(key string) (list []*Attempt, err error) {
	for n := 1; ; n++ {
		dir := filepath.Join(c.folder(key), strconv.Itoa(n))
		text, err := os.ReadFile(filepath.Join(dir, attemptFile))
		if errors.Is(err, os.ErrNotExist) {
			return list, nil
		}
		a := &Attempt{dir: dir}
		if err != nil || json.Unmarshal(text, a, json.RejectUnknownMembers(true)) != nil || a.Key != key {
			return nil, fmt.Errorf("%s/%d is damaged, so its cost and its resources are unknown", key, n)
		}
		list = append(list, a)
	}
}

func (a *Attempt) save() error {
	text, err := json.Marshal(a, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(a.dir, ".new-")
	if err != nil {
		return err
	}
	_, err = f.Write(append(text, '\n'))
	return errors.Join(err, f.Sync(), f.Close(), os.Rename(f.Name(), filepath.Join(a.dir, attemptFile)))
}

// text identifies only the files that supply commands for this run.
func (c Config) text(r *Run) (string, error) {
	if !r.public() {
		return "", nil
	}
	if strings.HasPrefix(r.Key, "replica/") {
		_, sum, err := guidecmd.Replica(c.Repo)
		return sum, err
	}
	sum, err := guides.Sum(c.Repo)
	if err != nil {
		return "", errors.New("the README and its files are not readable. Select the repository with -repo")
	}
	return sum, nil
}

// account tells if an attempt used the account and the registry of today. The evidence of a
// different registry proves nothing about this one, and the update tool refuses it.
func (c Config) account(a *Attempt) bool {
	return a.Profile == c.Profile && a.Registry == c.Registry
}

// continues tells if the next start goes on with this attempt. Its tool must have begun, and
// must not have its evidence yet. The tool itself then proves the run and its resources.
func (c Config) continues(r *Run, a *Attempt) bool {
	files, err := a.find(r.File)
	return strings.HasPrefix(r.Key, sizes) && c.selects(r) && a.Result == running && err == nil && len(files) == 0 && len(a.ledgers()) == 1 &&
		same(a.Image, c.Image) && a.Commit == c.Commit && c.account(a)
}

// latest returns the newest attempt with exactly these images and this registry, and with the text of today.
func (c Config) latest(r *Run, list []*Attempt) *Attempt {
	text, err := c.text(r)
	if err != nil {
		return nil
	}
	for _, a := range slices.Backward(list) {
		if a.Text == text && same(a.Image, c.Image) && (!r.previous() || same(a.Previous, c.Previous)) && c.account(a) {
			// A newer list can want more than the evidence of an old pass has. Without a file, there is no pass.
			if a.Result == passed && strings.HasPrefix(a.Evidence, filepath.Join(a.dir, "runs")) {
				text, err := os.ReadFile(a.Evidence)
				if _, _, problems := r.read(text, a.Image, a.Previous, a.Text); err != nil || len(problems) > 0 || len(r.placed(text, a.Region)) > 0 {
					return nil
				}
			}
			return a
		}
	}
	return nil
}

// add writes a new attempt, after a look at the cost of this round. A round has all attempts
// with this image. Earlier rounds do not count.
func (c Config) add(runs []*Run, a *Attempt) error {
	unlock, err := lock(filepath.Join(c.Root, "lock"), true)
	if err != nil {
		return err
	}
	defer unlock.Close()
	number, others := 1, 0.0
	for _, r := range runs {
		list, err := c.attempts(r.Key)
		if err != nil {
			return err
		}
		for _, old := range list {
			if digest(old.Image) != digest(a.Image) {
				continue
			}
			if others += old.USD; old.Commit != a.Commit {
				return fmt.Errorf("%s has the same digest, but a different commit", r.Key)
			}
		}
		if r.Key == a.Key {
			number += len(list)
		}
	}
	// A result by hand is already paid.
	if a.Result == running && others+a.USD > platform.RoundLimit {
		return fmt.Errorf("not started: this round has %.2f USD, this run needs %.2f, and the limit is %d", others, a.USD, platform.RoundLimit)
	}
	dir := filepath.Join(c.folder(a.Key), strconv.Itoa(number))
	if a.dir, err = os.MkdirTemp(c.Root, ".new-"); err == nil {
		err = errors.Join(os.MkdirAll(c.folder(a.Key), 0o700), os.Mkdir(filepath.Join(a.dir, "runs"), 0o700), a.save(), os.Rename(a.dir, dir))
	}
	a.dir = dir
	return err
}

// lock takes a file. The programs of a run get the open file too, so it stays locked
// until the last one ends, also after a kill of this process.
func lock(path string, wait bool) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

type session struct {
	Config
	runs  []*Run
	named []*Run
	tools string // The commit of the tools.
	// access proves one time, before the first new attempt, who can read the images.
	access func() error
	mu     sync.Mutex
}

func (s *session) log(key, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(s.Out, "%s %s: %s\n", time.Now().UTC().Format(time.TimeOnly), key, text)
}

// Run is Start for a command. A signal stops the tools. After SIGTERM or SIGHUP, which can be
// the end of the computer, the runs that can continue keep their resources.
func (c Config) Run(runs []*Run) (Report, error) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP) // Also during the cleanup of the tools.
	defer signal.Stop(signals)
	go func() {
		select {
		case s := <-signals:
			cancel(map[bool]error{false: suspended}[s == os.Interrupt])
		case <-ctx.Done():
		}
	}()
	return c.Start(ctx, runs)
}

// Start starts all selected runs that did not pass yet, and writes the table. The end
// of ctx stops the tools, and waits for their cleanup.
func (c Config) Start(ctx context.Context, runs []*Run) (Report, error) {
	if err := c.Check(); err != nil {
		return Report{}, err
	}
	chosen, named, err := c.selected(runs)
	if err != nil {
		return Report{}, err
	}
	s := &session{Config: c, runs: runs, named: named}
	s.access = sync.OnceValue(func() error { return c.access(ctx) })
	if err := os.MkdirAll(c.Root, 0o700); err != nil {
		return Report{}, err
	}
	before, err := c.Table(runs)
	if err != nil {
		return Report{}, err
	}
	regions, err := c.choose(runs)
	if err != nil {
		return Report{}, err
	}
	if err := before.possible(chosen, regions); err != nil {
		return Report{}, err
	}
	if sum := before.USD + before.open(chosen) + before.repeated(chosen, regions); sum > platform.RoundLimit {
		return Report{}, fmt.Errorf("nothing started: this round needs up to %.2f USD with its earlier attempts, and the limit is %d", sum, platform.RoundLimit)
	}
	if c.Bin == "" {
		if s.tools, err = source(ctx, c.Repo, c.Commit); err != nil {
			return Report{}, err
		}
		if s.Bin, err = build(ctx, c.Root, c.Repo, s.tools); err != nil {
			return Report{}, err
		}
	}
	if err := c.keep(); err != nil {
		return Report{}, err
	}
	s.all(ctx, chosen)
	report, err := c.Table(runs)
	if err == nil {
		path := filepath.Join(c.Root, "table-"+strings.TrimPrefix(digest(c.Image), "sha256:")[:12]+".md")
		err = os.WriteFile(path, []byte(report.Text()), 0o600)
	}
	return report, err
}

// access asks Docker Hub for each image like a reader without a login, and the account for its
// registry. All runs need it: with a login, also a private image would start.
func (c Config) access(ctx context.Context) error {
	folder, err := os.MkdirTemp(c.Root, ".new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(folder)
	cmd := exec.CommandContext(ctx, filepath.Join(c.Repo, "test/platform/live/start.sh"), "access", "image="+c.Image, "previous="+c.Previous,
		"public_registry="+c.PublicRegistry, "profile="+c.Profile, "cli="+c.CLI, "home="+c.Home, "folder="+folder)
	if out, err := cmd.Output(); err != nil {
		return fmt.Errorf("not started: no proof of who can read the images. %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// source refuses changed files, and a product that is not the one of the image. The
// test tools can be newer, and also the Markdown files: no program contains them. It returns
// the commit of the tools.
func source(ctx context.Context, repo, commit string) (string, error) {
	git := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...).Output()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := git("status", "--porcelain"); err != nil || out != "" {
		return "", errors.New("the repository is not readable, or has changes without a commit")
	}
	if _, err := git("diff", "--quiet", commit, "HEAD", "--", "cmd", "internal", "Dockerfile", "go.mod", "go.sum", ":(exclude)*.md"); err != nil {
		return "", errors.New("the product in this repository is not the one of the commit. The retention test uses its code")
	}
	return git("rev-parse", "HEAD")
}

// build compiles the tools one time for each commit.
func build(ctx context.Context, root, repo, commit string) (string, error) {
	bin := filepath.Join(root, "bin-"+commit[:12])
	if _, err := os.Stat(bin); err == nil {
		return bin, nil
	}
	fresh, err := os.MkdirTemp(root, ".new-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(fresh)
	cmd := exec.CommandContext(ctx, "go", "build", "-o", fresh+"/", "./test/platform/...", "./test/manualrestore/host/cmd/drill")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("the tools do not compile: %w\n%s", err, out)
	}
	if err := os.Rename(fresh, bin); err != nil && !errors.Is(err, os.ErrExist) && !errors.Is(err, syscall.ENOTEMPTY) {
		return "", err
	}
	return bin, nil
}

// all starts the runs in the order of the list, as soon as they can start.
func (s *session) all(ctx context.Context, chosen []*Run) {
	type end struct {
		key string
		ok  bool
	}
	ends, ended, open := make(chan end), map[string]bool{}, 0
	waiting := slices.DeleteFunc(slices.Clone(chosen), func(r *Run) bool { return r.Command == "" })
	for {
		waiting = slices.DeleteFunc(waiting, func(r *Run) bool {
			drop := func(why string) bool {
				s.log(r.Key, "not started: "+why)
				ended[r.Key] = false
				return true
			}
			if ctx.Err() != nil {
				return drop("the command stops")
			}
			wait := false
			for _, key := range r.Needs {
				ok, known := ended[key]
				if known && !ok {
					return drop(key + " did not pass")
				}
				wait = wait || !known
			}
			if wait || open == s.Parallel {
				return false
			}
			open++
			go func() {
				ok, err := s.one(ctx, r)
				if err != nil {
					s.log(r.Key, err.Error())
				}
				ends <- end{r.Key, ok && err == nil}
			}()
			return true
		})
		if open == 0 {
			return
		}
		e := <-ends
		open--
		ended[e.key] = e.ok
	}
}

// one brings one run to its end, and tells if it passed.
func (s *session) one(ctx context.Context, r *Run) (bool, error) {
	if err := os.MkdirAll(s.folder(r.Key), 0o700); err != nil {
		return false, err
	}
	held, err := lock(filepath.Join(s.folder(r.Key), "lock"), false)
	for told := false; errors.Is(err, syscall.EWOULDBLOCK); held, err = lock(filepath.Join(s.folder(r.Key), "lock"), false) {
		if !told {
			s.log(r.Key, "an earlier start still works. Wait for its end")
			told = true
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(s.Poll):
		}
	}
	if err != nil {
		return false, err
	}
	defer held.Close() // Not LOCK_UN: a program of this run could still work.
	list, err := s.attempts(r.Key)
	if err != nil {
		return false, err
	}
	regions, err := s.choose(s.runs)
	if err != nil {
		return false, err
	}
	place := regions[r]
	for _, a := range list {
		if s.continues(r, a) {
			if place.problem != nil { // It keeps its region and its resources, also after a wait for a different process.
				return false, fmt.Errorf("not started: %w", place.problem)
			}
			return s.resume(ctx, r, a, held)
		}
		if a.Result == running { // Its process died, and nobody knows how its tool ended.
			s.log(r.Key, "clean up after a dead start")
			a.Result, a.Ended = interrupted, time.Now().UTC()
			if err := s.clean(r, a, held); err != nil {
				return false, err
			}
			if s.judge(r, a) == nil {
				a.Result, a.Problems = passed, nil
			}
			if err := a.save(); err != nil {
				return false, err
			}
		} else if a.Gone == "" {
			if err := s.clean(r, a, held); err != nil {
				return false, err
			}
		}
	}
	switch last := s.latest(r, list); {
	case last == nil || last.Result == interrupted || place.again:
	case last.Result == passed:
		s.log(r.Key, "passed before with this digest")
		return true, nil
	case !slices.Contains(s.named, r):
		return false, errors.New("failed before. Find the reason, and then start it alone with -only " + r.Key)
	}
	if !s.selects(r) {
		return false, errors.New("not started: not selected")
	}
	if place.problem != nil {
		return false, fmt.Errorf("not started: %w", place.problem)
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err := s.access(); err != nil {
		return false, err
	}
	text, err := s.text(r)
	if err != nil {
		return false, err
	}
	a := &Attempt{Key: r.Key, Text: text, Image: s.Image, Commit: s.Commit, Tools: s.tools, Profile: s.Profile, Registry: s.Registry, Region: place.region, Began: time.Now().UTC(), USD: r.USD, Result: running}
	if r.previous() {
		a.Previous = s.Previous
	}
	if err := s.add(s.runs, a); err != nil {
		return false, err
	}
	args, end := s.expand(r.Command, a, "")
	if end == nil {
		s.log(r.Key, fmt.Sprintf("starts, about %d minutes. Log: %s", r.Minutes, a.log()))
		end = s.program(ctx, args, a, held)
	}
	return s.finish(ctx, r, a, held, end)
}

// resume continues an attempt in its folder. The tool refuses if it ends by itself, without
// evidence, and nobody stopped it. Then the attempt ends too.
func (s *session) resume(ctx context.Context, r *Run, a *Attempt, held *os.File) (bool, error) {
	args, err := s.expand(continuing, a, a.ledgers()[0])
	a.Continued++ // On the disk before the start.
	if err := errors.Join(err, a.save()); err != nil {
		return false, err
	}
	s.log(r.Key, fmt.Sprintf("continues after an interruption. Log: %s", a.log()))
	end := s.program(ctx, args, a, held)
	files, _ := a.find(r.File)
	if refused := ctx.Err() == nil && len(files) == 0 && code(end) > 0 && code(end) != stays; !refused {
		return s.finish(ctx, r, a, held, end)
	}
	a.Continued--
	a.Result, a.Ended = interrupted, time.Now().UTC()
	a.Problems = []string{"the tool did not continue the run. The reason is in " + a.log()}
	s.log(r.Key, a.Problems[0]+". Clean up")
	if err := s.clean(r, a, held); err != nil {
		return false, err
	}
	return false, errors.New("interrupted. The next start makes a new attempt")
}

// code is the exit code of a tool, or -1 after a signal or without a start.
func code(end error) int {
	if e, ok := errors.AsType[*exec.ExitError](end); ok {
		return e.ExitCode()
	}
	return -1
}

// finish judges an attempt after the end of its tool, and tells if it passed.
func (s *session) finish(ctx context.Context, r *Run, a *Attempt, held *os.File, end error) (bool, error) {
	wrong := errors.Join(end, s.judge(r, a))
	// The attempt stays running on the disk. Ctrl-C comes from a person, so it does not keep the resources.
	if wrong != nil && strings.HasPrefix(r.Key, sizes) && len(a.ledgers()) > 0 &&
		(errors.Is(context.Cause(ctx), suspended) || ctx.Err() == nil && code(end) == stays) {
		return false, errors.New("stopped. Its resources stay, and cost money. To continue, start the same command again")
	}
	a.Ended, a.Result = time.Now().UTC(), passed
	if wrong != nil {
		if a.Result, a.Problems = failed, strings.Split(wrong.Error(), "\n"); ctx.Err() != nil {
			a.Result = interrupted
		}
		a.Gone = "" // The tool did not end well, so its own word is not enough.
		if err := s.clean(r, a, held); err != nil {
			s.log(r.Key, err.Error())
		}
	}
	s.log(r.Key, a.Result)
	return a.Result == passed, a.save()
}

func (a *Attempt) log() string { return filepath.Join(a.dir, "log.txt") }

// find returns the files of an attempt that fit a pattern below runs. The folder itself is no
// pattern: a root like "release[1]" must not match the runs of "release1".
func (a *Attempt) find(pattern string) ([]string, error) {
	runs := filepath.Join(a.dir, "runs")
	files, err := fs.Glob(os.DirFS(runs), pattern)
	for i, f := range files {
		files[i] = filepath.Join(runs, f)
	}
	return files, err
}

// ledgers returns the folders of the tool with a ledger. Each tool writes it before it creates something.
func (a *Attempt) ledgers() (dirs []string) {
	for _, name := range []string{"ledger.json", "zone.json"} {
		found, _ := a.find("*/" + name)
		for _, f := range found {
			dirs = append(dirs, filepath.Dir(f))
		}
	}
	return dirs
}

// judge reads the evidence. Without an error, the attempt has all proofs of a pass.
func (s *session) judge(r *Run, a *Attempt) error {
	files, err := a.find(r.File)
	if err != nil || len(files) != 1 {
		return fmt.Errorf("%d evidence files, and not one", len(files))
	}
	text, err := os.ReadFile(files[0])
	if err != nil {
		return errors.New("the evidence is not readable")
	}
	var problems []string
	var gone bool
	a.Evidence = files[0]
	if a.Values, gone, problems = r.read(text, a.Image, a.Previous, a.Text); gone && a.Gone == "" {
		a.Gone = "evidence"
	}
	if problems = append(problems, r.placed(text, a.Region)...); len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

// clean starts the cleanup of the tool for everything that an attempt left. It is only
// complete after the proof of the tool. The end of the session does not stop it.
func (s *session) clean(r *Run, a *Attempt, held *os.File) error {
	dirs := []string{""}
	if strings.Contains(r.Cleanup, "{dir}") {
		dirs = a.ledgers()
	}
	for _, dir := range dirs {
		args, err := s.expand(r.Cleanup, a, dir)
		if err == nil {
			err = s.program(context.Background(), args, a, held)
		}
		if err != nil {
			return errors.Join(fmt.Errorf("NOT REMOVED. Read %s, and then start %s again", a.log(), r.Key), a.save())
		}
	}
	a.Gone = "cleanup"
	return a.save()
}

// expand makes the arguments of a command.
func (s *session) expand(command string, a *Attempt, dir string) (args []string, err error) {
	// An attempt of a different start keeps its own images and its own account.
	values := map[string]string{"image": a.Image, "previous": a.Previous, "profile": a.Profile, "registry": a.Registry, "public_registry": s.PublicRegistry,
		"usd": strconv.FormatFloat(a.USD, 'f', -1, 64), "bin": s.Bin, "repo": s.Repo,
		"folder": a.dir, "runs": filepath.Join(a.dir, "runs"), "dir": dir, "cli": s.CLI, "home": s.Home}
	option, value := "", ""
	if a.Region != "" { // Without it, the commands stay the same.
		option, value = " -region "+string(a.Region), " region="+string(a.Region)+" witness_region="+string(second(a.Region))
		values["second"] = string(second(a.Region))
	}
	command = strings.NewReplacer(
		"{region}", option,
		"{common}", "-profile {profile} -registry {registry} -image {image} -allowance-usd {usd}"+option,
		"{program}", "-cli {cli} -home {home}",
		"{readme}", "-cli {cli} -home {home} -profile {profile} -image {image} -public-registry {public_registry} -repo {repo}"+option,
		"{start}", "profile={profile} registry={registry} public_registry={public_registry} image={image} usd={usd} bin={bin} folder={folder} cli={cli} home={home}"+value).Replace(command)
	for _, word := range strings.Fields(command) {
		args = append(args, place.ReplaceAllStringFunc(word, func(name string) string {
			m := place.FindStringSubmatch(name)
			if m[2] == "" {
				return values[m[1]]
			}
			i := slices.IndexFunc(s.runs, func(o *Run) bool { return o.Key == m[2] })
			list, bad := s.attempts(m[2])
			need := s.latest(s.runs[i], list)
			if bad != nil || need == nil || need.Result != passed {
				err = errors.New("the evidence of " + m[2] + " is not there")
				return ""
			}
			if need.Region.Code() != a.Region.Code() {
				err = errors.New("the evidence of " + m[2] + " is from a different region")
				return ""
			}
			return need.Evidence
		}))
	}
	return args, err
}

// program starts one tool. Its output goes only into the log of the attempt.
func (s *session) program(ctx context.Context, args []string, a *Attempt, held *os.File) error {
	out, err := os.OpenFile(a.log(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.ExtraFiles = s.Repo, out, out, []*os.File{held}
	// Ctrl-C reaches only this process, and it sends one signal to the tool.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return errors.New("the tool did not start")
	}
	stop := context.AfterFunc(ctx, func() { cmd.Process.Signal(syscall.SIGTERM) })
	defer stop()
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("the tool ended with %w", err)
	}
	return nil
}
