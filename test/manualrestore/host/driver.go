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
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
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
	// Probe is only for the run with 80 GB. It deploys the empty source, reads the free
	// space of its volume, and removes everything.
	Probe bool
	// Log gets each step and each command, but never an output.
	Log func(string)

	book    *Ledger
	gate    *gate
	secrets []string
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

// fatal is an error that a new look cannot change.
type fatal struct{ error }

func (f fatal) Unwrap() error { return f.error }

func stop(text string) error { return fatal{platform.Plain(text)} }

// Run does the drill, and always the cleanup. The end of ctx stops the drill, but
// not the cleanup.
func (d *Driver) Run(ctx context.Context) (s Summary, err error) {
	if err := d.Config.Check(); err != nil {
		return s, err
	}
	if !d.Simulated && (len(Blockers) > 0 || d.Shape != Recorded || d.Class != RealClass) {
		return s, platform.Plain("a real run is not possible with these values, or a blocker stops it")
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
	if d.Probe && !d.Config.full() {
		return s, platform.Plain("the preflight is only for a specification with full_volume")
	}
	if err := d.Config.Fits(drill.recover); err != nil && !d.Probe {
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
	d.book, d.gate = newLedger(d.Config, run, d.Simulated), newGate(d.Dir, false)
	if err := d.book.save(d.Dir); err != nil {
		return s, err
	}

	s = Summary{Class: d.Class, Failover: "not-tested", StopMeans: "only a condition of this drill, not a safe takeover", Ledger: d.book, StartedAt: now()}
	if d.Config.Scale != nil {
		if d.large, err = newLarge(d); err != nil {
			return s, err // No command started yet.
		}
		// The run takes hours, so it looks less often.
		s.Scale, d.Time.Work, d.Time.Poll = &d.large.out, d.large.hours(), 3*d.Time.Poll
		d.large.recover = drill.recover
		if d.Config.full() {
			// lifetime_hours has these 2 hours. A deletion can take longer than usual.
			d.Time.Cleanup, d.Time.Gone = fullCleanup, 3*d.Time.Gone
		}
		if d.Probe {
			d.Time.Work = probeLimit
		}
	}
	if d.Config.Loss != nil {
		if d.loss, err = newLoss(d); err != nil {
			return s, err // No command started yet.
		}
		d.Time.Work, d.Time.Cleanup = time.Duration(d.Config.Loss.Minutes)*time.Minute, time.Duration(d.Config.Loss.Cleanup)*time.Minute
	}
	defer func() {
		// Also after a panic.
		left := d.cleanup(ctx)
		s.Cleanup, s.Result, s.EndedAt = "complete", "pass", now()
		if left != nil {
			s.Cleanup = "incomplete"
		}
		if d.loss != nil {
			err = errors.Join(err, d.loss.finish(err == nil && left == nil, &s))
		}
		if err = errors.Join(err, left); err != nil || len(s.Passed) != len(d.modes()) {
			s.Result = "fail"
		} else if d.Probe {
			s.Result = "room-proven" // And no restore.
		}
		if err != nil {
			s.Problems = err.Error()
		}
		if text, bad := json.Marshal(s, jsontext.WithIndent("  "), nano.FormatDurationAsNano(true)); bad == nil {
			err = errors.Join(err, d.keep("summary.json", string(text)))
		} else {
			err = errors.Join(err, bad)
		}
	}()
	work, cancel := context.WithTimeout(ctx, d.Time.Work)
	defer cancel()
	err = d.drill(work, drill, &s)
	return s, err
}

// modes are the restores of this run.
func (d *Driver) modes() []string {
	if d.Probe {
		return nil
	}
	if d.Config.Scale != nil || d.Config.Loss != nil {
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
	zone, source, destination := d.book.Zone, d.book.Source, d.book.Destination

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
	if err := d.create(ctx, zone, emptyDir, d.command(platform.CreateZone, *zone)); err != nil {
		return err
	}
	if err := d.isolated(ctx, zone); err != nil {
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
	d.secrets = append(d.secrets, password, passphrase)
	err = d.deploy(ctx, source, sourceEnv(write.endpoint, zone.Name), map[string]string{
		"SECRET_POSTGRES_PASSWORD": password, "SECRET_BACKUP_PASSPHRASE": passphrase, "SECRET_S3_SECRET_KEY": write.secret})
	if err != nil {
		return err
	}
	if d.Probe {
		if err := d.begun(ctx, source); err != nil {
			return err
		}
		return d.large.prove(ctx, source, true)
	}
	d.say("Write the test rows and make the backup")
	manifest, err := d.fill(ctx, source, f)
	if err != nil {
		return err
	}
	if err := d.keep("manifest", manifest.text); err != nil {
		return err
	}

	if d.large != nil {
		if err := d.large.last(ctx, source); err != nil {
			return err
		}
	}
	asked := time.Now()
	if d.loss != nil {
		if err := d.loss.crash(ctx, source); err != nil {
			return err
		}
	} else if err := d.stop(ctx, source); err != nil {
		return err
	}
	s.Stopped = now()
	stopped := time.Now()

	d.say("Deploy the destination, only with the read-only password")
	password = randomHex(24)
	d.secrets = append(d.secrets, password)
	err = d.deploy(ctx, destination, destinationEnv(), map[string]string{
		"SECRET_POSTGRES_PASSWORD": password, "SECRET_DRILL_PASSPHRASE": passphrase, "SECRET_DRILL_S3_READ_KEY": read.secret})
	if err != nil {
		return err
	}
	if err := d.prepare(ctx, destination, f, manifest); err != nil {
		return err
	}
	if d.large != nil {
		d.large.out.Seconds.Stop, d.large.out.Seconds.Destination = stopped.Sub(asked).Seconds(), time.Since(stopped).Seconds()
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
		if d.large != nil {
			d.say("Check all data of the copy")
			if err := d.large.check(ctx, destination, out, asked); err != nil {
				return fmt.Errorf("check of the copy: %w", err)
			}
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
	c, err := platform.Spec{Profile: d.Config.Profile, StorageRegion: region, StorageTier: tier}.
		Command(op, platform.Resource{ID: r.ID, Name: r.Name, App: r.ID})
	if err != nil {
		return nil // call refuses it.
	}
	return c.Args()
}

// admit has all checks before a command starts.
func (d *Driver) admit(ctx context.Context, dir string, args []string, shown string) error {
	if len(args) == 0 {
		return stop("a command has a wrong value")
	}
	if d.leaks(strings.Join(args, "\x00")) {
		return stop("a secret must not be in a command")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.gate.permit(dir, args); err != nil {
		return err
	}
	d.Log("bunny " + shown)
	return nil
}

func (d *Driver) call(ctx context.Context, dir string, limit time.Duration, args []string, shown string) (Reply, error) {
	if err := d.admit(ctx, dir, args, shown); err != nil {
		return Reply{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	reply, err := d.CLI.Run(ctx, filepath.Join(d.Dir, dir), args)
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

// change drops the output, because it can have secrets and proves nothing. The end
// of ctx does not cut a change that started: it could still have an effect later.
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
	if err := d.change(ctx, dir, args); err != nil {
		return err
	}
	return d.until(ctx, d.Time.Ready, "sign of "+r.Name, func() (bool, error) { return d.find(ctx, r) })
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
		if z.Region != region {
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
		d.secrets = append(d.secrets, c.secret)
	}
	// A fifth line is the address of a pull zone, for example.
	if !https || !d.book.s3(endpoint) || len(values) != 4 || values[d.Shape.Region] != strings.ToLower(region) ||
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

// deploy writes the settings and the secrets into a private folder, and starts the
// CLI there. So no secret is an argument. Then it waits for exactly the wanted app.
func (d *Driver) deploy(ctx context.Context, r *Resource, env, secrets map[string]string) error {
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
	err = d.create(ctx, r, dir, args)
	os.RemoveAll(path) // Before the long wait. The cleanup looks again.
	if err != nil {
		return err
	}
	return d.until(ctx, d.Time.Ready, "ready app "+r.Name, func() (bool, error) { return d.live(ctx, r) })
}

// live proves the ID, the name, the digest, the registry, one pod, one attached
// volume, and no endpoint. It learns the IDs of the pod and of the volume.
func (d *Driver) live(ctx context.Context, r *Resource) (bool, error) {
	var a platform.Answers
	for _, x := range []struct {
		op   platform.Op
		into *[]byte
	}{{platform.ListEndpoints, &a.Endpoints}, {platform.ShowApp, &a.Show}, {platform.GetApp, &a.Get}, {platform.ListVolumes, &a.Volumes}} {
		reply, err := d.read(ctx, x.op, *r)
		if err != nil {
			return false, err
		}
		*x.into = reply.Out
		if x.op == platform.ListEndpoints && emptyList(reply.Out) != nil {
			return false, stop(r.Name + ": there is no proof that the app has no endpoint")
		}
		if x.op == platform.GetApp && reply.Code == 0 {
			if err := same(reply.Out, r); err != nil {
				return false, err
			}
		}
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
