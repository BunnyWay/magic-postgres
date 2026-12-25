package update

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

// maxDowntime is the limit of the release gate for one change of the image.
const maxDowntime = 2 * time.Minute

// notProven is in each plan and each result.
func (s Spec) notProven() []string {
	list := []string{
		"An update to a different major version, or a changed catalog: the run refuses both.",
		"A rollback after ALTER EXTENSION UPDATE, or after a change of the settings.",
		"A clean stop. The counts from the log are only a hint.",
		"Automatic takeover and fencing.",
	}
	if !s.Backups {
		return append(list, "Backups, load, public access, and a second container during the update.",
			"The exact downtime. proven_seconds is only an upper limit.")
	}
	return append(list, "Load, and public access. The app in the same pod writes only two rows each second.",
		"The app of a customer. A loop in the initial image stands in for it, and its own image never changes.",
		"A restore from these backups, and a rollback after a restore.",
		"An update during a backup, during an outage of S3, or after a crash.")
}

// Driver does one run. All fields are necessary.
type Driver struct {
	CLI   host.CLI
	Class string
	Time  host.Timing
	// Log gets each step and each command, but never an output or a secret.
	Log func(string)

	dir     string
	spec    Spec
	image   Image // The image that must run now.
	book    *reliability.Ledger
	secrets []string
	result  *Summary
	// endpoint and key are for the zone of the run.
	endpoint, key string
}

// Change is one update or rollback.
type Change struct {
	Name  string    `json:"name"`
	Asked time.Time `json:"asked_at"`
	// Command is the time of the command, and Proven the time until all proofs of the
	// new revision. Poll is the time between two looks.
	Command float64 `json:"command_seconds"`
	Proven  float64 `json:"proven_seconds"`
	Poll    float64 `json:"poll_seconds"`
	// Downtime is from the last row of the app in the same pod to its first row after
	// the change. Only the case with backups has it.
	Downtime float64 `json:"downtime_seconds,omitzero"`
	// Start is from the start of the container to MP201 in the log, with an error of one
	// second. It is missing without a clear answer, and never decides.
	Start  float64  `json:"start_seconds,omitzero"`
	Before Revision `json:"before"`
	After  Revision `json:"after"`
}

// Summary is the result of a run. It has no secret and no raw output.
type Summary struct {
	Result    string              `json:"result"`
	Case      string              `json:"case"`
	Class     string              `json:"class"`
	Initial   string              `json:"initial"`
	Target    string              `json:"target"`
	Rollback  string              `json:"rollback"`
	Passed    []reliability.Step  `json:"passed_steps"`
	Changes   []Change            `json:"changes"`
	Logs      []LogCount          `json:"log_counts"`
	Events    []Event             `json:"log_events"`
	NotProven []string            `json:"not_proven"`
	Cleanup   string              `json:"cleanup"`
	Problems  string              `json:"problems,omitempty"`
	Ledger    *reliability.Ledger `json:"ledger"`
	Ended     time.Time           `json:"ended_at"`
}

// fatal is an error that a new look cannot change.
type fatal struct{ error }

func (f fatal) Unwrap() error { return f.error }

func stop(text string) error { return fatal{platform.Plain(text)} }

