package reliability

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
)

// ClassPlatform is a run with bunny.net. All other classes are only for tests.
const ClassPlatform = "platform"

// Driver does one run. All fields are necessary.
type Driver struct {
	CLI   host.CLI
	Class string
	Time  host.Timing
	// Shape has the names in the .env file of the credentials.
	Shape host.Shape
	// Log gets each step and each command, but never an output or a secret.
	Log func(string)

	dir     string
	book    *Ledger
	secrets []string
	closed  bool
	steps   []Step
	failed  *Step
	pace    pace
	// odd counts the commands in a container that had no normal end. Only the soak has it.
	odd *atomic.Int64
}

// Step is one part of a test.
type Step struct {
	Name    string            `json:"name"`
	Ended   time.Time         `json:"ended_at"`
	Seconds float64           `json:"seconds"`
	Facts   map[string]string `json:"facts,omitempty"`
}

// Summary is the result of a run. It has no secret and no raw output.
type Summary struct {
	Result   string `json:"result"`
	Track    Track  `json:"track"`
	Class    string `json:"class"`
	Takeover string `json:"automatic_takeover"`
	Fencing  string `json:"fencing"`
	// Refusal is the only refusal that a run on the platform sees.
	Refusal string `json:"product_refusal"`
	Passed  []Step `json:"passed_steps"`
	// Failed is the step that ended the test. Its facts can be incomplete.
	Failed    *Step     `json:"failed_step,omitzero"`
	NotProven []string  `json:"not_proven"`
	Cleanup   string    `json:"cleanup"`
	Problems  string    `json:"problems,omitempty"`
	Ledger    *Ledger   `json:"ledger"`
	Ended     time.Time `json:"ended_at"`
}

// fatal is an error that a new look cannot change.
type fatal struct{ error }

func (f fatal) Unwrap() error { return f.error }

func stop(text string) error { return fatal{platform.Plain(text)} }

// Run does one test in a new folder of root, and always the cleanup. The end of ctx
// stops the test, but not the cleanup.
func (d *Driver) Run(ctx context.Context, root string, c Config) (s Summary, err error) {
	if err := c.Check(); err != nil {
		return s, err
	}
	if d.pace == (pace{}) {
		d.pace = normalPace
	}
	if d.dir, d.book, err = reserve(root, c, d.Class); err != nil {
		return s, err
	}
	d.Log("# Folder of the run: " + d.dir)
	unlock, err := lock(filepath.Join(d.dir, "lock"), "a different process uses this run")
	if err != nil {
		return s, err
	}
	defer unlock()
	s = Summary{Track: c.Track, Class: d.Class, Ledger: d.book, NotProven: notProven(c.Track), Refusal: "not-tested",
		Takeover: "not-implemented: a start with an empty volume refuses, and this run does not test it", Fencing: "not-claimed"}
	defer func() {
		// Also after a panic.
		left := d.cleanup(ctx)
		s.Cleanup, s.Result, s.Ended, s.Passed = "complete", "pass", time.Now().UTC(), d.steps
		s.Failed = d.failed
		if left != nil {
			s.Cleanup = "incomplete"
		}
		for _, step := range d.steps {
			if step.Facts["refusal"] != "" {
				s.Refusal = step.Facts["refusal"] + ": a second start in the same container"
			} else if step.Facts["refused"] != "" {
				s.Refusal = step.Facts["refused"] + ": a new volume outside the database folder"
			}
		}
		if err = errors.Join(err, left); err != nil {
			s.Result, s.Problems = "fail", err.Error()
		}
		text, bad := json.Marshal(s, jsontext.WithIndent("  "), json.Deterministic(true))
		if bad == nil && d.leaks(string(text)) {
			bad = platform.Plain("a secret is in the evidence, so nothing is saved")
		}
		if bad == nil {
			bad = writeSynced(filepath.Join(d.dir, evidenceDir, "summary.json"), text)
		}
		if err = errors.Join(err, bad); err != nil {
			s.Result = "fail"
		}
	}()
	work, cancel := context.WithTimeout(ctx, time.Duration(c.Minutes)*time.Minute)
	defer cancel()
	err = errors.New("the test did not end") // For a panic.
	err = d.test(work)
	return s, err
}

