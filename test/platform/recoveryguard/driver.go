package recoveryguard

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/files"
)

// Driver does one run. CLI, Class, Time, and Log are necessary.
type Driver struct {
	CLI   base.CLI
	Class string
	Time  base.Timing
	// Log gets each step and each command, but never an output or a secret.
	Log func(string)
	// Connect opens the zone of the run. Nil is files.Bunny.
	Connect func(region base.Place, zone, key string) (*files.Zone, error)
	// RemoveDocker removes what a run left in Docker on this computer. Nil is the real one.
	RemoveDocker func(run string) error

	config Config
	// units has all apps. The source is the first one, and guard is the second one.
	units         []*unit
	source, guard *unit

	endpoint, key string
	passphrase    string
	// plain leaves the passphrase out, so the backups have no encryption.
	plain bool
	store *files.Zone
}

// Summary is the result of a run. It has no secret and no raw output.
type Summary struct {
	Result string `json:"result"`
	Class  string `json:"class"`
	Image  string `json:"image"`
	// Refusal is the code of the refusal with a backup and without an approval.
	Refusal   string               `json:"refusal"`
	Restore   string               `json:"restore"`
	Takeover  string               `json:"automatic_takeover"`
	Fencing   string               `json:"fencing"`
	Passed    []base.Step          `json:"passed_steps"`
	NotProven []string             `json:"not_proven"`
	Cleanup   string               `json:"cleanup"`
	Problems  string               `json:"problems,omitempty"`
	Source    *base.Ledger[Record] `json:"source"`
	Guard     *base.Ledger[Record] `json:"guard"`
	Ended     time.Time            `json:"ended_at"`
}