// Run does the test in a new folder of root, and always the cleanup. The end of ctx
// stops the test, but not the cleanup.
func (d *Driver) Run(ctx context.Context, root string, spec Spec) (s Summary, err error) {
	if err := spec.Check(d.Class, time.Now()); err != nil {
		return s, err
	}
	if d.dir, d.book, err = reserve(root, spec, d.Class); err != nil {
		return s, err
	}
	d.Log("# Folder of the run: " + d.dir)
	unlock, err := lock(filepath.Join(d.dir, "lock"))
	if err != nil {
		return s, err
	}
	d.spec, d.result = spec, &s
	s = Summary{Case: spec.name(), Class: d.Class, Initial: spec.Initial.Name, Target: spec.Target.Name, Rollback: spec.Rollback, NotProven: spec.notProven()}
	defer func() {
		// Also after a panic.
		unlock() // The cleanup takes this lock.
		left := d.cleanup(ctx)
		s.Cleanup, s.Result, s.Ledger, s.Ended = "complete", "pass", d.book, time.Now().UTC()
		if left != nil {
			s.Cleanup = "incomplete"
		}
		if err = errors.Join(err, left); err != nil {
			s.Result, s.Problems = "fail", err.Error()
		}
		text, bad := json.Marshal(s)
		if bad == nil && d.leaks(string(text)) {
			bad = platform.Plain("a secret is in the result, so nothing is saved")
		}
		if bad == nil {
			bad = save(filepath.Join(d.dir, ResultFile), s)
		}
		if err = errors.Join(err, bad); err != nil {
			s.Result = "fail"
		}
	}()
	work, cancel := context.WithTimeout(ctx, time.Duration(spec.Minutes)*time.Minute)
	defer cancel()
	err = errors.New("the test did not end") // For a panic.
	err = d.test(work)
	return s, err
}

const rowsEach = 500

func (d *Driver) test(ctx context.Context) error {
	if err := d.version(ctx); err != nil {
		return err
	}
	var first, second, third Revision
	var facts map[string]string
	type step struct {
		name string
		do   func() error
	}
	// protected proves that the app writes, that the backups work, and that all rows stay.
	protected := func(name string, rows int, now *Revision) step {
		return step{"Prove the app and the backups with the " + name, func() (err error) {
			if err = d.alive(ctx); err != nil {
				return err
			}
			if facts, err = d.zoneDriver().Protected(ctx, d.dir, d.book); err != nil {
				return err
			}
			after, err := d.look(ctx, rows)
			if err == nil && after.Started != now.Started {
				err = stop("the database started again without a request")
			}
			return err
		}}
	}
	steps := []step{
		{"Deploy the initial image with an empty volume", func() error { return d.deploy(ctx) }},
		{"Write rows, and use extensions", func() (err error) {
			// Only the facts decide, so a lost answer does not repeat a change.
			_, lost := d.ask(ctx, "extensions", ExtensionScript)
			if first, err = d.write(ctx, 1, rowsEach); err != nil {
				return errors.Join(lost, err)
			}
			d.logs(ctx, "initial", 1)
			return nil
		}},
		{"Update to the target", func() (err error) {
			second, err = d.change(ctx, "update", d.spec.Target, first, "")
			d.logs(ctx, "update", 2)
			return err
		}},
		{"Write rows with the target", func() (err error) {
			second, err = d.write(ctx, rowsEach+1, 2*rowsEach)
			return err
		}},
		{"Go back to the initial image", func() (err error) {
			third, err = d.change(ctx, "rollback", d.spec.Initial, second, first.Build)
			d.logs(ctx, "rollback", 3)
			return err
		}},
		{"Write rows after the rollback", func() error {
			last, err := d.write(ctx, 2*rowsEach+1, 3*rowsEach)
			if err == nil && last.Started != third.Started {
				err = stop("the database started again without a request")
			}
			return err
		}},
	}
	if d.spec.Backups {
		steps = []step{
			{"Create one zone without a pull zone", func() (err error) {
				d.endpoint, d.key, err = d.zoneDriver().Zone(ctx, d.dir, d.book)
				if err == nil {
					d.secrets = append(d.secrets, d.key)
				}
				return err
			}},
			steps[0], steps[1], protected("initial image", rowsEach, &first),
			steps[2], steps[3], protected("target", 2*rowsEach, &second),
			steps[4], steps[5], protected("initial image after the rollback", 3*rowsEach, &third),
			{"Compare the downtime with the limit", func() error {
				facts = map[string]string{"limit_seconds": fmt.Sprint(maxDowntime.Seconds())}
				for _, c := range d.result.Changes {
					if c.Downtime > maxDowntime.Seconds() {
						return stop(fmt.Sprintf("%s: the downtime is %.1f seconds, and the limit is %.0f", c.Name, c.Downtime, maxDowntime.Seconds()))
					}
				}
				return nil
			}},
		}
	}
	for _, step := range steps {
		d.Log("# " + step.name)
		at := time.Now()
		facts = nil
		if err := step.do(); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
		d.result.Passed = append(d.result.Passed, reliability.Step{Name: step.name, Ended: time.Now().UTC(), Seconds: time.Since(at).Seconds(), Facts: facts})
	}
	return nil
}

