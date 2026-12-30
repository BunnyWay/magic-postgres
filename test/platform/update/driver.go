package update

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/facts"
)

// notProven is in each plan and each result.
func (s Spec) notProven() []string {
	list := []string{
		"An update to a different major version, or a changed catalog: the run refuses both.",
		"A rollback after ALTER EXTENSION UPDATE, or after a change of the settings.",
		"A clean stop. The counts from the log are only a hint.",
		"Automatic takeover and fencing.",
	}
	if !s.backups() {
		return append(list, "Backups, load, public access, and a second container during the update.",
			"The exact downtime. proven_seconds is only an upper limit.")
	}
	list = append(list, "Load, and public access. The app in the same pod writes only two rows each second.",
		"The app of a customer. A loop in the initial image stands in for it, and its own image never changes.")
	if s.Case == Legacy {
		return append(list, "A rollback, an outage of S3, or a crash.")
	}
	if s.interrupt() {
		list = append(list, "A restore of the latest data or of the next incremental backup, and a rollback after a restore.")
	} else {
		list = append(list, "A restore from these backups, and a rollback after a restore.", "An update during a backup.")
	}
	switch s.Case {
	case FirstUpdate:
		return append(list, "A rollback, an outage of S3, or a crash.")
	case Outages:
		return append(list, "A real outage of Bunny Storage. The test closes the name of S3 only in the container of its own database.",
			"A crash of the computer, or a lost volume. The test ends all processes of Postgres with SIGKILL.", "A volume that becomes full.")
	case Crashes:
		return append(list, "An outage of S3.", "A crash of the computer, or a lost volume. The test ends all processes of Postgres with SIGKILL.")
	}
	return append(list, "An update during an outage of S3, or after a crash.")
}

// Driver does one run. All fields are necessary.
type Driver struct {
	CLI   base.CLI
	Class string
	Time  base.Timing
	// Log gets each step and each command, but never an output or a secret.
	Log func(string)

	// Session is the run in dir. open makes it.
	*base.Session[Config]
	dir    string
	spec   Spec
	image  Image // The image that must run now.
	result *Summary
	// endpoint and key are for the zone of the run.
	endpoint, key string
	passphrase    string    // The one of the backups. Legacy has none.
	approval      string    // Only the second app can receive its own approval.
	moment        string    // The recovery point, only for the first full backup.
	recovery      *Recovery // From the begin of the restore, only in the source.
	starts        int       // How many times the database started until now.
	// unknownCLI is true from the begin of a run until the CLI has the known version after the
	// test. Until then, the cleanup sends no command to the cloud.
	unknownCLI bool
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
	Result    string               `json:"result"`
	Case      string               `json:"case"`
	Class     string               `json:"class"`
	Initial   string               `json:"initial"`
	Target    string               `json:"target"`
	Rollback  string               `json:"rollback"`
	Legacy    *LegacyResult        `json:"legacy,omitempty"`
	First     *FirstResult         `json:"first_backup,omitempty"`
	ClientTLS map[string]bool      `json:"client_tls,omitempty"`
	Passed    []base.Step          `json:"passed_steps"`
	Changes   []Change             `json:"changes"`
	Crashes   []Crash              `json:"crashes,omitempty"`
	Logs      []LogCount           `json:"log_counts"`
	Events    []Event              `json:"log_events"`
	NotProven []string             `json:"not_proven"`
	Cleanup   string               `json:"cleanup"`
	Problems  string               `json:"problems,omitempty"`
	Ledger    *base.Ledger[Config] `json:"ledger"`
	Ended     time.Time            `json:"ended_at"`
}

// ResultFile is the result, in the folder of the run.
const ResultFile = base.EvidenceDir + "/" + resultName

const (
	resultName = "update.json"
	ledgerFile = base.LedgerFile
)

// open begins to work with the folder of a run.
func (d *Driver) open(dir string, book *base.Ledger[Config]) {
	d.dir, d.Session = dir, &base.Session[Config]{Runner: base.Runner{CLI: d.CLI, Dir: dir, Permit: d.permit, Log: d.Log},
		Book: book, Class: d.Class, Time: d.Time, Shape: base.Recorded}
}