func (d *Driver) test(ctx context.Context) error {
	if err := d.version(ctx); err != nil {
		return err
	}
	switch d.book.Config.Track {
	case Persistence:
		return d.persistence(ctx)
	case S3Outage:
		return d.outage(ctx)
	case Soak:
		return d.soak(ctx)
	case NoVolume:
		return d.noVolume(ctx)
	case WrongFolder:
		return d.wrongFolder(ctx)
	case Events:
		return d.allEvents(ctx)
	case Moves:
		return d.moves(ctx)
	default:
		return d.sidecar(ctx)
	}
}

// step runs one part. Its facts are evidence, so they come only from fields.
func (d *Driver) step(name string, do func() (map[string]string, error)) error {
	d.Log("# " + name)
	begin := time.Now()
	facts, err := do()
	if err != nil {
		if facts == nil {
			facts = map[string]string{}
		}
		d.strangeness(facts)
		d.failed = &Step{name, time.Now().UTC(), time.Since(begin).Seconds(), facts}
		return fmt.Errorf("%s: %w", name, err)
	}
	d.steps = append(d.steps, Step{name, time.Now().UTC(), time.Since(begin).Seconds(), facts})
	return nil
}

// The commands ----------------------------------------------------------------

// permitted has every command that the ledger allows now. Nothing else starts.
func (d *Driver) permitted(dir string, args []string) bool {
	l, profile := d.book, d.book.Config.Profile
	is := func(in, words string, more ...string) bool {
		return dir == in && slices.Equal(args, append(append(strings.Fields(words), more...), "--profile", profile, "--output", "json"))
	}
	if dir == emptyDir && slices.Equal(args, []string{"--version"}) || is(emptyDir, "apps list") || l.Zone != nil && is(emptyDir, "storage zones list") {
		return true
	}
	for _, r := range l.all() {
		if r.Kind != platform.App || r.State != Owned {
			continue
		}
		if is(emptyDir, "apps show --id", r.ID) || is(emptyDir, "apps volumes list --id", r.ID) || is(emptyDir, "apps endpoints list --id", r.ID) ||
			is(emptyDir, "api GET", "/mc/apps/"+r.ID) || is(emptyDir, "apps undeploy --id", r.ID, "--force") ||
			d.closed && is(emptyDir, "apps delete --id", r.ID, "--force") {
			return true
		}
	}
	if z := l.Zone; z != nil {
		if d.closed && z.State == Owned && is(emptyDir, "storage zones delete", z.ID, "--force") {
			return true
		}
		if !d.closed && (z.State == Creating && is(emptyDir, "storage zones create", z.Name, "--region", region, "--tier", tier, "--s3", "--no-link", "--force") ||
			z.State == Owned && is(keyDir, "storage zones credentials", z.ID, "--connection", "s3", "--save-env")) {
			return true
		}
	}
	if d.closed {
		return false
	}
	if is(appDir, "apps deploy --container "+database) {
		return l.App.State == Creating || l.App.State == Owned && !l.StartAsked.IsZero() && !l.Started
	}
	inside := func(r *Resource, container string) bool {
		head := d.head(container)
		return dir == emptyDir && r.State == Owned && r.Pod != "" && len(args) == len(head)+1 && slices.Equal(args[:len(head)], head)
	}
	log := func(r *Resource) bool {
		return r.State == Owned && len(args) > 2 && logPath.MatchString(args[2]) && strings.HasPrefix(args[2], "/mc/apps/"+r.ID+"/logs?") && is(emptyDir, "api GET", args[2])
	}
	if l.Hook != nil && (l.Hook.State == Creating && is(hookDir, "apps deploy --container "+receiver) || inside(l.Hook, receiver) || log(l.App)) || l.Config.Track == Moves && log(l.App) {
		return true
	}
	if l.Bare != nil && (l.Bare.State == Creating && is(bareDir, "apps deploy --container "+database) || log(l.App) || log(l.Bare)) {
		return true
	}
	return slices.ContainsFunc(l.target(*l.App).Containers, func(c platform.TargetContainer) bool { return inside(l.App, c.Name) })
}

func (d *Driver) head(container string) []string {
	a := d.book.App
	if container == receiver {
		a = d.book.Hook
	}
	return []string{"apps", "console", "--id", a.ID, "--pod", a.Pod, "--container", container, "--profile", d.book.Config.Profile, "--", "bash", "-c"}
}

