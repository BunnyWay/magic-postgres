package host

import (
	"bytes"
	"cmp"
	"context"
	nano "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
)

// Driver does one run. All fields are necessary. Cleanup needs only CLI, Dir, Time,
// Simulated, and Log.
type Driver struct {
	CLI    CLI
	Config Config
	// Dir is the folder of the run. It must not exist before Run.
	Dir string
	// Repo is this repository, with the files of the drill.
	Repo  string
	Shape Shape
	Time  Timing
	// Class is the class that recover.sh must report. A real run accepts only
	// RealClass.
	Class     string
	Simulated bool
	// Log gets each step and each command, but never an output.
	Log func(string)

	book   *Ledger
	gate   *gate
	runner *base.Runner
	// large is nil in the small drill.
	large *large
	// loss is nil without the crash test.
	loss *loss
}

// RealClass is the class of a drill with a real storage zone.
const RealClass = "manual-remote-storage"

// Summary is the result of a run. It has no secret.
type Summary struct {
	Result    string   `json:"result"`
	Class     string   `json:"class"`
	Failover  string   `json:"automatic_failover"`
	Passed    []string `json:"passed_modes"`
	Stopped   string   `json:"source_stopped_at,omitempty"`
	StopMeans string   `json:"source_stop_proves"`
	Cleanup   string   `json:"cleanup"`
	Ledger    *Ledger  `json:"ledger"`
	Problems  string   `json:"problems,omitempty"`
	StartedAt string   `json:"started_at"`
	EndedAt   string   `json:"ended_at"`
	// Scale is only for the large run.
	Scale *ScaleSummary `json:"scale,omitzero"`
	// Loss is only for the crash test.
	Loss *rpo.Verdict `json:"loss,omitzero"`
}

// Run does the drill, and then the cleanup. The end of ctx stops the drill, but not the
// cleanup. Only a large run keeps its resources, and only if the cause is Suspended.
func (d *Driver) Run(ctx context.Context) (s Summary, err error) {
	if err := d.Config.Check(); err != nil {
		return s, err
	}
	if _, err := d.Config.place().New(); err != nil {
		return s, err
	}
	if err := d.possible(); err != nil {
		return s, err
	}
	run := randomHex(4)
	if d.Config.Loss != nil {
		if !d.Simulated && len(rpo.Blockers) > 0 {
			return s, platform.Plain("a blocker of the crash test stops a real run")
		}
		if (d.Config.Loss.Class == rpo.Platform) == d.Simulated {
			return s, platform.Plain("a rehearsal and a real run must stay apart")
		}
		run = d.Config.Loss.Run
	}
	drill, err := d.files()
	if err != nil {
		return s, err
	}
	if err := newFolder(d.Dir, d.Simulated); err != nil {
		return s, err
	}
	unlock, err := lock(d.Dir)
	if err != nil {
		return s, err
	}
	defer unlock()
	d.book = newLedger(d.Config, run, d.Simulated)
	d.connect(false)
	if err := d.book.save(d.Dir); err != nil {
		return s, err
	}

	if d.Config.Scale != nil {
		if err := d.newLarge(); err != nil {
			return s, err // No command started yet.
		}
	}
	if d.Config.Loss != nil {
		if d.loss, err = newLoss(d); err != nil {
			return s, err // No command started yet.
		}
		d.Time.Work, d.Time.Cleanup = time.Duration(d.Config.Loss.Minutes)*time.Minute, time.Duration(d.Config.Loss.Cleanup)*time.Minute
	}
	return d.toEnd(ctx, func(ctx context.Context, s *Summary) error { return d.drill(ctx, drill, s) })
}

// possible refuses a real run with a value of the stand-in, or with a blocker.
func (d *Driver) possible() error {
	if !d.Simulated && (len(Blockers) > 0 || d.Shape != Recorded || d.Class != RealClass) {
		return platform.Plain("a real run is not possible with these values, or a blocker stops it")
	}
	return nil
}