// write sends rows one time. After a lost answer, only the rows decide.
func (d *Driver) write(ctx context.Context, from, to int) (Revision, error) {
	_, lost := d.ask(ctx, "write", WriteScript(d.book.Run, from, to))
	r, err := d.look(ctx, to)
	if err != nil {
		return r, errors.Join(lost, err)
	}
	return r, nil
}

// The commands ----------------------------------------------------------------

// permitted has every command of the test. The cleanup has its own list, in the
// package reliability.
func (d *Driver) permitted(dir string, args []string) bool {
	a := d.book.App
	if dir == appDir {
		return slices.Equal(args, d.deployArgs()) &&
			(a.State == reliability.Creating || a.State == reliability.Owned && !d.book.StartAsked.IsZero() && !d.book.Started)
	}
	is := func(words ...string) bool {
		return slices.Equal(args, append(words, "--profile", d.spec.Profile, "--output", "json"))
	}
	if dir != emptyDir {
		return false
	}
	if slices.Equal(args, []string{"--version"}) || is("apps", "list") {
		return true
	}
	if a.State != reliability.Owned || a.ID == "" {
		return false
	}
	if head := d.head(); a.Pod != "" && len(args) == len(head)+1 && slices.Equal(args[:len(head)], head) {
		return true
	}
	return is("apps", "show", "--id", a.ID) || is("apps", "volumes", "list", "--id", a.ID) || is("apps", "endpoints", "list", "--id", a.ID) ||
		is("api", "GET", "/mc/apps/"+a.ID) ||
		slices.ContainsFunc(needles[:], func(n [2]string) bool { return slices.Equal(args, d.logArgs(n[0])) })
}

