package host

import (
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// A large run takes up to 21 hours, and the computer that runs it can start again. The long
// steps do not need the driver: the jobs, the backup, the restore, and the looks at the free
// space run in the containers. So a new driver continues with the first step that has no
// saved result. It never starts a job, a creation, or a change of the settings again.

// Suspended is the cause of a context that ends without a decision of a person, for example
// at the end of the computer. A large run then keeps its resources.
var Suspended = errors.New("the run stopped, and its resources stay. They cost money until the command continue or cleanup ends")

// Signals returns a context for a run. Ctrl-C comes from a person, so it starts the cleanup.
// SIGTERM and SIGHUP can be the end of the computer, or of its terminal.
func Signals() (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(context.Background())
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for s := range signals {
			if s == os.Interrupt {
				cancel(nil)
			} else {
				cancel(Suspended)
			}
		}
	}()
	return ctx, func() {
		signal.Stop(signals)
		close(signals)
		cancel(nil)
	}
}

// suspended tells if a large run stops without its cleanup.
func (d *Driver) suspended(ctx context.Context) bool {
	return d.large != nil && errors.Is(context.Cause(ctx), Suspended)
}

const (
	progressFile = "progress.json"
	// secretsFile is in privateDir until the cleanup. The new app needs its values after the
	// load, and each check for a secret needs them until the end.
	secretsFile = "secrets.json"
)

// progress is the state of a large run on the disk. It has no secret.
type progress struct {
	// Start is the sum of everything that must not change during the run.
	Start string    `json:"start"`
	Began time.Time `json:"began"`
	// Seen is the last sign of life of a driver.
	Seen time.Time `json:"seen"`
	// Done has the names of all steps with a saved result.
	Done   []string `json:"done"`
	Breaks []pause  `json:"breaks"`
	// Closed is true from the start of the cleanup. Problem is why the run failed before it.
	Closed  bool   `json:"closed"`
	Problem string `json:"problem"`

	// BackupBegan and BackupEnded are the times of the full backup. Uploaded is directly
	// before the last proven upload, and Approved directly before the approval.
	BackupBegan time.Time `json:"backup_began"`
	BackupEnded time.Time `json:"backup_ended"`
	Uploaded    time.Time `json:"uploaded"`
	Approved    time.Time `json:"approved"`
	Stopped     string    `json:"stopped"`
	// Programs has the two values of each Space that are not in the summary.
	Programs map[string][2]int64 `json:"programs"`
	Out      ScaleSummary        `json:"out"`
}

// pause is a time without a driver, and the step that waited.
type pause struct {
	Step    string  `json:"step"`
	Seconds float64 `json:"seconds"`
}