// toEnd does the work, and then the cleanup, also after a panic.
func (d *Driver) toEnd(ctx context.Context, work func(context.Context, *Summary) error) (s Summary, err error) {
	s = Summary{Class: d.Class, Failover: "not-tested", StopMeans: "only a condition of this drill, not a safe takeover", Ledger: d.book, StartedAt: now()}
	if l := d.large; l != nil {
		s.Scale, s.StartedAt = &l.out, l.saved.Began.Format(time.RFC3339)
		if !d.Simulated {
			s.Class = imageClass
		}
	}
	defer func() { err = d.finish(ctx, &s, err) }()
	end := time.Now().Add(d.Time.Work)
	if d.large != nil {
		end = d.large.report.Expires // Also after long proofs of a new driver.
	}
	limited, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	return s, work(limited, &s)
}

// finish does the cleanup, and saves the summary.
func (d *Driver) finish(ctx context.Context, s *Summary, err error) error {
	if l := d.large; l != nil {
		if d.suspended(ctx) && !l.saved.Closed {
			s.Result, s.Cleanup = "stopped", "not started"
			if errors.Is(err, context.Canceled) {
				err = nil
			}
			return errors.Join(Suspended, err)
		}
		err = errors.Join(err, l.close(err))
		s.Stopped = l.saved.Stopped
		if l.complete() {
			s.Passed = []string{imageRestore}
		}
	}
	left := d.cleanup(ctx)
	s.Cleanup, s.Result, s.EndedAt = "complete", "pass", now()
	if left != nil {
		s.Cleanup = "incomplete"
	}
	if d.loss != nil {
		err = errors.Join(err, d.loss.finish(err == nil && left == nil, s))
	}
	if err = errors.Join(err, left); err != nil || len(s.Passed) != len(d.modes()) {
		s.Result = "fail"
	}
	if err != nil {
		s.Problems = err.Error()
	}
	text, bad := json.Marshal(s, jsontext.WithIndent("  "), nano.FormatDurationAsNano(true))
	if bad != nil {
		return errors.Join(err, bad)
	}
	return errors.Join(err, d.keep(summaryFile, string(text)))
}

const summaryFile = "summary.json"