func (d *Driver) call(ctx context.Context, dir string, limit time.Duration, args []string, shown string) (host.Reply, error) {
	if d.leaks(strings.Join(args, "\x00")) {
		return host.Reply{}, stop("a secret must not be in a command")
	}
	if !d.permitted(dir, args) {
		return host.Reply{}, stop("the command is not permitted at this moment of the run")
	}
	if err := ctx.Err(); err != nil {
		return host.Reply{}, err
	}
	d.Log("bunny " + shown)
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return d.CLI.Run(ctx, filepath.Join(d.dir, dir), args)
}

func (d *Driver) command(op platform.Op, r *Resource) ([]string, error) {
	c, err := platform.Spec{Profile: d.book.Config.Profile, StorageRegion: region, StorageTier: tier}.
		Command(op, platform.Resource{ID: r.ID, Name: r.Name, App: r.ID})
	if err != nil {
		return nil, fatal{err}
	}
	return c.Args(), nil
}

// read returns the output of a command that changes nothing.
func (d *Driver) read(ctx context.Context, op platform.Op, r *Resource) (host.Reply, error) {
	args, err := d.command(op, r)
	if err != nil {
		return host.Reply{}, err
	}
	reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
	if err == nil && reply.Code != 0 && op != platform.GetApp {
		err = platform.Plain(fmt.Sprintf("%s: the CLI ended with the code %d", op, reply.Code))
	}
	return reply, err
}

// change drops the output, because it can have secrets and proves nothing. The end
// of ctx does not cut a change that started.
func (d *Driver) change(ctx context.Context, dir string, args []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	reply, err := d.call(context.WithoutCancel(ctx), dir, d.Time.Change, args, strings.Join(args, " "))
	if err == nil && reply.Code != 0 {
		err = platform.Plain(fmt.Sprintf("%s: the CLI ended with the code %d. Its text is not shown", strings.Join(args[:2], " "), reply.Code))
	}
	return err
}

func (d *Driver) leaks(text string) bool {
	return slices.ContainsFunc(d.secrets, func(s string) bool { return strings.Contains(text, s) })
}

func (d *Driver) save() error { return d.book.save(d.dir) }