func loadProgress(dir string) (*progress, error) {
	text, err := os.ReadFile(filepath.Join(dir, progressFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, platform.Plain("the folder has no saved progress, for example because an older build made it. Only cleanup works there")
	}
	var p progress
	if err != nil || json.Unmarshal(text, &p, json.RejectUnknownMembers(true)) != nil {
		return nil, platform.Plain("the saved progress is damaged. Only cleanup works there")
	}
	return &p, nil
}

func (p *progress) save(dir string) error {
	text, err := json.Marshal(p, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return err
	}
	return writeSynced(filepath.Join(dir, progressFile), text)
}

// closeProgress is for the command cleanup. A folder without a readable progress cannot
// continue anyway.
func closeProgress(dir string) error {
	p, err := loadProgress(dir)
	if err != nil || p.Closed {
		return nil
	}
	p.Closed = true
	return p.save(dir)
}

func (l *large) save() error {
	p := &l.saved
	p.Seen, p.Out, p.Programs = time.Now().UTC(), l.out, map[string][2]int64{}
	for name, s := range map[string]*Space{"source": l.out.Source, "destination": l.out.Destination} {
		if s != nil {
			p.Programs[name] = [2]int64{s.program, s.earlier}
		}
	}
	return p.save(l.d.Dir)
}

// close records the start of the cleanup, and why the run failed.
func (l *large) close(failed error) error {
	if !l.saved.Closed && failed != nil {
		if l.saved.Problem = failed.Error(); l.d.leaks(l.saved.Problem) {
			l.saved.Problem = "the run failed, and the reason has a secret"
		}
	}
	l.saved.Closed = true
	return l.save()
}

// complete tells if each step has its result.
func (l *large) complete() bool { return len(l.saved.Done) == len(l.steps()) }

// mustStay returns a sum of the run, its specification, its time limit, and all scripts of
// this program. So a different build with the same scripts can continue.
func mustStay(b *Ledger, r *scale.Report) (string, error) {
	source, err := b.Config.scaleFiles(true)
	if err != nil {
		return "", err
	}
	text, err := json.Marshal(struct {
		Run, Report string
		Simulated   bool
		Config      Config
		Spec        scale.Spec
		Expires     time.Time
		Files       map[string][]byte
		Job, Room   string
	}{b.Run, r.Run, b.Simulated, b.Config, r.Spec, r.Expires, source, string(jobFile), RoomScript}, json.Deterministic(true))
	return fmt.Sprintf("%x", sha256.Sum256(text)), err
}

// secrets are the values that the new app needs too.
type secrets struct {
	Endpoint   string `json:"endpoint"`
	Key        string `json:"key"`
	Password   string `json:"password"`
	Passphrase string `json:"passphrase"`
}

func (l *large) keepSecrets() error {
	text, err := json.Marshal(l.secrets)
	if err != nil {
		return err
	}
	return writeSynced(filepath.Join(l.d.Dir, privateDir, secretsFile), text)
}

func (l *large) readSecrets() error {
	text, err := os.ReadFile(filepath.Join(l.d.Dir, privateDir, secretsFile))
	s := &l.secrets
	if err != nil || json.Unmarshal(text, s, json.RejectUnknownMembers(true)) != nil || !l.d.book.s3(s.Endpoint) ||
		!usable.MatchString(s.Key) || !usable.MatchString(s.Password) || !usable.MatchString(s.Passphrase) {
		return platform.Plain("the folder does not have the passwords of the run")
	}
	l.d.runner.Hide(s.Key, s.Password, s.Passphrase)
	return nil
}

// Continue goes on with a large run after the death of its driver, to its end and the
// cleanup. An error before the first step changes nothing: then Continue can start again, or
// Cleanup removes everything. Continue needs the same fields as Run, but no Config.
func (d *Driver) Continue(ctx context.Context) (s Summary, err error) {
	if err := d.possible(); err != nil {
		return s, err
	}
	if _, err := d.files(); err != nil {
		return s, err
	}
	unlock, err := lock(d.Dir)
	if err != nil {
		return s, err
	}
	defer unlock()
	if d.book, err = loadLedger(d.Dir); err != nil {
		return s, err
	}
	if d.book.Simulated != d.Simulated {
		return s, platform.Plain("a rehearsal and a real run must stay apart")
	}
	if d.book.Config.Scale == nil {
		return s, platform.Plain("only a large run can continue. Use cleanup")
	}
	if zone := d.book.Zone; zone.Region == "" { // An older record, perhaps from before the zone.
		zone.Region = platform.Place(zone.Region.Code())
	}
	d.Config = d.book.Config
	d.connect(false)
	if err := d.oldLarge(); err != nil {
		return s, err
	}
	l := d.large
	if l.saved.Closed {
		why := l.saved.Problem
		if why == "" && !l.complete() {
			why = "the cleanup began before the end of the run"
		}
		if err := d.version(ctx); err != nil {
			return s, err
		}
		if err := l.again("cleanup"); err != nil {
			return s, err
		}
		return d.toEnd(ctx, func(context.Context, *Summary) error {
			if why != "" {
				return platform.Plain(why)
			}
			return nil
		})
	}
	over := platform.Plain("the time limit of the run is over. It counts from the first start. Use cleanup")
	if !time.Now().Before(l.report.Expires) {
		return s, over
	}
	next := step{name: "cleanup"}
	if !l.complete() {
		next = l.steps()[len(l.saved.Done)]
	}
	d.say("Prove that the run, its image, and its resources are the same")
	limited, cancel := context.WithDeadline(ctx, l.report.Expires)
	defer cancel()
	err = l.same(limited, next)
	if !time.Now().Before(l.report.Expires) {
		return s, over
	}
	if d.suspended(ctx) {
		return s, Suspended // Not a refusal: nobody finished the proofs.
	}
	if err != nil {
		return s, fmt.Errorf("the run does not continue, and nothing is changed: %w", err)
	}
	if err := l.again(next.name); err != nil {
		return s, err
	}
	return d.toEnd(ctx, func(ctx context.Context, _ *Summary) error { return l.run(ctx) })
}

// oldLarge reads the state of a large run, and proves that it belongs to the ledger.
func (d *Driver) oldLarge() error {
	if _, err := os.Lstat(filepath.Join(d.Dir, evidenceDir, summaryFile)); !os.IsNotExist(err) {
		return platform.Plain("the run ended, and has its summary. If something is left, use cleanup")
	}
	p, err := loadProgress(d.Dir)
	if err != nil {
		return err
	}
	report, err := scale.OpenReport(filepath.Join(d.Dir, evidenceDir))
	if err != nil {
		return platform.Plain("the report of the run is not readable. Use cleanup")
	}
	if sum, err := mustStay(d.book, report); err != nil || sum != p.Start {
		return errors.Join(platform.Plain("the run, its specification, or the scripts of this program are not the ones of the start. Use the program of the start, or cleanup"), err)
	}
	l := d.enlarge(report)
	l.saved, l.out = *p, p.Out
	for name, s := range map[string]*Space{"source": l.out.Source, "destination": l.out.Destination} {
		if s != nil {
			s.program, s.earlier = p.Programs[name][0], p.Programs[name][1]
		}
	}
	steps := l.steps()
	damaged := platform.Plain("the saved progress does not fit the files of the run. Use cleanup")
	if len(p.Done) > len(steps) {
		return damaged
	}
	for i, name := range p.Done {
		if steps[i].name != name {
			return damaged
		}
	}
	sent, err := scale.ReadJournal(l.path(journalName))
	if err != nil {
		return err
	}
	l.lost = sent.Lost
	d.gate.resume(d.book, sent)
	for _, r := range []*Resource{d.book.Source, d.book.Destination} {
		for _, job := range r.Jobs {
			l.open[onceJob(r, job)] = true
		}
	}
	if p.Closed {
		return nil // The cleanup needs no more, and perhaps the secrets are gone.
	}
	if l.did(stepLast) {
		if l.manifest, err = scale.ReadManifest(l.path(manifestName)); err == nil {
			err = l.manifest.Check(report.Run, report.Spec)
		}
		if err != nil {
			return errors.Join(damaged, err)
		}
	}
	if l.did(stepSource) {
		if report.Source == nil || report.Manifest != l.manifest.Sum() || report.Source.Manifest != report.Manifest {
			return damaged
		}
		l.source = *report.Source
	}
	return l.emptyPrivate()
}

// emptyPrivate removes what the dead driver left in the private folder, except the passwords
// of a run that needs them.
func (l *large) emptyPrivate() error {
	keep := l.did(stepPasswords)
	path := filepath.Join(l.d.Dir, privateDir)
	files, err := os.ReadDir(path)
	if err != nil {
		return platform.Plain("the private folder of the run is not readable. Use cleanup")
	}
	for _, f := range files {
		if keep && f.Name() == secretsFile {
			continue
		}
		if err := os.RemoveAll(filepath.Join(path, f.Name())); err != nil {
			return platform.Plain("an old file with a secret stays in the private folder. Use cleanup")
		}
	}
	if !keep {
		return nil
	}
	return l.readSecrets()
}

// again records that the run continues in this step.
func (l *large) again(name string) error {
	l.saved.Breaks = append(l.saved.Breaks, pause{name, max(0, time.Since(l.saved.Seen).Seconds())})
	l.out.Continued, l.out.ContinuedIn = len(l.saved.Breaks), append(l.out.ContinuedIn, name)
	l.d.say("Continue with the step: " + name)
	return l.save()
}

// away is how long the run had no driver in one of these steps, and false for never.
func (l *large) away(steps ...string) (all time.Duration, ever bool) {
	for _, b := range l.saved.Breaks {
		if slices.Contains(steps, b.Step) {
			all, ever = all+time.Duration(b.Seconds*float64(time.Second)), true
		}
	}
	return all.Round(time.Second), ever
}

// notes say what the pauses change in the evidence.
func (l *large) notes() (notes []string) {
	if long, ever := l.away(stepLast, stepSource, stepBackup, stepUpload); ever {
		notes = append(notes, fmt.Sprintf("writes without the driver: it was dead for %v while the source ran, and sent no order then", long))
	}
	if long, ever := l.away(stepLoss, stepNew, stepApproval, stepRestore); ever {
		notes = append(notes, fmt.Sprintf("the exact times restore and ready_after_loss: the driver was dead for %v before the first query, so they can be too long", long))
	}
	return notes
}

// follows is true one time for each job that started before the death of the driver. The new
// driver then only looks at the job.
func (l *large) follows(r *Resource, job string) bool {
	key := onceJob(r, job)
	open := l.open[key]
	delete(l.open, key)
	if open {
		l.d.say("The job " + job + " started before, so only follow it")
	}
	return open
}

// same proves each resource before the first step. It changes nothing.
func (l *large) same(ctx context.Context, next step) error {
	if err := l.d.version(ctx); err != nil {
		return err
	}
	for _, r := range l.d.book.all() {
		err := l.d.until(ctx, l.d.Time.Ready, "proof of the same resource", func() (bool, error) { return true, l.stands(ctx, r, next) })
		if err != nil {
			return fmt.Errorf("%s %s: %w", r.Kind, r.Name, err)
		}
	}
	return nil
}

// stands proves that a resource is as the ledger says.
func (l *large) stands(ctx context.Context, r *Resource, next step) error {
	d := l.d
	if r.State == Creating {
		return nil // The step of its creation decides.
	}
	losing := r == d.book.Source && !l.lost.IsZero()
	there, err := d.find(ctx, r)
	switch {
	case err != nil:
		return err
	case r.State == Planned && there:
		return stop("a resource already has this name, but the run did not create it")
	case r.State == Gone && (there || !losing):
		return stop("its state does not fit the ledger, which says that it is gone")
	case r.State == Planned, r.State == Gone, losing && !there:
		return nil
	case !there:
		return stop("it does not exist now, and the run did not delete it")
	case r.Kind == platform.Zone:
		return d.isolated(ctx, r)
	case !losing && !next.starts:
		_, err := d.live(ctx, r)
		return err
	}
	return l.starting(ctx, r)
}

// starting proves an app that can be without a pod now.
func (l *large) starting(ctx context.Context, r *Resource) error {
	a, err := l.d.observe(ctx, r)
	if err == nil {
		err = l.d.Config.target(*r).CompareStarting(a)
	}
	return err
}

// unanswered is for a creation that the dead driver started. Nobody knows its effect, so the
// cleanup looks for the resource.
func unanswered(r *Resource) error {
	return platform.Plain("the creation of " + r.Name + " has no answer, and must not start again")
}