func stop(text string) error { return base.Stop(text) }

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
		free, err := base.Lock(u.dir, "a different process uses this folder. Try again")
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
			bad = base.Leaked
		}
		if bad == nil {
			bad = base.WriteJSON(filepath.Join(d.source.dir, file), s)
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
			Fencing: "not-claimed", Passed: d.source.Passed, NotProven: NotProven, Cleanup: end.cleanup, Problems: end.problems,
			Source: d.source.Book, Guard: d.guard.Book, Ended: end.ended}
		for _, step := range d.source.Passed {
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
	if err := d.source.Version(ctx); err != nil {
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
		if err := d.source.Step(p.name, p.do); err != nil {
			return err
		}
	}
	for _, x := range cases(d.source.Book.Run) {
		if err := d.source.Step(x.name, func() (map[string]string, error) {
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

// The steps -------------------------------------------------------------------

func (d *Driver) zone(ctx context.Context) (_ map[string]string, err error) {
	if d.endpoint, d.key, err = d.source.NewZone(ctx); err != nil {
		return nil, err
	}
	connect := d.Connect
	if connect == nil {
		connect = files.Bunny
	}
	z := d.source.Book.Zone
	d.store, err = connect(z.Region, z.Name, d.key)
	return map[string]string{"zone": z.ID}, err
}

func (d *Driver) fill(ctx context.Context) (map[string]string, error) {
	if !d.plain {
		d.passphrase = base.RandomHex(24)
	}
	if err := d.deploy(ctx, d.source); err != nil {
		return nil, err
	}
	err := d.source.until(ctx, d.Time.Ready, "first backup", func() error {
		out, err := d.inside(ctx, d.source, d.Time.Call, "status", statusScript)
		if err == nil && !(lastBackup.MatchString(out) && calmFiles.MatchString(out) && noGaps.MatchString(out)) {
			err = platform.Plain("the status shows no complete backup")
		}
		return err
	})
	return map[string]string{"app": d.source.Book.App.ID, "volume": d.source.Book.App.Volume}, err
}

// stopUnit proves several times that no instance of an app runs. This only keeps S3
// quiet for the comparison. It is no proof for a takeover.
func (d *Driver) stopUnit(ctx context.Context, u *unit) error {
	if _, err := d.exact(ctx, u); err != nil {
		return err
	}
	if err := u.send(ctx, d.stopArgs(u)); err != nil {
		return err
	}
	if err := u.Stopped(ctx); err != nil {
		return err
	}
	u.stopped = true
	return nil
}

// notIdle is a hint, because no run on the platform used a command yet.
const notIdle = platform.Plain("BLOCKED if the command in bunny.jsonc does not replace the program of the image. See the README")

func (d *Driver) idle(ctx context.Context) (look map[string]string, err error) {
	d.guard.command = idle
	if err := d.deploy(ctx, d.guard); err != nil {
		return nil, errors.Join(err, notIdle)
	}
	if v := d.guard.Book.App.Volume; v == "" || v == d.source.Book.App.Volume {
		return nil, stop("the guard app has the volume of the source")
	}
	err = d.guard.until(ctx, d.Time.Ready, "idle container", func() error {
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
	err = d.guard.until(ctx, d.Time.Ready, "quiet S3", func() error {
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
	return append([]string{"storage", "zones", "create", d.source.Book.Zone.Name, "--region", string(d.source.Book.Zone.Region), "--tier", base.Tier, "--s3", "--no-link", "--force"}, d.tail()...)
}

func (d *Driver) keyArgs() []string {
	return append([]string{"storage", "zones", "credentials", d.source.Book.Zone.ID, "--connection", "s3", "--save-env"}, d.tail()...)
}

func (d *Driver) stopArgs(u *unit) []string {
	return append([]string{"apps", "undeploy", "--id", u.Book.App.ID, "--force"}, d.tail()...)
}

func (d *Driver) restartArgs(u *unit) []string {
	return append([]string{"apps", "restart", "--id", u.Book.App.ID}, d.tail()...)
}

// approveArgs is the only setting that the test changes in a command. It is no secret.
func (d *Driver) approveArgs(u *unit) []string {
	return append([]string{"apps", "env", "set", approvalName, u.approval, "--id", u.Book.App.ID, "--container", database}, d.tail()...)
}

func (d *Driver) forgetArgs(u *unit, name string) []string {
	return append([]string{"apps", "env", "remove", name, "--id", u.Book.App.ID, "--container", database}, d.tail()...)
}

// free tells if an app can start: the source and each other app with the same place in
// S3 must have the proof of a stop. Before a new start of the source, all others need it.
func (d *Driver) free(u *unit) bool {
	return !slices.ContainsFunc(d.units, func(o *unit) bool {
		return o != u && !o.stopped && (o == d.source ||
			o.Book.App.State != base.Planned && (u == d.source || o.env["BACKUP_NAME"] == u.env["BACKUP_NAME"]))
	})
}

// removes has every command of the cleanup. A deletion needs a resource that the ledger owns.
func (d *Driver) removes(u *unit, args []string) bool {
	is := func(words ...string) bool {
		return slices.Equal(args, append(words, "--profile", u.Book.Config.Profile, "--output", "json"))
	}
	return is("apps", "list") || is("storage", "zones", "list") || slices.ContainsFunc(u.Book.All(), func(r *base.Resource) bool {
		if r.State != base.Owned {
			return false
		}
		if r.Kind == platform.Zone {
			return is("storage", "zones", "delete", r.ID, "--force")
		}
		return is("api", "GET", "/mc/apps/"+r.ID) || is("apps", "volumes", "list", "--id", r.ID) ||
			is("apps", "undeploy", "--id", r.ID, "--force") || is("apps", "delete", "--id", r.ID, "--force")
	})
}

// permitted has every command of the test, and none of them deletes. The cleanup has
// its own list.
func (d *Driver) permitted(u *unit, dir string, args []string) bool {
	if dir == emptyDir && slices.Equal(args, []string{"--version"}) {
		return true
	} else if u.Closing {
		return dir == emptyDir && d.removes(u, args)
	}
	a, z := u.Book.App, d.source.Book.Zone
	is := func(want []string) bool { return slices.Equal(args, want) }
	reads := func(words ...string) bool { return is(append(words, d.tail()...)) }
	switch dir {
	case appDir:
		first := a.State == base.Creating && (u != d.source || z.State == base.Owned)
		again := a.State == base.Owned && u.stopped && !u.Book.StartAsked.IsZero() && !u.Book.Started
		return is(d.deployArgs()) && (first || again) && d.free(u)
	case keyDir:
		return u == d.source && z.State == base.Owned && is(d.keyArgs())
	case emptyDir:
	default:
		return false
	}
	switch {
	case reads("apps", "list"), reads("storage", "zones", "list"):
		return true
	case z.State == base.Creating && is(d.zoneArgs()):
		return u == d.source
	case a.State != base.Owned || a.ID == "":
		return false
	case u == d.source && !u.stopped && is(d.restartArgs(u)):
		return true
	case (u == d.source || u.approval != "") && !u.stopped && is(d.stopArgs(u)):
		return true
	case u != d.source && u.approval != "" && !u.stopped && (is(d.approveArgs(u)) || is(d.restartArgs(u)) ||
		is(d.forgetArgs(u, approvalName)) || is(d.forgetArgs(u, momentName))):
		return true
	}
	if slices.ContainsFunc(slices.Concat(searches, restoreSearches), func(word string) bool { return is(d.logArgs(u, word)) }) {
		return true
	}
	if head := d.head(u); a.Pod != "" && len(args) == len(head)+1 && slices.Equal(args[:len(head)], head) {
		return true
	}
	return reads("apps", "show", "--id", a.ID) || reads("apps", "volumes", "list", "--id", a.ID) ||
		reads("apps", "endpoints", "list", "--id", a.ID) || reads("api", "GET", "/mc/apps/"+a.ID)
}

// send changes something in the folder without settings. After an error, it can still have an effect.
func (u *unit) send(ctx context.Context, args []string) error {
	return u.Change(ctx, emptyDir, u.Time.Change, args)
}

func (d *Driver) leaks(text string) bool {
	return slices.ContainsFunc(d.units, func(u *unit) bool { return u.Leaks(text) })
}

// until looks again until there is no error. The error is the one of the last look.
func (u *unit) until(ctx context.Context, limit time.Duration, what string, look func() error) error {
	return u.Until(ctx, limit, what, func() (bool, error) { return true, look() })
}

// The resources ---------------------------------------------------------------

// write saves the settings and the secrets in a private folder. The CLI starts there, so
// no secret is an argument.
func (d *Driver) write(u *unit) error {
	more, names := u.env, secretNames
	if more == nil {
		more = named(placeName(d.source.Book.Run))
	}
	if d.plain {
		more = maps.Clone(more)
		if _, keep := more["BACKUP_PASSPHRASE"]; !keep {
			more["BACKUP_PASSPHRASE"] = ""
		}
		names = []string{secretNames[0], secretNames[2]}
	}
	text, err := d.config.settings(u.Book.App.Name, d.endpoint, d.source.Book.Zone.Name, more, u.command)
	if err != nil {
		return err
	}
	return u.Private(appDir, text, names, map[string]string{secretNames[1]: d.passphrase, secretNames[2]: d.key})
}

// deploy starts the CLI in the private folder. The folder stays until the cleanup, because a
// new start of the app needs the link that the CLI saves there.
func (d *Driver) deploy(ctx context.Context, u *unit) error {
	if err := d.write(u); err != nil {
		return err
	}
	if err := u.Create(ctx, u.Book.App, appDir, d.deployArgs()); err != nil {
		return err
	}
	return u.until(ctx, u.Time.Ready, "ready app", func() error { return d.live(ctx, u) })
}

// again starts a stopped app with the same volume and the same settings. Nobody repeats it: after
// an error, the cleanup also looks for a second app.
func (d *Driver) again(ctx context.Context, u *unit) error {
	u.was = map[string]int{}
	for _, word := range append([]string{codeOld}, signs...) {
		if err := u.until(ctx, u.Time.Ready, "log before the start", func() error {
			found, err := d.search(ctx, u, word)
			u.was[word] = found[word]
			return err
		}); err != nil {
			return err
		}
	}
	sent, err := u.Redeploy(ctx, d.deployArgs(), func() error { return nil })
	u.stopped = false
	return errors.Join(sent, err)
}

// live proves the exact app: ID, name, digest, registry, one pod, one attached volume
// with the known ID, and no endpoint.
func (d *Driver) live(ctx context.Context, u *unit) error {
	err := u.Live(ctx, u.Book.App, d.config.target, nil)
	if err == nil && u.found != nil {
		u.found(*u.Book.App)
	}
	return err
}

// The cleanup -----------------------------------------------------------------

// Cleanup removes what one folder of a run still owns. It creates nothing, and you can
// repeat it.
func (d *Driver) Cleanup(ctx context.Context, dir string) error {
	return errors.Join(d.removeLocal(dir), d.open(dir, nil).Session.Cleanup(ctx))
}

// CleanupAll removes what all dead runs in root left, also in the folders of the groups.
// A run that still works has a lock, so it stays, and gives an error.
func (d *Driver) CleanupAll(ctx context.Context, root string) error {
	var problems []error
	var apps, zones []string
	for _, dir := range append([]string{root}, groupDirs(root)...) {
		old, err := base.Runs[Record](dir, GroupNames)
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
		if u.Book.App.State == base.Planned && (u.Book.Zone == nil || u.Book.Zone.State == base.Planned) {
			// Nothing started, so this needs no answer of the platform.
			u.Book.Closed = true
			err = errors.Join(err, u.Save(), d.removeLocal(u.dir))
			continue
		}
		book := u.Book
		// The cleanup of the base asks for the version only one time.
		err = errors.Join(err, u.until(ctx, u.Time.Gone, "answer of the CLI", func() error { return u.Version(ctx) }),
			d.removeLocal(u.dir), u.Session.Cleanup(ctx))
		if u.Book == nil { // The ledger is damaged. The result still needs one.
			u.Book = book
		}
		if !u.Book.Closed {
			err = errors.Join(err, platform.Plain("the cleanup has no proof. Use: recoveryguard cleanup -dir "+u.dir))
		}
	}
	return err
}