// until looks again until the step is done. The error is the one of the last look.
func (d *Driver) until(ctx context.Context, limit time.Duration, what string, look func() (bool, error)) error {
	for end := time.Now().Add(limit); ; {
		done, err := look()
		if f, ok := errors.AsType[fatal](err); ok {
			return f
		}
		if ctx.Err() != nil {
			return errors.Join(platform.Plain("no "+what+" before the time limit or a stop"), ctx.Err())
		}
		if done && err == nil {
			return nil
		}
		if err != nil {
			d.Log("# " + err.Error())
		}
		if time.Now().After(end) {
			return errors.Join(platform.Plain("no "+what+" in "+limit.String()), err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(d.Time.Poll):
		}
	}
}

func (d *Driver) version(ctx context.Context) error {
	reply, err := d.call(ctx, emptyDir, d.Time.Call, []string{"--version"}, "--version")
	if err != nil {
		return err
	}
	line, _, _ := bytes.Cut(reply.Out, []byte("\n"))
	if words := strings.Fields(string(line)); reply.Code != 0 || len(words) != 2 || words[0] != platform.HelpVersion {
		return platform.Plain("the CLI does not have the version " + platform.HelpVersion)
	}
	return nil
}

// The resources ---------------------------------------------------------------

// find looks in the complete account for exactly this resource, and learns its ID.
// The name is random, and no resource had it before the run.
func (d *Driver) find(ctx context.Context, r *Resource) (bool, error) {
	op := platform.ListApps
	if r.Kind == platform.Zone {
		op = platform.ListZones
	}
	reply, err := d.read(ctx, op, &Resource{})
	if err != nil {
		return false, err
	}
	list, err := platform.ParseList(op, reply.Out)
	if err != nil {
		return false, err
	}
	there := false
	for _, x := range list {
		if r.ID != "" && (x.ID == r.ID && x.Name != r.Name || x.Name == r.ID) {
			return false, stop(r.Name + ": the ID and the name do not belong together, so nothing is changed")
		}
		if x.Name != r.Name {
			continue
		}
		if !r.usableID(x.ID) {
			return false, stop(r.Name + ": the ID does not have the known form. A person must look at it")
		}
		switch {
		case x.ID == r.ID:
			there = true
		case r.ID == "" && r.State == Creating:
			r.ID, r.State, there = x.ID, Owned, true
			if err := d.save(); err != nil {
				return false, err
			}
		case r.ID == "":
			return true, nil // The name is not free.
		case slices.ContainsFunc(d.book.all(), func(o *Resource) bool { return o.ID == x.ID }):
		case r.Name == d.book.App.Name && !d.book.StartAsked.IsZero():
			d.book.Extra = append(d.book.Extra, &Resource{Kind: platform.App, Name: r.Name, State: Owned, ID: x.ID, Began: d.book.StartAsked})
			if err := d.save(); err != nil {
				return false, err
			}
			if !d.closed {
				return false, stop(r.Name + ": the start created a second app. The cleanup removes both")
			}
		default:
			return false, stop(r.Name + ": more than one resource has this name. A person must look at them")
		}
	}
	return there, nil
}

// create proves that the name is free, and saves the intent. After an error, the
// resource can still exist, so the test stops, and the cleanup looks for it.
func (d *Driver) create(ctx context.Context, r *Resource, dir string, args []string) error {
	if there, err := d.find(ctx, r); err != nil {
		return err
	} else if there {
		return stop("a resource already has the name " + r.Name)
	}
	r.State, r.Began = Creating, time.Now().UTC()
	if err := d.save(); err != nil {
		return err
	}
	if err := d.change(ctx, dir, args); err != nil {
		return err
	}
	return d.until(ctx, d.Time.Ready, "sign of "+r.Name, func() (bool, error) { return d.find(ctx, r) })
}

func (d *Driver) deployArgs(container string) []string {
	return []string{"apps", "deploy", "--container", container, "--profile", d.book.Config.Profile, "--output", "json"}
}

// deploy writes the settings and the secrets into a private folder, and starts the
// CLI there. So no secret is an argument. The folder stays for start.
func (d *Driver) deploy(ctx context.Context, endpoint string, known map[string]string) error {
	settings, names, err := d.book.settings(endpoint)
	if err != nil {
		return err
	}
	if err := d.private(appDir, settings, names, known); err != nil {
		return err
	}
	if err := d.create(ctx, d.book.App, appDir, d.deployArgs(database)); err != nil {
		return err
	}
	return d.until(ctx, d.Time.Ready, "ready app", func() (bool, error) { return true, d.live(ctx) })
}

// private writes bunny.jsonc and .env. A secret that is not known gets a random value.
func (d *Driver) private(dir string, settings []byte, names []string, known map[string]string) error {
	path := filepath.Join(d.dir, dir)
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	var env strings.Builder
	for _, name := range names {
		value := known[name]
		if value == "" {
			value = randomHex(24)
		}
		d.secrets = append(d.secrets, value)
		fmt.Fprintf(&env, "%s=%s\n", name, value)
	}
	if d.leaks(string(settings)) {
		return stop("a secret must not be in bunny.jsonc")
	}
	return errors.Join(os.WriteFile(filepath.Join(path, "bunny.jsonc"), settings, 0o600),
		os.WriteFile(filepath.Join(path, ".env"), []byte(env.String()), 0o600))
}

// live proves the exact app: ID, name, digests, registry, one pod, one attached
// volume, and no endpoint. A volume with a different ID ends the test.
func (d *Driver) live(ctx context.Context) error {
	r := d.book.App
	if there, err := d.find(ctx, r); err != nil || !there {
		return errors.Join(err, platform.Plain("the app is not in the list"))
	}
	var a platform.Answers
	var err error
	if a.Endpoints, err = d.noEndpoint(ctx, r); err != nil {
		return err
	}
	for _, x := range []struct {
		op   platform.Op
		into *[]byte
	}{{platform.ShowApp, &a.Show}, {platform.GetApp, &a.Get}} {
		reply, err := d.read(ctx, x.op, r)
		if err != nil {
			return err
		}
		*x.into = reply.Out
	}
	list, text, err := d.volumes(ctx, r)
	if err != nil {
		return err
	}
	if len(list) == 0 && r.Volume != "" {
		return platform.Plain("the volume is not in the list")
	}
	if a.Volumes = text; d.book.Config.Track == WrongFolder {
		if a.Volumes, err = d.elsewhere(r, list, text); err != nil {
			return err
		}
	}
	want := *r
	want.Pod = "" // A restart can give a new pod.
	found, err := d.book.target(want).Compare(a)
	if err != nil {
		return err
	}
	r.Volume, r.Pod = found.Volume.ID, found.Pod
	return d.save()
}

// noEndpoint proves that the app has no endpoint, and returns the answer.
func (d *Driver) noEndpoint(ctx context.Context, r *Resource) ([]byte, error) {
	reply, err := d.read(ctx, platform.ListEndpoints, r)
	if err != nil {
		return nil, err
	}
	var endpoints []jsontext.Value
	if json.Unmarshal(reply.Out, &endpoints) != nil || endpoints == nil || len(endpoints) > 0 {
		return nil, stop("there is no proof that the app has no endpoint")
	}
	return reply.Out, nil
}

type volume struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Attached *int    `json:"attachedInstancesCount"`
	Size     float64 `json:"size"`
	// Mounts has one entry for each container with the volume.
	Mounts []struct {
		Container string `json:"containerName"`
		Folder    string `json:"mountPath"`
	} `json:"mounts"`
}

