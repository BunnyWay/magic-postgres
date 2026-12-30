package host

import (
	"cmp"
	"context"
	nano "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	Shape base.Shape
	Time  Timing
	// Class is the class that recover.sh must report. A real run accepts only
	// RealClass.
	Class     string
	Simulated bool
	// Log gets each step and each command, but never an output.
	Log func(string)

	book *Ledger
	gate *gate
	// shared has the parts of the base, for this ledger.
	shared *base.Session[account]
	// large is nil in the small drill.
	large *large
	// loss is nil without the crash test.
	loss *loss
	// raised has the texts of the errors that after-backup.sql defines.
	raised []string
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
	unlock, err := base.Lock(d.Dir, "a different process uses this run")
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
	d.raised = nil
	for _, m := range raise.FindAllSubmatch(f.after, -1) {
		d.raised = append(d.raised, string(m[1]))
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
	endpoint, write, err := d.shared.Credentials(ctx, filepath.Join(privateDir, writeDir))
	if err != nil {
		return err
	}
	same, read, err := d.shared.Credentials(ctx, filepath.Join(privateDir, readDir), "--read-only")
	if err != nil {
		return err
	}
	if write == read || same != endpoint {
		return platform.Plain("the two passwords of the zone are not different, or not for the same address")
	}

	d.say("Deploy the source")
	password, passphrase := randomHex(24), randomHex(24)
	d.shared.Hide(password, passphrase)
	err = d.deploy(ctx, source, sourceEnv(endpoint, zone.Name), map[string]string{
		"SECRET_POSTGRES_PASSWORD": password, "SECRET_BACKUP_PASSPHRASE": passphrase, "SECRET_S3_SECRET_KEY": write})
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
	d.shared.Hide(password)
	err = d.deploy(ctx, destination, destinationEnv(), map[string]string{
		"SECRET_POSTGRES_PASSWORD": password, "SECRET_DRILL_PASSPHRASE": passphrase, "SECRET_DRILL_S3_READ_KEY": read})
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
		} else if err := d.shared.Stopped(ctx); err != nil {
			return err
		}
		out, err := d.restore(ctx, destination, mode, endpoint, zone.Name, manifest)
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
	if err := d.shared.Version(ctx); err != nil {
		return err
	}
	for _, r := range d.book.all() {
		if there, err := d.find(ctx, r); err != nil || there {
			return cmp.Or[error](err, platform.Plain("a resource already has the name "+r.Name))
		}
	}
	d.say("Create the zone, without a pull zone")
	return d.shared.CreateZone(ctx)
}

// stop stops the source cleanly, and proves it.
func (d *Driver) stop(ctx context.Context, source *Resource) error {
	d.say("Stop the source, and prove it")
	if there, err := d.mine(ctx, source); err != nil || !there {
		return cmp.Or[error](err, platform.Plain("the source does not exist now"))
	}
	args, err := d.shared.Command(platform.UndeployApp, &source.Resource)
	if err != nil {
		return err
	}
	if err := d.change(ctx, emptyDir, args); err != nil {
		return err
	}
	return d.shared.Stopped(ctx)
}

func (d *Driver) say(text string) { d.Log("# " + text) }

func (d *Driver) change(ctx context.Context, dir string, args []string) error {
	return d.shared.Change(ctx, dir, d.Time.Change, args)
}

func (d *Driver) leaks(text string) bool { return d.shared.Leaks(text) }

// keep saves evidence, but never a secret.
func (d *Driver) keep(name, text string) error {
	if d.leaks(text) {
		return stop("a secret is in the evidence, so nothing is saved: " + name)
	}
	return base.WriteFile(filepath.Join(d.Dir, evidenceDir, name), []byte(strings.TrimSuffix(text, "\n")))
}

// until is the wait of the base.
func (d *Driver) until(ctx context.Context, limit time.Duration, what string, look func() (bool, error)) error {
	return d.shared.Until(ctx, limit, what, look)
}

// The resources ---------------------------------------------------------------

// find looks for exactly this resource, and learns its ID.
func (d *Driver) find(ctx context.Context, r *Resource) (bool, error) {
	there, err := d.shared.Find(ctx, &r.Resource)
	switch {
	case errors.Is(err, base.ErrTwice):
		err = stop(r.Name + ": more than one resource has this name. A person must look at them")
	case errors.Is(err, base.ErrOther):
		err = stop(r.Name + ": the ID and the name do not belong together, so nothing is changed")
	}
	return there, err
}

// create is for an app. After an error, the app can still exist, so the drill stops, and the
// cleanup looks for it.
func (d *Driver) create(ctx context.Context, r *Resource, dir string, args []string) error {
	if err := d.shared.Begin(ctx, &r.Resource); err != nil {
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

// isolated proves the zone of an earlier driver again.
func (d *Driver) isolated(ctx context.Context) error {
	if err := d.shared.Isolated(ctx, &d.book.Zone.Resource); err != nil {
		return fmt.Errorf("there is no proof that the zone has no pull zone: %w", err)
	}
	return nil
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
	for name, value := range secrets { // The base gives an unknown secret a random value.
		if !base.IsPassword(value) {
			return base.Stop(name + " has no usable value")
		}
	}
	dir := filepath.Join(privateDir, r.Dir)
	path := filepath.Join(d.Dir, dir)
	settings, err := d.Config.app(r.Name, env)
	if err != nil {
		return err
	}
	defer os.RemoveAll(path)
	if err := d.shared.Private(dir, settings, slices.Sorted(maps.Keys(secrets)), secrets); err != nil {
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
	return d.proved(ctx, r, platform.Target.Compare)
}

// running is live for an app that the platform does not show as active yet.
func (d *Driver) running(ctx context.Context, r *Resource) (bool, error) {
	return d.proved(ctx, r, platform.Target.CompareRunning)
}

func (d *Driver) proved(ctx context.Context, r *Resource, compare func(platform.Target, platform.Answers) (platform.Target, error)) (bool, error) {
	a, err := d.observe(ctx, r)
	if err != nil {
		return false, err
	}
	found, err := compare(d.Config.target(*r), a)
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
	if a.Endpoints, err = d.shared.NoEndpoint(ctx, &r.Resource); err != nil {
		return a, err
	}
	for _, x := range []struct {
		op   platform.Op
		into *[]byte
	}{{platform.ShowApp, &a.Show}, {platform.GetApp, &a.Get}, {platform.ListVolumes, &a.Volumes}} {
		reply, err := d.shared.Read(ctx, x.op, &r.Resource)
		if err != nil {
			return a, err
		}
		*x.into = reply.Out
		if x.op == platform.GetApp && reply.Code == 0 {
			if err := same(reply.Out, r); err != nil {
				return a, err
			}
		}
	}
	return a, nil
}