// Run does the test in a new folder of root, and always the cleanup. The end of ctx
// stops the test, but not the cleanup.
func (d *Driver) Run(ctx context.Context, root string, spec Spec) (s Summary, err error) {
	if err := spec.Check(d.Class, time.Now()); err != nil {
		return s, err
	}
	dir, book, err := base.Reserve(root, spec.config(spec.Initial), d.Class)
	if err != nil {
		return s, err
	}
	d.open(dir, book)
	d.spec, d.result, d.unknownCLI = spec, &s, true
	s = Summary{Case: spec.Case, Class: d.Class, Initial: spec.Initial.Name, Target: spec.Target.Name, Rollback: spec.Rollback, NotProven: spec.notProven()}
	if !spec.rollback() {
		s.Rollback = "" // It has none.
	}
	err = d.Frame(ctx, time.Duration(spec.Minutes)*time.Minute, resultName, func(ctx context.Context) (err error) {
		defer func() { err = errors.Join(err, d.sameCLI(ctx)) }() // Also after a panic.
		return d.test(ctx)
	}, func(end base.End) any {
		s.Result, s.Cleanup, s.Problems, s.Ended = end.Result, end.Cleanup, end.Problems, end.At
		s.Passed, s.Ledger = d.Passed, d.Book
		if d.recovery != nil && d.recovery.Restore != nil && !d.recovery.Restore.Closed {
			s.Cleanup = "incomplete"
		}
		return s
	})
	if s.Cleanup == "incomplete" {
		err = errors.Join(err, platform.Plain("the cleanup has no proof. Use nativestart cleanup -root "+root))
	}
	if err != nil {
		s.Result = "fail"
	}
	return s, err
}

// sameCLI fails a run if a different version of the CLI came during it, and then the cleanup deletes
// nothing in the cloud. After the test, two answers one after the other must have the known version.
// The end of ctx does not stop it.
func (d *Driver) sameCLI(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	for range 2 {
		if err := d.until(ctx, d.Time.Gone, "answer of the CLI", func() error { return d.Version(ctx) }); err != nil {
			return err
		}
	}
	d.unknownCLI = false
	return nil
}

const rowsEach = 500

