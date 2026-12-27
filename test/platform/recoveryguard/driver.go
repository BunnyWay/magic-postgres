package recoveryguard

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

// Driver does one run. All fields are necessary.
type Driver struct {
	CLI   host.CLI
	Class string
	Time  host.Timing
	// Log gets each step and each command, but never an output or a secret.
	Log func(string)

	// S3 reads the zone for the restore cases. Nil is a normal client.
	S3 S3Client

	config Config
	// units has all apps. The source is the first one, and guard is the second one.
	units []*unit
	// RemoveDocker removes what a run left in Docker on this computer. Nil is the real one.
	RemoveDocker func(run string) error

	source, guard *unit
	endpoint, key string
	passphrase    string
	// plain leaves the passphrase out, so the backups have no encryption.
	plain   bool
	secrets []string
	steps   []reliability.Step
}

// Summary is the result of a run. It has no secret and no raw output.
type Summary struct {
	Result string `json:"result"`
	Class  string `json:"class"`
	Image  string `json:"image"`
	// Refusal is the code of the refusal with a backup and without an approval.
	Refusal   string              `json:"refusal"`
	Restore   string              `json:"restore"`
	Takeover  string              `json:"automatic_takeover"`
	Fencing   string              `json:"fencing"`
	Passed    []reliability.Step  `json:"passed_steps"`
	NotProven []string            `json:"not_proven"`
	Cleanup   string              `json:"cleanup"`
	Problems  string              `json:"problems,omitempty"`
	Source    *reliability.Ledger `json:"source"`
	Guard     *reliability.Ledger `json:"guard"`
	Ended     time.Time           `json:"ended_at"`
}

// fatal is an error that a new look cannot change.
type fatal struct{ error }

func (f fatal) Unwrap() error { return f.error }

func stop(text string) error { return fatal{platform.Plain(text)} }

// outcome is the end of a run.
type outcome struct {
	result, cleanup, problems string
	ended                     time.Time
}

// session does the test in new folders of root, one for each app, and always the
// cleanup. The end of ctx stops the test, but not the cleanup. summary returns what goes
// into the file.
func (d *Driver) session(ctx context.Context, root string, c Config, apps int, file string, test func(context.Context) error, summary func(outcome) any) (err error) {
	if err := c.Check(); err != nil {
		return err
	}
	if err := d.reserve(root, c, apps); err != nil {
		return err
	}
	var folders []string
	var unlock []func()
	for _, u := range d.units {
		folders = append(folders, u.dir)
		free, err := lock(filepath.Join(u.dir, "lock"))
		if err != nil {
			return err
		}
		unlock = append(unlock, free)
	}
	d.Log("# Folders of the run, with the source first: " + strings.Join(folders, " "))
	defer func() {
		// Also after a panic. The cleanup takes the locks again.
		for _, free := range unlock {
			free()
		}
		left := d.cleanup(ctx)
		end := outcome{result: "pass", cleanup: "complete", ended: time.Now().UTC()}
		if left != nil {
			end.cleanup = "incomplete"
		}
		if err = errors.Join(err, left); err != nil {
			end.result, end.problems = "fail", err.Error()
		}
		s := summary(end)
		text, bad := json.Marshal(s)
		if bad == nil && d.leaks(string(text)) {
			bad = platform.Plain("a secret is in the result, so nothing is saved")
		}
		if bad == nil {
			bad = save(filepath.Join(d.source.dir, file), s)
		}
		err = errors.Join(err, bad)
	}()
	work, cancel := context.WithTimeout(ctx, time.Duration(c.Minutes)*time.Minute)
	defer cancel()
	err = errors.New("the test did not end") // For a panic.
	return test(work)
}

// Run does the test, and always the cleanup.
func (d *Driver) Run(ctx context.Context, root string, c Config) (s Summary, err error) {
	err = d.session(ctx, root, c, 2, ResultFile, d.test, func(end outcome) any {
		s = Summary{Result: end.result, Class: d.Class, Image: c.Image, Refusal: "not-tested", Restore: "not-tested", Takeover: "not-tested",
			Fencing: "not-claimed", Passed: d.steps, NotProven: NotProven, Cleanup: end.cleanup, Problems: end.problems,
			Source: d.source.book, Guard: d.guard.book, Ended: end.ended}
		for _, step := range d.steps {
			if step.Name == cases("")[0].name {
				s.Refusal = step.Facts["refused"]
			}
		}
		return s
	})
	if err != nil {
		s.Result = "fail"
	}
	return s, err
}