func (d *Driver) volumes(ctx context.Context, r *Resource) (list []volume, text []byte, err error) {
	reply, err := d.read(ctx, platform.ListVolumes, r)
	if err != nil {
		return nil, nil, err
	}
	if json.Unmarshal(reply.Out, &list) != nil || list == nil {
		return nil, nil, platform.Plain("the list of the volumes does not have the known form")
	}
	planned := d.book.volumes(r)
	for _, v := range list {
		id, ok := planned[v.Name]
		delete(planned, v.Name) // A second volume with this name is not planned.
		if !ok || !identity.MatchString(v.ID) || id != "" && v.ID != id {
			return nil, nil, stop(r.Name + ": the app has a volume that is not planned, so nothing is changed")
		}
	}
	return list, reply.Out, nil
}

// stopApp stops the app, and proves several times that no instance runs, and that
// its volume is still there but not attached. This is no proof for a takeover.
func (d *Driver) stopApp(ctx context.Context) error {
	r := d.book.App
	if err := d.until(ctx, d.Time.Ready, "ready app", func() (bool, error) { return true, d.live(ctx) }); err != nil {
		return err
	}
	args, err := d.command(platform.UndeployApp, r)
	if err != nil {
		return err
	}
	// A stop can repeat. After a lost answer, only the looks decide.
	var sent error
	for range 3 {
		if sent = d.change(ctx, emptyDir, args); sent == nil {
			break
		} else if _, ok := errors.AsType[fatal](sent); ok {
			return sent
		}
	}
	looks := 0
	if err := d.until(ctx, d.Time.Ready, "complete stop", func() (bool, error) {
		looks++
		if err := d.stopped(ctx, r); err != nil {
			looks = 0
			return false, err
		}
		return looks >= d.Time.Looks, nil
	}); err != nil {
		return errors.Join(sent, err)
	}
	return nil
}

func (d *Driver) stopped(ctx context.Context, r *Resource) error {
	reply, err := d.read(ctx, platform.ShowApp, r)
	if err != nil {
		return err
	}
	var app struct {
		ID        string            `json:"id"`
		Name      string            `json:"name"`
		Status    string            `json:"status"`
		Instances *[]jsontext.Value `json:"containerInstances"`
	}
	if json.Unmarshal(reply.Out, &app) != nil {
		return platform.Plain("apps show does not have the known form")
	}
	if app.ID != r.ID || app.Name != r.Name {
		return stop("the platform shows a different app")
	}
	list, _, err := d.volumes(ctx, r)
	if err != nil {
		return err
	}
	if app.Status != "inactive" || app.Instances == nil || len(*app.Instances) > 0 {
		return platform.Plain("an instance can still run")
	}
	if len(list) != 1 || list[0].Attached == nil || *list[0].Attached != 0 {
		return platform.Plain("the volume is missing, or still attached")
	}
	return nil
}