func (d *Driver) test(ctx context.Context) error {
	if err := d.Version(ctx); err != nil {
		return err
	}
	var first, now Revision
	var values map[string]string
	type step struct {
		name string
		do   func() error
	}
	// more proves that the database takes writes, and that it did not start again.
	more := func(name string) step {
		return step{"Write rows " + name, func() error {
			next, err := d.write(ctx, now.Rows+1, now.Rows+rowsEach)
			if err == nil && next.Started != now.Started {
				err = base.Stop("the database started again without a request")
			}
			now = next
			return err
		}}
	}
	// protected proves that the app writes, that the backups work, and that all rows stay.
	protected := func(name string) step {
		return step{"Prove the app and the backups with the " + name, func() (err error) {
			if err = d.alive(ctx); err != nil {
				return err
			}
			if values, err = d.protected(ctx); err != nil {
				return err
			}
			if d.spec.Case == Legacy {
				if err = d.encryptedBackup(ctx, values); err != nil {
					return err
				}
			}
			if d.spec.interrupt() {
				if err = d.archiveBase(ctx, now, values); err != nil {
					return err
				}
			}
			after, err := d.lookAgain(ctx, now.Rows)
			if err == nil && after.Started != now.Started {
				err = base.Stop("the database started again without a request")
			}
			return err
		}}
	}
	started := func(stage string) error {
		d.started(ctx, stage)
		if d.spec.Case == Backups {
			return d.clientTLS(ctx, stage, now.Started)
		}
		return nil
	}
	change := func(name string, to Image, during func() error) (err error) {
		build := ""
		if name == "rollback" {
			build = first.Build
		}
		if now, err = d.change(ctx, name, to, now, build, during); err != nil {
			return err
		}
		return started(name)
	}
	zone := step{"Create one zone without a pull zone", func() (err error) {
		d.endpoint, d.key, err = d.NewZone(ctx)
		return err
	}}
	deploy := step{"Deploy the initial image with an empty volume", func() error { return d.deploy(ctx) }}
	fill := step{"Write rows, and use extensions", func() (err error) {
		// Only the facts decide, so a lost answer does not repeat a change.
		_, lost := d.ask(ctx, "extensions", facts.InstallScript)
		if first, err = d.write(ctx, 1, rowsEach); err != nil {
			return errors.Join(lost, err)
		}
		now = first
		return started("initial")
	}}
	update := step{"Update to the target", func() error { return change("update", d.spec.Target, nil) }}
	rollback := step{"Go back to the initial image", func() error { return change("rollback", d.spec.Initial, nil) }}

	paused := func(last bool) step {
		return step{"Check the first full backup before the image change", func() (err error) {
			values, err = d.paused(ctx, last)
			return err
		}}
	}

	restoreFull := step{"Stop the source and restore the first full backup with approval", func() error {
		return d.restore(ctx, now, &d.result.First.Recovery)
	}}

	var outage *closing
	var last string // The last change file of the outage.
	closeS3 := func(name string) step {
		return step{"Close S3 for the " + name, func() (err error) {
			outage, err = d.closeS3(ctx)
			return err
		}}
	}
	// waits proves that the new container has the outage too, and then ends it. The database
	// starts only after that, so the number of its rows comes later.
	waits := func(before int) error {
		if err := d.until(ctx, d.Time.Ready, "MP305 from the new start", func() error { return d.waits(ctx, before) }); err != nil {
			return err
		}
		return errors.Join(outage.closed(ctx), outage.open(ctx))
	}
	arrived := step{"All change files of the outage arrive", func() (err error) {
		values, err = outage.arrived(ctx, last)
		return err
	}}

	var steps []step
	switch d.spec.Case {
	case Plain:
		steps = []step{deploy, fill, update, more("with the target"), rollback, more("after the rollback")}
	case Backups:
		steps = []step{zone, deploy, fill, protected("initial image"), update, more("with the target"), protected("target"),
			rollback, more("after the rollback"), protected("initial image after the rollback")}
	case Legacy:
		d.result.Legacy = &LegacyResult{}
		steps = []step{zone, deploy, fill, protected("initial image"), update, more("with the target"), protected("target"),
			{"Stop the source and restore both sets of rows with approval", func() error { return d.restore(ctx, now, &d.result.Legacy.Recovery) }}}
	case FirstUpdate:
		d.result.First = &FirstResult{}
		steps = []step{zone, deploy, fill, paused(true), update, more("with the target"), protected("target"), restoreFull}
	case FirstRollback:
		d.result.First = &FirstResult{}
		steps = []step{zone, deploy, fill, paused(false), update, more("with the target"),
			paused(true), rollback, more("after the rollback"), protected("initial image after the rollback"), restoreFull}
	case Outages:
		steps = []step{zone, deploy, fill, protected("initial image"),
			closeS3("initial image"), more("during the outage"),
			{"Update to the target during the outage", func() (err error) {
				if last, err = outage.endFile(ctx); err != nil {
					return err
				}
				return change("update", d.spec.Target, func() error { return waits(0) })
			}},
			arrived, more("with the target"), protected("target"),
			closeS3("target"), more("during the long outage"),
			{"Wait until many change files wait for S3", func() error {
				n, err := outage.lasts(ctx, lateFiles)
				values = map[string]string{"files_wait": fmt.Sprint(n)}
				return errors.Join(err, d.alive(ctx))
			}},
			more("late in the long outage"),
			{"Crash during the long outage, and start on the same volume", func() (err error) {
				if last, err = outage.endFile(ctx); err != nil {
					return err
				}
				if err = outage.closed(ctx); err != nil {
					return err
				}
				var before int
				if err = d.until(ctx, d.Time.Ready, "answer of the log", func() (err error) {
					before, err = d.waiting(ctx)
					return err
				}); err != nil {
					return err
				}
				now, err = d.restart(ctx, "crash in the outage", now, func() error { return waits(before) })
				return err
			}},
			arrived, more("after the crash"), protected("target after the crash")}
	case Crashes:
		steps = []step{zone, deploy, fill, protected("initial image"),
			{"Crash, and update to the target", func() error {
				return d.crashed(ctx, "crash before the update", &now, func() error { return change("update", d.spec.Target, nil) })
			}},
			more("with the target"), protected("target"),
			{"Crash, and start on the same volume", func() (err error) {
				now, err = d.restart(ctx, "crash of the target", now, nil)
				return err
			}},
			more("after the crash"), protected("target after the crash"),
			{"Crash, and go back to the initial image", func() error {
				return d.crashed(ctx, "crash before the rollback", &now, func() error { return change("rollback", d.spec.Initial, nil) })
			}},
			more("after the rollback"), protected("initial image after the rollback")}
	}
	for _, step := range steps {
		values = nil
		if err := d.Step(step.name, func() (map[string]string, error) {
			err := step.do()
			return values, err
		}); err != nil {
			return err
		}
	}
	return nil
}

// started counts one more start of the database in the log.
func (d *Driver) started(ctx context.Context, after string) {
	d.starts++
	d.logs(ctx, after, d.starts)
}

// write sends rows one time. After a lost answer, only the rows decide.
func (d *Driver) write(ctx context.Context, from, to int) (Revision, error) {
	_, lost := d.ask(ctx, "write", facts.WriteScript(d.Book.Run, from, to))
	r, err := d.lookAgain(ctx, to)
	if err != nil {
		return r, errors.Join(lost, err)
	}
	return r, nil
}