func (d *Driver) test(ctx context.Context) error {
	if err := d.version(ctx, d.source); err != nil {
		return err
	}
	var before map[string]string
	for _, p := range []struct {
		name string
		do   func() (map[string]string, error)
	}{
		{"Create one zone without a pull zone", func() (map[string]string, error) { return d.zone(ctx) }},
		{"Start the source in the empty zone, and wait for its first backup", func() (map[string]string, error) { return d.fill(ctx) }},
		{"Stop the source", func() (map[string]string, error) { return nil, d.stopUnit(ctx, d.source) }},
		{"Create the guard app with a new volume, and keep it idle", func() (_ map[string]string, err error) {
			before, err = d.idle(ctx)
			return before, err
		}},
	} {
		if err := d.step(p.name, p.do); err != nil {
			return err
		}
	}
	for _, x := range cases(d.source.book.Run) {
		if err := d.step(x.name, func() (map[string]string, error) {
			got, after, err := d.try(ctx, x, before)
			if err != nil {
				return nil, err
			}
			before = after
			facts := maps.Clone(after)
			maps.Copy(facts, got)
			return facts, nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// step runs one part. Its facts are evidence, so they come only from known fields.
func (d *Driver) step(name string, do func() (map[string]string, error)) error {
	d.Log("# " + name)
	at := time.Now()
	facts, err := do()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	d.steps = append(d.steps, reliability.Step{Name: name, Ended: time.Now().UTC(), Seconds: time.Since(at).Seconds(), Facts: facts})
	return nil
}

// The steps -------------------------------------------------------------------

func (d *Driver) zone(ctx context.Context) (map[string]string, error) {
	z := d.source.book.Zone
	if err := d.create(ctx, d.source, z, emptyDir, d.zoneArgs()); err != nil {
		return nil, err
	}
	if err := d.isolated(ctx); err != nil {
		return nil, err
	}
	return map[string]string{"zone": z.ID}, d.credentials(ctx)
}

func (d *Driver) fill(ctx context.Context) (map[string]string, error) {
	if !d.plain {
		d.passphrase = randomHex(24)
	}
	if err := d.deploy(ctx, d.source); err != nil {
		return nil, err
	}
	err := d.until(ctx, d.Time.Ready, "first backup", func() error {
		out, err := d.inside(ctx, d.source, d.Time.Call, "status", statusScript)
		if err == nil && !(lastBackup.MatchString(out) && calmFiles.MatchString(out) && noGaps.MatchString(out)) {
			err = platform.Plain("the status shows no complete backup")
		}
		return err
	})
	return map[string]string{"app": d.source.book.App.ID, "volume": d.source.book.App.Volume}, err
}

// stopUnit proves several times that no instance of an app runs. This only keeps S3
// quiet for the comparison. It is no proof for a takeover.
func (d *Driver) stopUnit(ctx context.Context, u *unit) error {
	if _, err := d.exact(ctx, u); err != nil {
		return err
	}
	if err := d.change(ctx, u, emptyDir, d.stopArgs(u)); err != nil {
		return err
	}
	looks := 0
	return d.until(ctx, d.Time.Ready, "complete stop", func() error {
		if err := d.inactive(ctx, u); err != nil {
			looks = 0
			return err
		}
		if looks++; looks < d.Time.Looks {
			return platform.Plain("more looks are necessary")
		}
		u.stopped = true
		return nil
	})
}

// notIdle is a hint, because no run on the platform used a command yet.
const notIdle = platform.Plain("BLOCKED if the command in bunny.jsonc does not replace the program of the image. See the README")

func (d *Driver) idle(ctx context.Context) (look map[string]string, err error) {
	d.guard.command = idle
	if err := d.deploy(ctx, d.guard); err != nil {
		return nil, errors.Join(err, notIdle)
	}
	if v := d.guard.book.App.Volume; v == "" || v == d.source.book.App.Volume {
		return nil, stop("the guard app has the volume of the source")
	}
	err = d.until(ctx, d.Time.Ready, "idle container", func() error {
		got, err := d.ask(ctx, d.guard, d.Time.Call, "idle", heldScript, "held")
		if err == nil && got["held"] != "yes" {
			err = stop("the first program of the container is a different one")
		}
		return err
	})
	if err != nil {
		return nil, errors.Join(err, notIdle)
	}
	// Two equal looks prove that nobody writes to S3 any more.
	err = d.until(ctx, d.Time.Ready, "quiet S3", func() error {
		last := look
		if look, err = d.look(ctx); err != nil {
			return err
		}
		if !maps.Equal(look, last) {
			return platform.Plain("the last two looks are different")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if look["volume"] != "attached" || look["entries"] != "0" || look["database"] != "no" || look["ticket"] != "no" {
		return nil, stop("the volume of the guard app is not attached, or not empty")
	}
	if look["backups"] != "1" || look["files"] != look["old_files"] {
		return nil, stop("S3 does not have exactly the place of the source with one full backup")
	}
	return look, nil
}

// try starts the image one time. Nobody repeats it after a lost answer.
func (d *Driver) try(ctx context.Context, x test, before map[string]string) (got, after map[string]string, err error) {
	name, _, _ := strings.Cut(d.endpoint, ":")
	if x.closed {
		if _, err := d.ask(ctx, d.guard, d.Time.Call, "close S3", closeScript(name), "hosts"); err != nil {
			return nil, nil, err
		}
	}
	if got, err = d.ask(ctx, d.guard, caseLimit, "start the image: "+x.name, caseScript(x.env, x.until, x.seconds),
		"code", "ended", "opened", "refused", "messages", "postgres"); err != nil {
		return nil, nil, err
	}
	if x.closed {
		if _, err := d.ask(ctx, d.guard, d.Time.Call, "open S3", openScript, "hosts"); err != nil {
			return nil, nil, err
		}
	}
	if after, err = d.look(ctx); err != nil {
		return nil, nil, err
	}
	return got, after, x.check(got, before, after)
}

// The commands ----------------------------------------------------------------

func (d *Driver) tail() []string { return []string{"--profile", d.config.Profile, "--output", "json"} }

func (d *Driver) deployArgs() []string {
	return append([]string{"apps", "deploy", "--container", database}, d.tail()...)
}

func (d *Driver) zoneArgs() []string {
	return append([]string{"storage", "zones", "create", d.source.book.Zone.Name, "--region", region, "--tier", tier, "--s3", "--no-link", "--force"}, d.tail()...)
}

func (d *Driver) keyArgs() []string {
	return append([]string{"storage", "zones", "credentials", d.source.book.Zone.ID, "--connection", "s3", "--save-env"}, d.tail()...)
}

func (d *Driver) stopArgs(u *unit) []string {
	return append([]string{"apps", "undeploy", "--id", u.book.App.ID, "--force"}, d.tail()...)
}

func (d *Driver) restartArgs(u *unit) []string {
	return append([]string{"apps", "restart", "--id", u.book.App.ID}, d.tail()...)
}

// approveArgs is the only setting that the test changes in a command. It is no secret.
func (d *Driver) approveArgs(u *unit) []string {
	return append([]string{"apps", "env", "set", approvalName, u.approval, "--id", u.book.App.ID, "--container", database}, d.tail()...)
}

func (d *Driver) forgetArgs(u *unit, name string) []string {
	return append([]string{"apps", "env", "remove", name, "--id", u.book.App.ID, "--container", database}, d.tail()...)
}

// free tells if an app can start: the source and each other app with the same place in
// S3 must have the proof of a stop. Before a new start of the source, all others need it.
func (d *Driver) free(u *unit) bool {
	return !slices.ContainsFunc(d.units, func(o *unit) bool {
		return o != u && !o.stopped && (o == d.source ||
			o.book.App.State != reliability.Planned && (u == d.source || o.env["BACKUP_NAME"] == u.env["BACKUP_NAME"]))
	})
}

// permitted has every command of the test, and none of them deletes. The cleanup has
// its own list, in the package reliability.
func (d *Driver) permitted(u *unit, dir string, args []string) bool {
	a, z := u.book.App, d.source.book.Zone
	is := func(want []string) bool { return slices.Equal(args, want) }
	reads := func(words ...string) bool { return is(append(words, d.tail()...)) }
	switch dir {
	case appDir:
		first := a.State == reliability.Creating && (u != d.source || z.State == reliability.Owned)
		again := a.State == reliability.Owned && u.stopped && !u.book.StartAsked.IsZero() && !u.book.Started
		return is(d.deployArgs()) && (first || again) && d.free(u)
	case keyDir:
		return u == d.source && z.State == reliability.Owned && is(d.keyArgs())
	case emptyDir:
	default:
		return false
	}
	switch {
	case is([]string{"--version"}), reads("apps", "list"), reads("storage", "zones", "list"):
		return true
	case z.State == reliability.Creating && is(d.zoneArgs()):
		return u == d.source
	case a.State != reliability.Owned || a.ID == "":
		return false
	case u == d.source && !u.stopped && is(d.restartArgs(u)):
		return true
	case (u == d.source || u.approval != "") && !u.stopped && is(d.stopArgs(u)):
		return true
	case u != d.source && u.approval != "" && !u.stopped && (is(d.approveArgs(u)) || is(d.restartArgs(u)) ||
		is(d.forgetArgs(u, approvalName)) || is(d.forgetArgs(u, momentName))):
		return true
	}
	if head := d.head(u); a.Pod != "" && len(args) == len(head)+1 && slices.Equal(args[:len(head)], head) {
		return true
	}
	return reads("apps", "show", "--id", a.ID) || reads("apps", "volumes", "list", "--id", a.ID) ||
		reads("apps", "endpoints", "list", "--id", a.ID) || reads("api", "GET", "/mc/apps/"+a.ID)
}

func (d *Driver) call(ctx context.Context, u *unit, dir string, limit time.Duration, args []string, shown string) (host.Reply, error) {
	if d.leaks(strings.Join(args, "\x00")) {
		return host.Reply{}, stop("a secret must not be in a command")
	}
	if !d.permitted(u, dir, args) {
		return host.Reply{}, stop("the command is not permitted at this moment of the run")
	}
	if err := ctx.Err(); err != nil {
		return host.Reply{}, err
	}
	d.Log("bunny " + shown)
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return d.CLI.Run(ctx, filepath.Join(u.dir, dir), args)
}

func (d *Driver) read(ctx context.Context, u *unit, op platform.Op) ([]byte, error) {
	c, err := platform.Spec{Profile: d.config.Profile}.Command(op, platform.Resource{ID: u.book.App.ID, App: u.book.App.ID})
	if err != nil {
		return nil, fatal{err}
	}
	reply, err := d.call(ctx, u, emptyDir, d.Time.Call, c.Args(), strings.Join(c.Args(), " "))
	if err == nil && reply.Code != 0 {
		err = platform.Plain(fmt.Sprintf("%s: the CLI ended with the code %d", op, reply.Code))
	}
	return reply.Out, err
}

// change drops the output, because it can have secrets and proves nothing. The end of
// ctx does not cut a change that started.
func (d *Driver) change(ctx context.Context, u *unit, dir string, args []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	reply, err := d.call(context.WithoutCancel(ctx), u, dir, d.Time.Change, args, strings.Join(args, " "))
	if err == nil && reply.Code != 0 {
		err = platform.Plain(fmt.Sprintf("%s: the CLI ended with the code %d. Its text is not shown", strings.Join(args[:2], " "), reply.Code))
	}
	return err
}

func (d *Driver) leaks(text string) bool {
	return slices.ContainsFunc(d.secrets, func(s string) bool { return strings.Contains(text, s) })
}

// until looks again until there is no error. The error is the one of the last look.
func (d *Driver) until(ctx context.Context, limit time.Duration, what string, look func() error) error {
	for end := time.Now().Add(limit); ; {
		err := look()
		if f, ok := errors.AsType[fatal](err); ok {
			return f
		}
		if ctx.Err() != nil {
			return errors.Join(platform.Plain("no "+what+" before the time limit or a stop"), ctx.Err())
		}
		if err == nil {
			return nil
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

func (d *Driver) version(ctx context.Context, u *unit) error {
	reply, err := d.call(ctx, u, emptyDir, d.Time.Call, []string{"--version"}, "--version")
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

var (
	identity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}\z`)
	number   = regexp.MustCompile(`^[0-9]{1,18}\z`)
)

// find looks in the complete account for exactly this resource, and learns its ID. Two
// resources with the name, or a different pair of ID and name, end the test.
func (d *Driver) find(ctx context.Context, u *unit, r *reliability.Resource) (there bool, err error) {
	op, form := platform.ListApps, identity
	if r.Kind == platform.Zone {
		// With a number, the CLI reads the exact zone. Else it looks for a name.
		op, form = platform.ListZones, number
	}
	out, err := d.read(ctx, u, op)
	if err != nil {
		return false, err
	}
	list, err := platform.ParseList(op, out)
	if err != nil {
		return false, err
	}
	var found []string
	for _, x := range list {
		if x.Name == r.Name {
			found = append(found, x.ID)
		} else if r.ID != "" && (x.ID == r.ID || x.Name == r.ID) {
			return false, stop(r.Name + ": the ID and the name do not belong together")
		}
	}
	switch {
	case len(found) == 0:
		return false, nil
	case len(found) > 1 || r.ID != "" && r.ID != found[0]:
		return false, stop(r.Name + ": a different resource has this name")
	case !form.MatchString(found[0]):
		return false, stop(r.Name + ": the ID does not have the known form")
	case r.State == reliability.Creating:
		r.ID, r.State = found[0], reliability.Owned
		return true, u.save()
	}
	return true, nil
}

// create proves that the name is free, and saves the intent. After an error, the
// resource can still exist, so the test stops, and the cleanup looks for it.
func (d *Driver) create(ctx context.Context, u *unit, r *reliability.Resource, dir string, args []string) error {
	if there, err := d.find(ctx, u, r); err != nil {
		return err
	} else if there {
		return stop("a resource already has the name " + r.Name)
	}
	r.State, r.Began = reliability.Creating, time.Now().UTC()
	if err := u.save(); err != nil {
		return err
	}
	if err := d.change(ctx, u, dir, args); err != nil {
		return err
	}
	return d.until(ctx, d.Time.Ready, "sign of "+r.Name, func() error {
		there, err := d.find(ctx, u, r)
		if err == nil && !there {
			err = platform.Plain("it is not in the list")
		}
		return err
	})
}

// write saves the settings and the secrets in a private folder. The CLI starts there, so
// no secret is an argument.
func (d *Driver) write(u *unit) error {
	path := filepath.Join(u.dir, appDir)
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	more := u.env
	if more == nil {
		more = named(placeName(d.source.book.Run))
	}
	if d.plain {
		more = maps.Clone(more)
		more["BACKUP_PASSPHRASE"] = ""
	}
	text, err := d.config.settings(u.book.App.Name, d.endpoint, d.source.book.Zone.Name, more, u.command)
	if err != nil {
		return err
	}
	values := []string{randomHex(24), d.passphrase, d.key}
	d.secrets = append(d.secrets, slices.DeleteFunc(slices.Clone(values), func(s string) bool { return s == "" })...)
	if d.leaks(string(text)) {
		return stop("a secret must not be in bunny.jsonc")
	}
	var env strings.Builder
	for i, name := range secretNames {
		if values[i] == "" {
			continue
		}
		fmt.Fprintf(&env, "%s=%s\n", name, values[i])
	}
	return errors.Join(os.WriteFile(filepath.Join(path, "bunny.jsonc"), text, 0o600),
		os.WriteFile(filepath.Join(path, ".env"), []byte(env.String()), 0o600))
}

// deploy starts the CLI in the private folder. The folder stays until the cleanup, because a
// new start of the app needs the link that the CLI saves there.
func (d *Driver) deploy(ctx context.Context, u *unit) error {
	if err := d.write(u); err != nil {
		return err
	}
	if err := d.create(ctx, u, u.book.App, appDir, d.deployArgs()); err != nil {
		return err
	}
	return d.until(ctx, d.Time.Ready, "ready app", func() error { return d.live(ctx, u) })
}

// again starts a stopped app with the same volume and the same settings. Nobody repeats it: after
// an error, the cleanup also looks for a second app.
func (d *Driver) again(ctx context.Context, u *unit) error {
	link, _ := os.ReadFile(filepath.Join(u.dir, appDir, ".bunny", "app.json"))
	if !strings.Contains(string(link), `"`+u.book.App.ID+`"`) {
		return stop("the CLI did not save the ID of the app in its folder, so a start could create a second app")
	}
	u.was = map[string]int{}
	for _, word := range append([]string{codeOld}, signs...) {
		if err := d.until(ctx, d.Time.Ready, "log before the start", func() error {
			found, err := d.search(ctx, u, word)
			u.was[word] = found[word]
			return err
		}); err != nil {
			return err
		}
	}
	u.book.StartAsked, u.book.Started = time.Now().UTC(), false
	if err := u.save(); err != nil {
		return err
	}
	err := d.change(ctx, u, appDir, d.deployArgs())
	u.stopped = false
	if err != nil {
		return err
	}
	u.book.Started = true
	return u.save()
}

// live proves the exact app: ID, name, digest, registry, one pod, one attached volume
// with the known ID, and no endpoint.
func (d *Driver) live(ctx context.Context, u *unit) error {
	r := u.book.App
	if there, err := d.find(ctx, u, r); err != nil || !there {
		return errors.Join(err, platform.Plain("the app is not in the list"))
	}
	var a platform.Answers
	for _, x := range []struct {
		op   platform.Op
		into *[]byte
	}{{platform.ListEndpoints, &a.Endpoints}, {platform.ShowApp, &a.Show}, {platform.GetApp, &a.Get}, {platform.ListVolumes, &a.Volumes}} {
		out, err := d.read(ctx, u, x.op)
		if err != nil {
			return err
		}
		*x.into = out
	}
	var endpoints []jsontext.Value
	if json.Unmarshal(a.Endpoints, &endpoints) != nil || endpoints == nil || len(endpoints) > 0 {
		return stop("there is no proof that the app has no endpoint")
	}
	if _, err := volumes(r, a.Volumes); err != nil {
		return err
	}
	want := *r
	want.Pod = "" // A restart can give a new pod.
	found, err := d.config.target(want).Compare(a)
	if err != nil {
		return err
	}
	r.Volume, r.Pod = found.Volume.ID, found.Pod
	if u.found != nil {
		u.found(*r)
	}
	return u.save()
}

type volume struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Attached *int   `json:"attachedInstancesCount"`
	// Instances have the region. A free volume can have none.
	Instances []base.Instance `json:"volumeInstances"`
}

func volumes(r *reliability.Resource, out []byte) (list []volume, err error) {
	if json.Unmarshal(out, &list) != nil || list == nil {
		return nil, platform.Plain("the list of the volumes does not have the known form")
	}
	for _, v := range list {
		if len(list) > 1 || v.Name != volumeName || r.Volume != "" && v.ID != r.Volume {
			return nil, stop(r.Name + ": the app has a second or a different volume")
		}
	}
	return list, nil
}

// inactive is one look that finds no instance of an app, and its free volume.
func (d *Driver) inactive(ctx context.Context, u *unit) error {
	r := u.book.App
	out, err := d.read(ctx, u, platform.ShowApp)
	if err != nil {
		return err
	}
	var app struct {
		ID        string            `json:"id"`
		Name      string            `json:"name"`
		Status    string            `json:"status"`
		Instances *[]jsontext.Value `json:"containerInstances"`
	}
	if json.Unmarshal(out, &app) != nil {
		return platform.Plain("apps show does not have the known form")
	}
	if app.ID != r.ID || app.Name != r.Name {
		return stop("the platform shows a different app")
	}
	if out, err = d.read(ctx, u, platform.ListVolumes); err != nil {
		return err
	}
	list, err := volumes(r, out)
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

// isolated proves the region of the zone, and that it has no pull zone.
func (d *Driver) isolated(ctx context.Context) error {
	out, err := d.read(ctx, d.source, platform.ListZones)
	if err != nil {
		return err
	}
	var zones []struct {
		ID        jsontext.Value    `json:"Id"`
		Region    string            `json:"Region"`
		PullZones *[]jsontext.Value `json:"PullZones"`
	}
	if json.Unmarshal(out, &zones) != nil {
		return platform.Plain("the list of the zones does not have the known form")
	}
	for _, z := range zones {
		if strings.Trim(string(z.ID), `"`) == d.source.book.Zone.ID && z.Region == region && z.PullZones != nil && len(*z.PullZones) == 0 {
			return nil
		}
	}
	return platform.Plain("the zone has a different region, or there is no proof that it has no pull zone")
}

var (
	usable    = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{8,200}\z`)
	localPort = regexp.MustCompile(`^` + regexp.QuoteMeta(s3Host) + `:[0-9]{1,5}\z`)
)

// credentials lets the CLI save the password in a private file, reads the file as text,
// and deletes it.
func (d *Driver) credentials(ctx context.Context) error {
	path := filepath.Join(d.source.dir, keyDir)
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(path)
	file := filepath.Join(path, ".env")
	if err := os.WriteFile(file, nil, 0o600); err != nil { // The CLI keeps the mode.
		return err
	}
	if err := d.change(ctx, d.source, keyDir, d.keyArgs()); err != nil {
		return err
	}
	unknown := platform.Plain("the file .env does not have the known form for this zone")
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() > 64<<10 {
		return unknown
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return unknown
	}
	values := map[string]string{}
	for line := range strings.Lines(string(text)) {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		name, value, _ := strings.Cut(line, "=")
		if len(value) > 1 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		values[name] = value
	}
	shape := host.Recorded
	key := values[shape.Secret]
	if !usable.MatchString(key) {
		return unknown
	}
	d.secrets = append(d.secrets, key)
	endpoint, https := strings.CutPrefix(values[shape.Endpoint], "https://")
	local := d.Class != reliability.ClassPlatform && localPort.MatchString(endpoint)
	if !https || endpoint != s3Host && !local || len(values) != 4 || values[shape.Bucket] != d.source.book.Zone.Name || values[shape.Region] != strings.ToLower(region) {
		return unknown
	}
	d.endpoint, d.key = endpoint, key
	return nil
}

// The cleanup -----------------------------------------------------------------

// Cleanup removes what one folder of a run still owns. It creates nothing, and you can
// repeat it. The package reliability does the work.
func (d *Driver) Cleanup(ctx context.Context, dir string) error {
	cleaner := reliability.Driver{CLI: d.CLI, Class: d.Class, Time: d.Time, Shape: host.Recorded, Log: d.Log}
	return errors.Join(d.removeLocal(dir), cleaner.Cleanup(ctx, dir))
}

// CleanupAll removes what all dead runs in root left, also in the folders of the groups.
// A run that still works has a lock, so it stays, and gives an error.
func (d *Driver) CleanupAll(ctx context.Context, root string) error {
	var problems []error
	var apps, zones []string
	for _, dir := range append([]string{root}, groupDirs(root)...) {
		old, err := ledgers(dir)
		problems = append(problems, err)
		for path, l := range old {
			if l.Closed && !usesDocker(path) {
				continue
			} else if l.Zone == nil {
				apps = append(apps, path)
			} else {
				zones = append(zones, path)
			}
		}
	}
	slices.Sort(apps)
	slices.Sort(zones)
	for _, path := range append(apps, zones...) {
		d.Log("# " + path)
		problems = append(problems, d.Cleanup(ctx, path))
	}
	return errors.Join(problems...)
}

// cleanup removes the source with the zone last. A problem with one app does not stop
// the others.
func (d *Driver) cleanup(ctx context.Context) (err error) {
	ctx = context.WithoutCancel(ctx)
	units := slices.Clone(d.units)
	slices.Reverse(units)
	// Without the secrets on the disk, also if the CLI does not answer.
	for _, u := range units {
		err = errors.Join(err, os.RemoveAll(filepath.Join(u.dir, privateDir)))
	}
	for _, u := range units {
		if u.book.App.State == reliability.Planned && (u.book.Zone == nil || u.book.Zone.State == reliability.Planned) {
			// Nothing started, so this needs no answer of the platform.
			u.book.Closed = true
			err = errors.Join(err, u.save(), d.removeLocal(u.dir))
			continue
		}
		// The cleanup of reliability asks for the version only one time.
		bad := errors.Join(d.until(ctx, d.Time.Gone, "answer of the CLI", func() error { return d.version(ctx, u) }), d.Cleanup(ctx, u.dir))
		book, broken := loadLedger(u.dir)
		if broken == nil {
			u.book = book
		}
		if err = errors.Join(err, bad, broken); broken == nil && !book.Closed {
			err = errors.Join(err, platform.Plain("the cleanup has no proof. Use: recoveryguard cleanup -dir "+u.dir))
		}
	}
	return err
}