// startApp deploys again in the folder of the first deployment. The CLI must know
// the app there: without its ID in the folder, a deployment could create a new app.
func (d *Driver) startApp(ctx context.Context) error {
	if err := d.until(ctx, d.Time.Ready, "answer about the stopped app", func() (bool, error) {
		there, err := d.find(ctx, d.book.App)
		if err == nil && !there {
			err = stop("the stopped app does not exist")
		}
		return true, err
	}); err != nil {
		return err
	}
	if !d.linked() {
		return stop("BLOCKED: the CLI did not save the ID of the app in its folder, so a start could create a second app")
	}
	d.book.StartAsked = time.Now().UTC()
	if err := d.save(); err != nil {
		return err
	}
	if d.book.Config.Track == Moves {
		if err := d.newImage(); err != nil {
			return err
		}
	}
	// Nobody sends the start a second time. After a lost answer, the exact app decides.
	sent := d.change(ctx, appDir, d.deployArgs(database))
	if _, ok := errors.AsType[fatal](sent); ok {
		return sent
	}
	if d.book.Started = sent == nil; d.book.Started {
		if err := d.save(); err != nil {
			return err
		}
	}
	if err := d.until(ctx, d.Time.Ready, "ready app after the start", func() (bool, error) { return true, d.live(ctx) }); err != nil {
		return errors.Join(sent, err)
	}
	if d.book.Started {
		return nil
	}
	d.book.Started = true
	return d.save()
}

// newImage changes the image and its registry, and nothing else. The CLI takes the registry of
// a second deployment only from its own file, and not from bunny.jsonc or --registry.
func (d *Driver) newImage() error {
	settings, _, err := d.book.settings("")
	if err != nil {
		return err
	}
	link := filepath.Join(d.dir, appDir, ".bunny", "app.json")
	text, err := os.ReadFile(link)
	if err != nil {
		return err
	}
	var saved map[string]any
	if err := json.Unmarshal(text, &saved); err != nil {
		return err
	}
	containers, _ := saved["containers"].(map[string]any)
	db, _ := containers[database].(map[string]any)
	if db == nil {
		return stop("BLOCKED: the CLI did not save the container of the database")
	}
	db["registry"] = d.book.Config.Registry
	if text, err = json.Marshal(saved); err != nil {
		return err
	}
	return errors.Join(os.WriteFile(link, text, 0o600), os.WriteFile(filepath.Join(d.dir, appDir, "bunny.jsonc"), settings, 0o600))
}

// linked looks for the exact ID in the files that the CLI saves.
func (d *Driver) linked() bool {
	found, id := false, regexp.MustCompile(`(^|[^A-Za-z0-9_-])`+regexp.QuoteMeta(d.book.App.ID)+`($|[^A-Za-z0-9_-])`)
	filepath.WalkDir(filepath.Join(d.dir, appDir), func(path string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() && e.Name() != ".env" {
			text, _ := os.ReadFile(path)
			found = found || id.Match(text)
		}
		return nil
	})
	return found
}

// The cleanup -----------------------------------------------------------------

// Cleanup continues the cleanup of a run that did not end, for example after
// SIGKILL. It creates nothing.
func (d *Driver) Cleanup(ctx context.Context, dir string) error {
	if !filepath.IsAbs(dir) {
		return platform.Plain("the folder of the run needs an absolute path")
	}
	unlock, err := lock(filepath.Join(dir, "lock"), "a different process uses this run")
	if err != nil {
		return err
	}
	defer unlock()
	if d.book, err = loadLedger(dir); err != nil {
		return err
	}
	if d.dir = dir; d.book.Class != d.Class {
		return platform.Plain("a simulation and a real run must stay apart")
	}
	os.RemoveAll(filepath.Join(dir, privateDir)) // Also with a wrong CLI. cleanup reports an error.
	if err := d.version(ctx); err != nil {
		return err
	}
	return d.cleanup(ctx)
}