func (d *Driver) deployArgs() []string {
	return []string{"apps", "deploy", "--container", database, "--profile", d.spec.Profile, "--output", "json"}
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

func (d *Driver) read(ctx context.Context, op platform.Op) ([]byte, error) {
	c, err := platform.Spec{Profile: d.spec.Profile}.Command(op, platform.Resource{ID: d.book.App.ID, App: d.book.App.ID})
	if err != nil {
		return nil, fatal{err}
	}
	reply, err := d.call(ctx, emptyDir, d.Time.Call, c.Args(), strings.Join(c.Args(), " "))
	if err == nil && reply.Code != 0 {
		err = platform.Plain(fmt.Sprintf("%s: the CLI ended with the code %d", op, reply.Code))
	}
	return reply.Out, err
}

// send deploys the settings in the folder of the app. It drops the output, because
// it can have secrets. The end of ctx does not cut a change that started.
func (d *Driver) send(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	args := d.deployArgs()
	reply, err := d.call(context.WithoutCancel(ctx), appDir, d.Time.Change, args, strings.Join(args, " "))
	if err == nil && reply.Code != 0 {
		err = platform.Plain(fmt.Sprintf("apps deploy: the CLI ended with the code %d. Its text is not shown", reply.Code))
	}
	return err
}

func (d *Driver) leaks(text string) bool {
	return slices.ContainsFunc(d.secrets, func(s string) bool { return strings.Contains(text, s) })
}

func (d *Driver) save() error { return save(filepath.Join(d.dir, ledgerFile), d.book) }

// until looks again until the step is done. The error is the one of the last look.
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

// The app ---------------------------------------------------------------------

var identity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}\z`)

// find looks in the complete account for exactly this app, and learns its ID. Two
// apps with the name, or a different pair of ID and name, end the test.
func (d *Driver) find(ctx context.Context) (there bool, err error) {
	out, err := d.read(ctx, platform.ListApps)
	if err != nil {
		return false, err
	}
	list, err := platform.ParseList(platform.ListApps, out)
	if err != nil {
		return false, err
	}
	a := d.book.App
	var found []string
	for _, x := range list {
		if x.Name == a.Name {
			found = append(found, x.ID)
		} else if a.ID != "" && (x.ID == a.ID || x.Name == a.ID) {
			return false, stop("the ID and the name of the app do not belong together")
		}
	}
	switch {
	case len(found) == 0:
		return false, nil
	case len(found) > 1:
		return false, stop("more than one app has the name of this run")
	case !identity.MatchString(found[0]):
		return false, stop("the ID of the app does not have the known form")
	case a.State == reliability.Creating:
		a.ID, a.State = found[0], reliability.Owned
		return true, d.save()
	case a.ID != "" && a.ID != found[0]:
		return false, stop("a different app has the name of this run")
	}
	return true, nil
}

// live proves the exact app: ID, name, digest, registry, one pod, one attached
// volume with the known ID, and no endpoint.
func (d *Driver) live(ctx context.Context) error {
	a := d.book.App
	if there, err := d.find(ctx); err != nil || !there {
		return errors.Join(err, platform.Plain("the app is not in the list"))
	}
	var got platform.Answers
	for _, x := range []struct {
		op   platform.Op
		into *[]byte
	}{{platform.ListEndpoints, &got.Endpoints}, {platform.ShowApp, &got.Show}, {platform.GetApp, &got.Get}, {platform.ListVolumes, &got.Volumes}} {
		out, err := d.read(ctx, x.op)
		if err != nil {
			return err
		}
		*x.into = out
	}
	var endpoints []jsontext.Value
	if json.Unmarshal(got.Endpoints, &endpoints) != nil || endpoints == nil || len(endpoints) > 0 {
		return stop("there is no proof that the app has no endpoint")
	}
	var volumes []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if json.Unmarshal(got.Volumes, &volumes) != nil {
		return platform.Plain("the list of the volumes does not have the known form")
	}
	for _, v := range volumes {
		if len(volumes) > 1 || v.Name != volumeName || a.Volume != "" && v.ID != a.Volume {
			return stop("the app has a second or a different volume")
		}
	}
	found, err := platform.Target{Profile: d.spec.Profile, App: a.ID, Name: a.Name, Region: region,
		Containers: d.spec.containers(d.image),
		Volume:     platform.TargetVolume{ID: a.Volume, Name: volumeName, GB: volumeGB}}.Compare(got)
	if err != nil {
		return err
	}
	a.Volume, a.Pod = found.Volume.ID, found.Pod
	return d.save()
}

func (d *Driver) configure(i Image) error {
	d.image = i
	text, err := d.spec.settings(d.book, i.Name, d.endpoint)
	if err != nil {
		return err
	}
	if d.leaks(string(text)) {
		return stop("a secret must not be in bunny.jsonc")
	}
	return os.WriteFile(filepath.Join(d.dir, appDir, "bunny.jsonc"), text, 0o600)
}

// deploy creates the app. The secrets are only in .env, and never an argument. Then it
// deletes .env, as the guide says: a change of the image must work without this file.
func (d *Driver) deploy(ctx context.Context) error {
	if err := d.configure(d.spec.Initial); err != nil {
		return err
	}
	password, passphrase := randomHex(24), randomHex(24)
	d.secrets = append(d.secrets, password, passphrase)
	env := secretPassword + "=" + password + "\n"
	if d.spec.Backups {
		env += secretPassphrase + "=" + passphrase + "\n" + secretKey + "=" + d.key + "\n"
	}
	secrets := filepath.Join(d.dir, appDir, ".env")
	if err := os.WriteFile(secrets, []byte(env), 0o600); err != nil {
		return err
	}
	if there, err := d.find(ctx); err != nil || there {
		return errors.Join(err, platform.Plain("the name of the app is not free, or the list has no answer"))
	}
	d.book.App.State, d.book.App.Began = reliability.Creating, time.Now().UTC()
	if err := d.save(); err != nil {
		return err
	}
	if err := d.send(ctx); err != nil {
		return err
	}
	if err := d.until(ctx, d.Time.Ready, "ready database", func() error {
		if err := d.live(ctx); err != nil {
			return err
		}
		return d.ready(ctx)
	}); err != nil {
		return err
	}
	return os.Remove(secrets)
}

func (d *Driver) ready(ctx context.Context) error {
	got, err := d.ask(ctx, "ready", readyScript)
	if err == nil && got["ready"] != "42" {
		err = platform.Plain("the database does not answer")
	}
	return err
}

// change deploys a different image to the same app, and waits for the proof that it
// runs with the same data on the same volume. build is the expected build, or empty
// for one that is only different.
func (d *Driver) change(ctx context.Context, name string, to Image, before Revision, build string) (Revision, error) {
	if err := d.live(ctx); err != nil {
		return Revision{}, err
	}
	if !d.linked() {
		return Revision{}, stop("BLOCKED: the CLI did not save the ID of the app in its folder, so a deployment could create a second app")
	}
	if err := d.configure(to); err != nil {
		return Revision{}, err
	}
	c := Change{Name: name, Asked: time.Now().UTC(), Poll: d.Time.Poll.Seconds(), Before: before}
	d.book.StartAsked, d.book.Started = c.Asked, false
	if err := d.save(); err != nil {
		return Revision{}, err
	}
	at := time.Now()
	if err := d.send(ctx); err != nil {
		return Revision{}, err
	}
	c.Command = time.Since(at).Seconds()
	d.book.Started = true
	if err := d.save(); err != nil {
		return Revision{}, err
	}
	err := d.until(ctx, d.Time.Ready, "proof of the new image", func() (err error) {
		if err = d.live(ctx); err != nil {
			return err
		}
		if c.After, err = d.look(ctx, before.Rows); err != nil {
			return err
		}
		if err = follows(before, c.After, build); err == nil && d.spec.Backups {
			c.Downtime, err = d.downtime(ctx, before, c.After)
		}
		return err
	})
	if err != nil {
		return Revision{}, err
	}
	c.Proven = time.Since(at).Seconds()
	d.result.Changes = append(d.result.Changes, c)
	return c.After, nil
}

// follows compares two revisions. The old container can still answer for some time,
// so an unchanged build is no fatal error.
func follows(before, after Revision, build string) error {
	switch {
	case after.SystemID != before.SystemID || after.Volume != before.Volume:
		return stop("this is a different database or a different volume")
	case after.major() != before.major() || after.Catalog != before.Catalog:
		return stop("the major version or the catalog is different")
	case !maps.Equal(after.Extensions, before.Extensions):
		return stop("the versions of the installed extensions changed")
	case after.Digest == before.Digest:
		return stop("the digest did not change")
	case after.Build == before.Build:
		return platform.Plain("the container still has the same program and packages")
	case after.Started <= before.Started:
		return platform.Plain("the database did not start again")
	case build != "" && after.Build != build:
		return stop("the container does not have the content of the initial image")
	}
	return nil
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

// zoneDriver has the zone, the checks of the backups, and the cleanup.
func (d *Driver) zoneDriver() *reliability.Driver {
	return &reliability.Driver{CLI: d.CLI, Class: d.Class, Time: d.Time, Shape: host.Recorded, Log: d.Log}
}

// cleanup lets the package reliability remove everything, and reads its proof.
func (d *Driver) cleanup(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	err := os.RemoveAll(filepath.Join(d.dir, "private"))
	// Its cleanup asks for the version only one time.
	err = errors.Join(err, d.until(ctx, d.Time.Gone, "answer of the CLI", func() error { return d.version(ctx) }))
	err = errors.Join(err, d.zoneDriver().Cleanup(ctx, d.dir))
	book, bad := loadLedger(d.dir)
	if bad != nil {
		return errors.Join(err, bad)
	}
	if d.book = book; !book.Closed {
		err = errors.Join(err, platform.Plain("the cleanup has no proof. Use reliability cleanup -dir "+d.dir))
	}
	return err
}