// lookAgain is a look at a database that runs. A session of the console can close too early.
func (d *Driver) lookAgain(ctx context.Context, rows int) (r Revision, err error) {
	return r, d.until(ctx, d.Time.Ready, "facts of the database", func() error {
		r, err = d.look(ctx, rows)
		return err
	})
}

// The commands ----------------------------------------------------------------

func (d *Driver) permit(dir string, args []string) error {
	if d.Closing && d.unknownCLI {
		return base.Stop("the CLI does not have the known version, so the cleanup changes nothing in the cloud")
	}
	if !d.permitted(dir, args) {
		return base.Stop("the command is not permitted at this moment of the run")
	}
	return nil
}

// permitted has every command that the ledger allows now. Nothing else starts.
func (d *Driver) permitted(dir string, args []string) bool {
	app, zone, profile := d.Book.App, d.Book.Zone, d.Book.Config.Profile
	is := func(in, words string, more ...string) bool {
		return dir == in && slices.Equal(args, append(append(strings.Fields(words), more...), "--profile", profile, "--output", "json"))
	}
	if dir == base.EmptyDir && slices.Equal(args, []string{"--version"}) || is(base.EmptyDir, "apps list") || zone != nil && is(base.EmptyDir, "storage zones list") {
		return true
	}
	for _, r := range append([]*base.Resource{app}, d.Book.Extra...) {
		if r.State == base.Owned && (is(base.EmptyDir, "apps show --id", r.ID) || is(base.EmptyDir, "apps volumes list --id", r.ID) ||
			is(base.EmptyDir, "apps endpoints list --id", r.ID) || is(base.EmptyDir, "api GET", "/mc/apps/"+r.ID) ||
			d.Closing && (is(base.EmptyDir, "apps undeploy --id", r.ID, "--force") || is(base.EmptyDir, "apps delete --id", r.ID, "--force"))) {
			return true
		}
	}
	if d.Closing {
		return zone != nil && zone.State == base.Owned && is(base.EmptyDir, "storage zones delete", zone.ID, "--force")
	}
	if zone != nil && (zone.State == base.Creating && is(base.EmptyDir, "storage zones create", zone.Name, "--region", string(zone.Region), "--tier", base.Tier, "--s3", "--no-link", "--force") ||
		zone.State == base.Owned && is(base.KeyDir, "storage zones credentials", zone.ID, "--connection", "s3", "--save-env")) {
		return true
	}
	if dir == base.AppDir {
		return slices.Equal(args, d.deployArgs()) &&
			(app.State == base.Creating || app.State == base.Owned && !d.Book.StartAsked.IsZero() && !d.Book.Started)
	}
	if dir != base.EmptyDir || app.State != base.Owned {
		return false
	}
	if d.spec.restores() {
		if zone != nil && d.recovery != nil && is(base.EmptyDir, "apps undeploy --id", app.ID, "--force") {
			return true
		}
		if zone == nil && d.approval != "" && slices.Equal(args, d.approvalArgs()) {
			return true
		}
		for _, word := range restoreSearches {
			if slices.Equal(args, d.logArgs(word)) {
				return true
			}
		}
	}
	for _, c := range d.containers() {
		if head := d.head(c.Name); app.Pod != "" && len(args) == len(head)+1 && slices.Equal(args[:len(head)], head) {
			return true
		}
	}
	return slices.ContainsFunc(append(needles[:], waitNeedle), func(n [2]string) bool { return slices.Equal(args, d.logArgs(n[0])) })
}

func (d *Driver) deployArgs() []string {
	return []string{"apps", "deploy", "--container", database, "--profile", d.spec.Profile, "--output", "json"}
}

// send deploys the settings in the folder of the app.
func (d *Driver) send(ctx context.Context) error {
	return d.Change(ctx, base.AppDir, d.Time.Change, d.deployArgs())
}

// until looks again until the step is done.
func (d *Driver) until(ctx context.Context, limit time.Duration, what string, look func() error) error {
	return d.Until(ctx, limit, what, func() (bool, error) { return true, look() })
}

// The app ---------------------------------------------------------------------

// live proves the exact app with the image of this moment.
func (d *Driver) live(ctx context.Context) error {
	return d.Live(ctx, d.Book.App, func(r base.Resource) platform.Target {
		return target(d.spec.Profile, d.spec.Region, r, d.containers())
	}, nil)
}