// cleanup removes everything that this run created, or perhaps created. The end of
// ctx does not stop it.
func (d *Driver) cleanup(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.Time.Cleanup)
	defer cancel()
	d.Log("# Clean up")
	d.closed = true
	var problems []error
	if os.RemoveAll(filepath.Join(d.dir, privateDir)) != nil {
		problems = append(problems, platform.Plain("delete the folder private yourself: it has secrets"))
	}
	// A start without an answer can create a second app later.
	if !d.book.StartAsked.IsZero() && !d.book.Started && d.book.App.State == Owned {
		late := d.book.StartAsked.Add(d.Time.Late)
		if err := d.until(ctx, max(time.Until(late), 0)+d.Time.Gone, "end of the wait for a second app", func() (bool, error) {
			_, err := d.find(ctx, d.book.App)
			return len(d.book.Extra) > 0 || time.Now().After(late), err
		}); err != nil {
			problems = append(problems, err)
		}
	}
	// Extra can become longer during the loop.
	for done := map[*Resource]bool{}; ; {
		i := slices.IndexFunc(d.book.all(), func(r *Resource) bool { return !done[r] })
		if i < 0 {
			break
		}
		r := d.book.all()[i]
		done[r] = true
		if r.State == Planned || r.State == Gone {
			continue
		}
		if err := d.remove(ctx, r); err != nil {
			problems = append(problems, fmt.Errorf("NOT REMOVED: %s %s, ID %q: %w", r.Kind, r.Name, r.ID, err))
		}
	}
	d.book.Closed = len(problems) == 0
	return errors.Join(append(problems, d.save())...)
}

func (d *Driver) remove(ctx context.Context, r *Resource) error {
	if r.ID == "" {
		late := r.Began.Add(d.Time.Late)
		if err := d.until(ctx, max(time.Until(late), 0)+d.Time.Gone, "answer about "+r.Name, func() (bool, error) {
			there, err := d.find(ctx, r)
			return there || time.Now().After(late), err
		}); err != nil {
			return err
		}
		if r.ID == "" {
			return d.gone(ctx, r)
		}
	}
	ops := []platform.Op{platform.UndeployApp, platform.DeleteApp}
	if r.Kind == platform.Zone {
		ops = []platform.Op{platform.DeleteZone}
	}
	var failed error
	for _, op := range ops {
		for range 3 { // A failed change can still have an effect, so look first.
			there := false
			if err := d.until(ctx, d.Time.Gone, "answer about "+r.Name, func() (_ bool, err error) {
				if there, err = d.find(ctx, r); err == nil && there && r.Kind == platform.App {
					_, _, err = d.volumes(ctx, r)
				}
				return true, err
			}); err != nil {
				return err
			}
			if !there {
				failed = nil
				break
			}
			args, err := d.command(op, r)
			if err != nil {
				return err
			}
			if failed = d.change(ctx, emptyDir, args); failed == nil {
				break
			}
		}
	}
	return errors.Join(d.gone(ctx, r), failed)
}

// gone needs several looks that find nothing. A failed look never counts.
func (d *Driver) gone(ctx context.Context, r *Resource) error {
	looks := 0
	err := d.until(ctx, d.Time.Gone, "proof that it does not exist", func() (bool, error) {
		looks++
		there, err := d.find(ctx, r)
		if err == nil && !there && r.Kind == platform.App && r.ID != "" {
			err = d.nothingLeft(ctx, r)
		}
		if err != nil || there {
			looks = 0
			return false, err
		}
		return looks >= d.Time.Looks, nil
	})
	if err != nil {
		return err
	}
	r.State = Gone
	return d.save()
}

// nothingLeft wants the recorded 404 for this exact app, and an empty list of its
// volumes. The empty list alone proves nothing.
func (d *Driver) nothingLeft(ctx context.Context, r *Resource) error {
	reply, err := d.read(ctx, platform.GetApp, r)
	if err != nil {
		return err
	}
	var no struct {
		Status int `json:"status"`
		Error  struct {
			Title    string `json:"title"`
			Status   int    `json:"status"`
			Instance string `json:"instance"`
		} `json:"error"`
	}
	if reply.Code != platform.NotFoundCode || json.Unmarshal(reply.Out, &no) != nil || no.Status != 404 || no.Error.Status != 404 ||
		no.Error.Title != "Not Found" || no.Error.Instance != "/v3/apps/"+r.ID {
		return platform.Plain("the exact read of the app is no proof that it is gone")
	}
	list, _, err := d.volumes(ctx, r)
	if err == nil && len(list) > 0 {
		err = platform.Plain("the volume still exists")
	}
	return err
}
