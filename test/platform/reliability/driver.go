package reliability

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// Driver does one run. All fields are necessary.
type Driver struct {
	CLI   base.CLI
	Class string
	Time  base.Timing
	// Shape has the names in the .env file of the credentials.
	Shape base.Shape
	// Log gets each step and each command, but never an output or a secret.
	Log func(string)

	// Session is the run in dir. open makes it.
	*base.Session[Config]
	dir  string
	pace pace
	// odd counts the commands in a container that had no normal end. Only the soak has it.
	odd *atomic.Int64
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

// open begins to work with the folder of a run. The secrets of a run before it stay secret.
func (d *Driver) open(dir string, book *Ledger) {
	runner := base.Runner{}
	if d.Session != nil {
		runner = d.Session.Runner
	}
	runner.CLI, runner.Dir, runner.Permit, runner.Log = d.CLI, dir, d.permit, d.Log
	d.dir, d.Session = dir, &base.Session[Config]{Runner: runner, Book: book, Class: d.Class, Time: d.Time, Shape: d.Shape}
}

// Run does one test in a new folder of root, and always the cleanup. The end of ctx
// stops the test, but not the cleanup.
func (d *Driver) Run(ctx context.Context, root string, c Config) (s Summary, err error) {
	if err := c.Check(); err != nil {
		return s, err
	}
	if d.pace == (pace{}) {
		d.pace = normalPace
	}
	dir, book, err := reserve(root, c, d.Class)
	if err != nil {
		return s, err
	}
	d.open(dir, book)
	if err = d.Frame(ctx, time.Duration(c.Minutes)*time.Minute, "summary.json", d.test, func(end base.End) any {
		s = Summary{Result: end.Result, Track: c.Track, Class: d.Class, Takeover: "not-implemented: a start with an empty volume refuses, and this run does not test it",
			Fencing: "not-claimed", Refusal: "not-tested", Passed: d.Passed, Failed: d.Failed, NotProven: notProven(c.Track),
			Cleanup: end.Cleanup, Problems: end.Problems, Ledger: d.Book, Ended: end.At}
		for _, step := range d.Passed {
			if step.Facts["refusal"] != "" {
				s.Refusal = step.Facts["refusal"] + ": a second start in the same container"
			} else if step.Facts["refused"] != "" {
				s.Refusal = step.Facts["refused"] + ": a new volume outside the database folder"
			}
		}
		return s
	}); err != nil {
		s.Result = "fail"
	}
	return s, err
}

// Cleanup continues the cleanup of a run that did not end.
func (d *Driver) Cleanup(ctx context.Context, dir string) error {
	d.open(dir, nil)
	return d.Session.Cleanup(ctx)
}

func (d *Driver) test(ctx context.Context) error {
	if err := d.Version(ctx); err != nil {
		return err
	}
	switch d.Book.Config.Track {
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

// step also has the strange commands of a soak in the facts of a failed step.
func (d *Driver) step(name string, do func() (map[string]string, error)) error {
	return d.Step(name, func() (map[string]string, error) {
		facts, err := do()
		if err != nil && facts == nil {
			facts = map[string]string{}
		}
		if err != nil {
			d.strangeness(facts)
		}
		return facts, err
	})
}

// The commands ----------------------------------------------------------------

func (d *Driver) permit(dir string, args []string) error {
	if !d.permitted(dir, args) {
		return stop("the command is not permitted at this moment of the run")
	}
	return nil
}

// permitted has every command that the ledger allows now. Nothing else starts.
func (d *Driver) permitted(dir string, args []string) bool {
	l, profile := d.Book, d.Book.Config.Profile
	is := func(in, words string, more ...string) bool {
		return dir == in && slices.Equal(args, append(append(strings.Fields(words), more...), "--profile", profile, "--output", "json"))
	}
	if dir == emptyDir && slices.Equal(args, []string{"--version"}) || is(emptyDir, "apps list") || l.Zone != nil && is(emptyDir, "storage zones list") {
		return true
	}
	for _, r := range l.All() {
		if r.Kind != platform.App || r.State != Owned {
			continue
		}
		if is(emptyDir, "apps show --id", r.ID) || is(emptyDir, "apps volumes list --id", r.ID) || is(emptyDir, "apps endpoints list --id", r.ID) ||
			is(emptyDir, "api GET", "/mc/apps/"+r.ID) || is(emptyDir, "apps undeploy --id", r.ID, "--force") ||
			d.Closing && is(emptyDir, "apps delete --id", r.ID, "--force") {
			return true
		}
	}
	if z := l.Zone; z != nil {
		if d.Closing && z.State == Owned && is(emptyDir, "storage zones delete", z.ID, "--force") {
			return true
		}
		if !d.Closing && (z.State == Creating && is(emptyDir, "storage zones create", z.Name, "--region", string(z.Region), "--tier", base.Tier, "--s3", "--no-link", "--force") ||
			z.State == Owned && is(keyDir, "storage zones credentials", z.ID, "--connection", "s3", "--save-env")) {
			return true
		}
	}
	if d.Closing {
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
	return slices.ContainsFunc(target(l, *l.App).Containers, func(c platform.TargetContainer) bool { return inside(l.App, c.Name) })
}

// owner returns the app of a container.
func (d *Driver) owner(container string) *Resource {
	if container == receiver {
		return d.Book.Hook
	}
	return d.Book.App
}

func (d *Driver) head(container string) []string { return d.Console(d.owner(container), container) }

// The app ---------------------------------------------------------------------

func (d *Driver) deployArgs(container string) []string {
	return []string{"apps", "deploy", "--container", container, "--profile", d.Book.Config.Profile, "--output", "json"}
}

// deploy creates the app. Its private folder stays for startApp.
func (d *Driver) deploy(ctx context.Context, endpoint string, known map[string]string) error {
	settings, names, err := settings(d.Book, endpoint)
	if err != nil {
		return err
	}
	if err := d.Private(appDir, settings, names, known); err != nil {
		return err
	}
	if err := d.Create(ctx, d.Book.App, appDir, d.deployArgs(database)); err != nil {
		return err
	}
	return d.alive(ctx)
}

// live proves the exact app.
func (d *Driver) live(ctx context.Context) error {
	r := d.Book.App
	return d.Live(ctx, r, func(r Resource) platform.Target { return target(d.Book, r) },
		func(list []base.Volume, text []byte) ([]byte, error) { return d.elsewhere(r, list, text) })
}

func (d *Driver) alive(ctx context.Context) error {
	return d.Until(ctx, d.Time.Ready, "ready app", func() (bool, error) { return true, d.live(ctx) })
}

// stopApp stops only the exact app.
func (d *Driver) stopApp(ctx context.Context) error {
	if err := d.alive(ctx); err != nil {
		return err
	}
	return d.StopApp(ctx)
}

// startApp starts the same app again. Moves changes its image.
func (d *Driver) startApp(ctx context.Context) error {
	return d.StartApp(ctx, d.deployArgs(database), func() error {
		if d.Book.Config.Track != Moves {
			return nil
		}
		return d.newImage()
	}, func() error { return d.live(ctx) })
}

// newImage changes the image and its registry, and nothing else. The CLI takes the registry of
// a second deployment only from its own file, and not from bunny.jsonc or --registry.
func (d *Driver) newImage() error {
	settings, _, err := settings(d.Book, "")
	if err != nil {
		return err
	}
	link := filepath.Join(d.dir, base.LinkFile)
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
	db["registry"] = d.Book.Config.Registry
	if text, err = json.Marshal(saved); err != nil {
		return err
	}
	return errors.Join(os.WriteFile(link, text, 0o600), os.WriteFile(filepath.Join(d.dir, appDir, "bunny.jsonc"), settings, 0o600))
}