// deploy creates the app. The secrets are only in .env, and never an argument. Then it
// deletes .env, as the guide says: a change of the image must work without this file.
func (d *Driver) deploy(ctx context.Context) error {
	d.image = d.spec.Initial
	settings, err := d.spec.settings(d.Book, d.image, d.endpoint)
	if err != nil {
		return err
	}
	names := []string{secretPassword}
	if d.spec.backups() {
		names = append(names, secretKey)
		if d.spec.Case != Legacy {
			names, d.passphrase = append(names, secretPassphrase), base.RandomHex(24)
		}
	}
	if err := d.Private(base.AppDir, settings, names, map[string]string{secretKey: d.key, secretPassphrase: d.passphrase}); err != nil {
		return err
	}
	// Create of the base looks one more time before the first proof. The proof of the exact app is enough.
	if err := d.Begin(ctx, d.Book.App); err != nil {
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
	return os.Remove(filepath.Join(d.dir, base.AppDir, ".env"))
}

func (d *Driver) ready(ctx context.Context) error {
	got, err := d.ask(ctx, "ready", readyScript)
	if err == nil && got["ready"] != "42" {
		err = platform.Plain("the database does not answer")
	}
	return err
}

// configure changes the image in the settings, and nothing else.
func (d *Driver) configure(to Image) error {
	d.image = to
	settings, err := d.spec.settings(d.Book, to, d.endpoint)
	if err != nil {
		return err
	}
	if d.Leaks(string(settings)) {
		return base.Stop("a secret must not be in bunny.jsonc")
	}
	return os.WriteFile(filepath.Join(d.dir, base.AppDir, "bunny.jsonc"), settings, 0o600)
}

// change deploys a different image to the same app, and waits for the proof that it
// runs with the same data on the same volume. build is the expected build, or empty
// for one that is only different. during can act between the command and the proof.
func (d *Driver) change(ctx context.Context, name string, to Image, before Revision, build string, during func() error) (Revision, error) {
	if err := d.live(ctx); err != nil {
		return Revision{}, err
	}
	if err := d.relink(); err != nil {
		return Revision{}, err
	}
	if err := d.configure(to); err != nil {
		return Revision{}, err
	}
	c := Change{Name: name, Asked: time.Now().UTC(), Poll: d.Time.Poll.Seconds(), Before: before}
	d.Book.StartAsked, d.Book.Started = c.Asked, false
	if err := d.Save(); err != nil {
		return Revision{}, err
	}
	at := time.Now()
	if err := d.send(ctx); err != nil {
		return Revision{}, err
	}
	c.Command = time.Since(at).Seconds()
	d.Book.Started = true
	if err := d.Save(); err != nil {
		return Revision{}, err
	}
	if during != nil {
		if err := during(); err != nil {
			return Revision{}, err
		}
	}
	err := d.until(ctx, d.Time.Ready, "proof of the new image", func() (err error) {
		if err = d.live(ctx); err != nil {
			return err
		}
		if c.After, err = d.look(ctx, before.Rows); err != nil {
			return err
		}
		if err = follows(before, c.After, build); err == nil && d.spec.backups() {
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

var errOther = base.Stop("this is a different database or a different volume")

// follows compares two revisions. The old container can still answer for some time,
// so an unchanged build is no fatal error.
func follows(before, after Revision, build string) error {
	switch {
	case after.SystemID != before.SystemID || after.Volume != before.Volume:
		return errOther
	case after.major() != before.major() || after.Catalog != before.Catalog:
		return base.Stop("the major version or the catalog is different")
	case !maps.Equal(after.Extensions, before.Extensions):
		return base.Stop("the versions of the installed extensions changed")
	case after.Digest == before.Digest:
		return base.Stop("the digest did not change")
	case after.Build == before.Build:
		return platform.Plain("the container still has the same program and packages")
	case after.Started <= before.Started:
		return platform.Plain("the database did not start again")
	case build != "" && after.Build != build:
		return base.Stop("the container does not have the content of the initial image")
	}
	return nil
}

// relink writes the registry into the file that the CLI saved. For an existing
// container, the CLI reads only this file: with the registry in bunny.jsonc alone, it ends
// well, but the app keeps the registry from before. The exact ID in the file also proves that a
// deployment cannot create a second app.
func (d *Driver) relink() error {
	path := filepath.Join(d.dir, base.LinkFile)
	var link map[string]any
	text, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(text, &link) != nil || link["id"] != d.Book.App.ID {
		return base.Stop("BLOCKED: the CLI did not save the ID of the app in its folder, so a deployment could create a second app")
	}
	containers, _ := link["containers"].(map[string]any)
	db, _ := containers[database].(map[string]any)
	if db == nil {
		return base.Stop("BLOCKED: the CLI did not save the container of the database in its folder, so a deployment could use the wrong registry")
	}
	db["registry"] = d.spec.Registry
	if text, err = json.Marshal(link); err != nil {
		return err
	}
	return os.WriteFile(path, text, 0o600)
}