// modes are the restores of this run.
func (d *Driver) modes() []string {
	switch {
	case d.Config.Scale != nil:
		return []string{imageRestore}
	case d.Config.Loss != nil:
		return []string{"latest"}
	}
	return modes
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

type drillFiles struct{ seed, after, recover []byte }

func (d *Driver) files() (f drillFiles, err error) {
	for name, into := range map[string]*[]byte{"seed.sql": &f.seed, "after-backup.sql": &f.after, "recover.sh": &f.recover} {
		if *into, err = os.ReadFile(filepath.Join(d.Repo, "test/manualrestore", name)); err != nil {
			return f, platform.Plain("the repository has no test/manualrestore/" + name)
		}
	}
	return f, nil
}

// drill has the order of README.md in the folder above.
func (d *Driver) drill(ctx context.Context, f drillFiles, s *Summary) error {
	if d.large != nil {
		return d.large.run(ctx)
	}
	zone, source, destination := d.book.Zone, d.book.Source, d.book.Destination
	if err := d.begins(ctx); err != nil {
		return err
	}
	d.say("Save the two passwords of the zone in separate private folders")
	write, err := d.credentials(ctx, zone, writeDir)
	if err != nil {
		return err
	}
	read, err := d.credentials(ctx, zone, readDir, "--read-only")
	if err != nil {
		return err
	}
	if write.secret == read.secret || write.endpoint != read.endpoint {
		return platform.Plain("the two passwords of the zone are not different, or not for the same address")
	}

	d.say("Deploy the source")
	password, passphrase := randomHex(24), randomHex(24)
	d.runner.Hide(password, passphrase)
	err = d.deploy(ctx, source, sourceEnv(write.endpoint, zone.Name), map[string]string{
		"SECRET_POSTGRES_PASSWORD": password, "SECRET_BACKUP_PASSPHRASE": passphrase, "SECRET_S3_SECRET_KEY": write.secret})
	if err != nil {
		return err
	}
	d.say("Write the test rows and make the backup")
	manifest, err := d.fill(ctx, source, f)
	if err != nil {
		return err
	}
	if err := d.keep("manifest", manifest.text); err != nil {
		return err
	}

	if d.loss != nil {
		if err := d.loss.crash(ctx, source); err != nil {
			return err
		}
	} else if err := d.stop(ctx, source); err != nil {
		return err
	}
	s.Stopped = now()

	d.say("Deploy the destination, only with the read-only password")
	password = randomHex(24)
	d.runner.Hide(password)
	err = d.deploy(ctx, destination, destinationEnv(), map[string]string{
		"SECRET_POSTGRES_PASSWORD": password, "SECRET_DRILL_PASSPHRASE": passphrase, "SECRET_DRILL_S3_READ_KEY": read.secret})
	if err != nil {
		return err
	}
	if err := d.prepare(ctx, destination, f, manifest); err != nil {
		return err
	}
	for _, mode := range d.modes() {
		d.say("Restore: " + mode)
		if d.loss != nil { // The source does not exist now.
			d.loss.out.Recovery.Began = time.Now().UTC()
		} else if err := d.stopped(ctx, source); err != nil {
			return err
		}
		out, err := d.restore(ctx, destination, mode, read.endpoint, zone.Name, manifest)
		if err != nil {
			return fmt.Errorf("%s: %w", mode, err)
		}
		if d.loss != nil {
			if err := d.loss.check(ctx, destination, out); err != nil {
				return fmt.Errorf("check of the copy: %w", err)
			}
		}
		s.Passed = append(s.Passed, mode)
	}
	return nil
}

// begins proves that all names are free, and creates the zone.
func (d *Driver) begins(ctx context.Context) error {
	d.say("Prove that no resource has a planned name")
	if err := d.version(ctx); err != nil {
		return err
	}
	for _, r := range d.book.all() {
		if there, err := d.find(ctx, r); err != nil || there {
			return cmp.Or[error](err, platform.Plain("a resource already has the name "+r.Name))
		}
	}
	d.say("Create the zone, without a pull zone")
	zone := d.book.Zone
	if err := d.create(ctx, zone, emptyDir, d.command(platform.CreateZone, *zone)); err != nil {
		return err
	}
	return d.isolated(ctx, zone)
}

// stop stops the source cleanly, and proves it.
func (d *Driver) stop(ctx context.Context, source *Resource) error {
	d.say("Stop the source, and prove it")
	if there, err := d.mine(ctx, source); err != nil || !there {
		return cmp.Or[error](err, platform.Plain("the source does not exist now"))
	}
	if err := d.change(ctx, emptyDir, d.command(platform.UndeployApp, *source)); err != nil {
		return err
	}
	return d.stopped(ctx, source)
}

// The commands ----------------------------------------------------------------

func (d *Driver) say(text string) { d.Log("# " + text) }

// command returns arguments that the package platform compares with the help.
func (d *Driver) command(op platform.Op, r Resource) []string {
	c, err := platform.Spec{Profile: d.Config.Profile, StorageRegion: string(r.Region), StorageTier: base.Tier}.
		Command(op, platform.Resource{ID: r.ID, Name: r.Name, App: r.ID})
	if err != nil {
		return nil // call refuses it.
	}
	return c.Args()
}

func (d *Driver) call(ctx context.Context, dir string, limit time.Duration, args []string, shown string) (Reply, error) {
	reply, err := d.runner.Call(ctx, dir, limit, args, shown)
	if err == nil {
		d.gate.note(args, reply)
	}
	return reply, err
}

// read returns the output of a command that changes nothing.
func (d *Driver) read(ctx context.Context, op platform.Op, r Resource) (Reply, error) {
	args := d.command(op, r)
	reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
	if err == nil && reply.Code != 0 && op != platform.GetApp {
		err = platform.Plain(fmt.Sprintf("%s: the CLI ended with the code %d", op, reply.Code))
	}
	return reply, err
}

func (d *Driver) change(ctx context.Context, dir string, args []string) error {
	return d.runner.Change(ctx, dir, d.Time.Change, args)
}

func (d *Driver) leaks(text string) bool { return d.runner.Leaks(text) }

// keep saves evidence, but never a secret.
func (d *Driver) keep(name, text string) error {
	if d.leaks(text) {
		return stop("a secret is in the evidence, so nothing is saved: " + name)
	}
	return writeSynced(filepath.Join(d.Dir, evidenceDir, name), []byte(strings.TrimSuffix(text, "\n")))
}

// until looks again until the step is done. The error is the one of the last look.
func (d *Driver) until(ctx context.Context, limit time.Duration, what string, step func() (bool, error)) error {
	for end := time.Now().Add(limit); ; {
		done, err := step()
		if f, ok := errors.AsType[fatal](err); ok {
			return f
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if done && err == nil {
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

// version also proves that the CLI starts. The shapes are only known for one.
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
	reply, err := d.read(ctx, op, Resource{})
	if err != nil {
		return false, err
	}
	list, err := platform.ParseList(op, reply.Out)
	if err != nil {
		return false, err
	}
	var found []string
	for _, x := range list {
		if (x.Name == r.Name) != (x.ID == r.ID) && r.ID != "" {
			return false, stop(r.Name + ": the ID and the name do not belong together, so nothing is changed")
		}
		if x.Name == r.Name {
			found = append(found, x.ID)
		}
		// The CLI also accepts a name as the ID of a zone.
		if r.ID != "" && x.Name == r.ID {
			return false, stop(r.Name + ": a different resource has this ID as its name")
		}
	}
	switch {
	case len(found) == 0:
		return false, nil
	case len(found) > 1:
		return false, stop(r.Name + ": more than one resource has this name. A person must look at them")
	case !r.id(found[0]):
		return false, stop(r.Name + ": the ID does not have the known form. A person must look at it")
	case r.ID == "" && r.State != Planned:
		r.ID, r.State = found[0], Owned
		return true, d.book.save(d.Dir)
	}
	return true, nil
}

// create proves again that the name is free, and saves the intent. After an error, the resource can still exist, so
// the drill stops, and the cleanup looks for it.
func (d *Driver) create(ctx context.Context, r *Resource, dir string, args []string) error {
	if there, err := d.find(ctx, r); err != nil || there {
		return cmp.Or[error](err, stop("a resource already has the name "+r.Name))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.State, r.Began = Creating, time.Now().UTC()
	if err := d.book.save(d.Dir); err != nil {
		return err
	}
	failed := d.change(ctx, dir, args)
	// In the large run, the image refuses the empty volume, so the CLI can report an error.
	if failed != nil && (d.large == nil || r != d.book.Destination) {
		return failed
	}
	err := d.until(ctx, d.Time.Ready, "sign of "+r.Name, func() (bool, error) { return d.find(ctx, r) })
	if err != nil {
		return errors.Join(err, failed)
	}
	return nil
}

// isolated proves the region of the zone, and that it has no pull zone.
func (d *Driver) isolated(ctx context.Context, r *Resource) error {
	reply, err := d.read(ctx, platform.ListZones, Resource{})
	if err != nil {
		return err
	}
	var zones []struct {
		ID        jsontext.Value    `json:"Id"`
		Region    string            `json:"Region"`
		PullZones *[]jsontext.Value `json:"PullZones"`
	}
	if json.Unmarshal(reply.Out, &zones) != nil {
		return platform.Plain("the list of the zones does not have the known form")
	}
	for _, z := range zones {
		if strings.Trim(string(z.ID), `"`) != r.ID {
			continue
		}
		if z.Region != r.Region.Code() {
			return platform.Plain("the zone is in a different region")
		}
		if z.PullZones == nil || len(*z.PullZones) > 0 {
			return platform.Plain("there is no proof that the zone has no pull zone")
		}
		return nil
	}
	return platform.Plain("the zone is not in the list")
}

type credential struct{ endpoint, secret string }

// credentials lets the CLI save a password in a private folder, reads the file as
// text, and deletes it. Nothing evaluates it.
func (d *Driver) credentials(ctx context.Context, zone *Resource, folder string, more ...string) (c credential, err error) {
	dir := filepath.Join(privateDir, folder)
	path := filepath.Join(d.Dir, dir)
	if err := os.Mkdir(path, 0o700); err != nil {
		return c, err
	}
	defer os.RemoveAll(path)
	// The CLI keeps the mode of a file that exists.
	file := filepath.Join(path, ".env")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		return c, err
	}
	args := append([]string{"storage", "zones", "credentials", zone.ID, "--connection", "s3"}, more...)
	if err := d.change(ctx, dir, append(args, "--save-env", "--profile", d.Config.Profile, "--output", "json")); err != nil {
		return c, err
	}
	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() > 64<<10 {
		return c, platform.Plain("the CLI did not save a private file .env")
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return c, platform.Plain("the file .env is not readable")
	}
	values, err := parseEnv(string(text))
	if err != nil {
		return c, err
	}
	endpoint, https := strings.CutPrefix(values[d.Shape.Endpoint], "https://")
	c = credential{endpoint, values[d.Shape.Secret]}
	if c.secret != "" {
		d.runner.Hide(c.secret)
	}
	// A fifth line is the address of a pull zone, for example.
	if !https || !d.book.s3(endpoint) || len(values) != 4 || values[d.Shape.Region] != zone.Region.S3Region() ||
		values[d.Shape.Bucket] != zone.Name || !usable.MatchString(c.secret) {
		return c, platform.Plain("the file .env does not have the known form for this zone")
	}
	return c, nil
}

// parseEnv reads NAME=VALUE, with simple quotes or without. Its error never shows a
// line.
func parseEnv(text string) (map[string]string, error) {
	values := map[string]string{}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if len(value) > 1 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		if _, twice := values[name]; !ok || twice || strings.ContainsAny(value, "\"'\\$` ") {
			return nil, platform.Plain("the file .env has a line that is not simple")
		}
		values[name] = value
	}
	return values, nil
}

// deploy launches an app, and waits for exactly the wanted one.
func (d *Driver) deploy(ctx context.Context, r *Resource, env, secrets map[string]string) error {
	if err := d.launch(ctx, r, env, secrets); err != nil {
		return err
	}
	return d.until(ctx, d.Time.Ready, "ready app "+r.Name, func() (bool, error) { return d.live(ctx, r) })
}

// launch writes the settings and the secrets into a private folder, and starts the CLI
// there. So no secret is an argument.
func (d *Driver) launch(ctx context.Context, r *Resource, env, secrets map[string]string) error {
	dir := filepath.Join(privateDir, r.Dir)
	path := filepath.Join(d.Dir, dir)
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(path)
	settings, err := d.Config.app(r.Name, env)
	if err != nil {
		return err
	}
	var lines strings.Builder
	for name, value := range secrets {
		if !usable.MatchString(value) {
			return stop("a secret has a character that .env cannot have")
		}
		fmt.Fprintf(&lines, "%s=%s\n", name, value)
	}
	if d.leaks(string(settings)) {
		return stop("a secret must not be in bunny.jsonc")
	}
	if err := errors.Join(os.WriteFile(filepath.Join(path, settingsFile), settings, 0o600),
		os.WriteFile(filepath.Join(path, ".env"), []byte(lines.String()), 0o600)); err != nil {
		return err
	}
	// Without this check, the CLI sends the name of a missing secret as its value.
	check := exec.CommandContext(ctx, "/bin/sh", filepath.Join(d.Repo, "templates/check.sh"), path)
	check.Env = []string{"PATH=/usr/bin:/bin"}
	if check.Run() != nil {
		return platform.Plain("templates/check.sh refuses the settings")
	}
	args := []string{"apps", "deploy", "--container", container, "--profile", d.Config.Profile, "--output", "json"}
	return d.create(ctx, r, dir, args)
}

// live proves the ID, the name, the digest, the registry, one pod, one attached
// volume, and no endpoint. It learns the IDs of the pod and of the volume.
func (d *Driver) live(ctx context.Context, r *Resource) (bool, error) {
	a, err := d.observe(ctx, r)
	if err != nil {
		return false, err
	}
	found, err := d.Config.target(*r).Compare(a)
	if err != nil {
		return false, err
	}
	r.Volume, r.Pod = found.Volume.ID, found.Pod
	if d.loss != nil {
		d.loss.live(r, found)
	}
	return true, d.book.save(d.Dir)
}

// observe reads all answers about an app. An app with an endpoint is a final error.
func (d *Driver) observe(ctx context.Context, r *Resource) (a platform.Answers, err error) {
	for _, x := range []struct {
		op   platform.Op
		into *[]byte
	}{{platform.ListEndpoints, &a.Endpoints}, {platform.ShowApp, &a.Show}, {platform.GetApp, &a.Get}, {platform.ListVolumes, &a.Volumes}} {
		reply, err := d.read(ctx, x.op, *r)
		if err != nil {
			return a, err
		}
		*x.into = reply.Out
		if x.op == platform.ListEndpoints && emptyList(reply.Out) != nil {
			return a, stop(r.Name + ": there is no proof that the app has no endpoint")
		}
		if x.op == platform.GetApp && reply.Code == 0 {
			if err := same(reply.Out, r); err != nil {
				return a, err
			}
		}
	}
	return a, nil
}

func emptyList(text []byte) error {
	var list []jsontext.Value
	if json.Unmarshal(text, &list) != nil || list == nil || len(list) > 0 {
		return platform.Plain("the list is not empty")
	}
	return nil
}

// stopped proves several times that no instance runs, and that nothing has the
// volume. This is good enough for a drill, and no proof for a takeover.
func (d *Driver) stopped(ctx context.Context, r *Resource) error {
	looks := 0
	return d.until(ctx, d.Time.Ready, "stop of "+r.Name, func() (bool, error) {
		if err := d.stoppedNow(ctx, r); err != nil {
			looks = 0
			return false, err
		}
		looks++
		return looks >= d.Time.Looks, nil
	})
}

func (d *Driver) stoppedNow(ctx context.Context, r *Resource) error {
	reply, err := d.read(ctx, platform.ShowApp, *r)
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
		return stop(r.Name + ": the platform shows a different app")
	}
	volumes, err := d.volumes(ctx, r)
	if err != nil {
		return err
	}
	if app.Status != "inactive" || app.Instances == nil || len(*app.Instances) > 0 {
		return platform.Plain("an instance of the source can still run")
	}
	if len(volumes) != 1 || volumes[0].Attached == nil || *volumes[0].Attached != 0 {
		return platform.Plain("the volume of the source is still attached")
	}
	return nil
}

type volume struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Attached *int   `json:"attachedInstancesCount"`
}

func (d *Driver) volumes(ctx context.Context, r *Resource) (list []volume, err error) {
	reply, err := d.read(ctx, platform.ListVolumes, *r)
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(reply.Out, &list) != nil || list == nil {
		return nil, platform.Plain("the list of the volumes does not have the known form")
	}
	for _, v := range list {
		if !identity.MatchString(v.ID) || v.Name != volumeName || len(list) > 1 || r.Volume != "" && v.ID != r.Volume {
			return nil, stop(r.Name + ": the app has a volume that is not planned, so nothing is changed")
		}
	}
	return list, nil
}
