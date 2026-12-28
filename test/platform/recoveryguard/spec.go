// Package recoveryguard proves on Magic Containers that the image refuses to start on
// a fresh volume if its place in S3 has a backup and nobody approved a recovery, and
// that it restores the volume after an approval. README.md and NATIVE.md have the
// commands, and what a result does not prove.
package recoveryguard

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// Config is what the operator selects. It has no field for a secret.
type Config struct {
	Profile, Image, Registry string
	// Region has all apps of the run.
	Region base.Place
	// Minutes limits the test. The cleanup has its own time.
	Minutes int
	// Allowance is a careful guess for this run, and never a measured cost.
	Allowance float64
}

const (
	database   = "db"
	volumeName = "postgres-data"
	volumeGB   = 1
	maxMinutes = 45

	emptyDir   = base.EmptyDir
	privateDir = base.PrivateDir
	appDir     = base.AppDir
	keyDir     = base.KeyDir
	// ResultFile is the result, in the folder of the source.
	ResultFile = base.EvidenceDir + "/recoveryguard.json"
)

// idle keeps the container of the guard app alive without a start of the image. It is
// only a setting of the app: the image stays the same. It ends without a person.
var idle = []string{"tini", "--", "sleep", "3600"}

// NotProven is in each plan and each result.
var NotProven = []string{
	"The refusal in the own start of the platform. The run starts the unchanged program with the settings of the app, but through apps console.",
	"A restore, with or without an approval.",
	"Automatic takeover and fencing. The stopped source is only a condition of this run.",
	"A volume that became empty, or that a person attached again. The volume of the guard app is new.",
	"A real outage of Bunny Storage. The run closes the name of S3 only in its own container.",
}

// parts splits the run into one ledger for each app, because one ledger has only one app. So the
// proven cleanup of the base works for all. The first one is the source, and has the zone.
func (c Config) parts(apps int) []Record {
	list := make([]Record, apps)
	for i := range list {
		list[i] = Record{Track: persistence, Profile: c.Profile, Image: c.Image, Registry: c.Registry, Region: c.Region,
			Minutes: c.Minutes, Allowance: c.Allowance / float64(apps)}
	}
	list[0].Track = withZone
	return list
}

// Check refuses a new run that is not complete, or in a region that the setting does not have.
func (c Config) Check() error {
	if _, err := c.Region.New(); err != nil {
		return err
	}
	if c.Minutes > maxMinutes {
		return platform.Plain(fmt.Sprintf("the test can have %d minutes at most", maxMinutes))
	}
	return c.parts(1)[0].Check()
}

func (c Config) target(r base.Resource) platform.Target {
	return c.parts(1)[0].target(r)
}

// The names of the two tracks are the ones of the tool reliability, because each cleanup must read
// the ledgers of the other tool.
const (
	persistence = "persistence"
	withZone    = "s3-outage"
)

// tracks has what a run of each track can own. The command nativestart cleanup also ends the runs of
// the tools reliability and update.
var tracks = map[string]base.Parts{
	persistence:    {},
	withZone:       {Zone: true},
	"sidecar":      {},
	"soak":         {Zone: true, Hook: true},
	"no-volume":    {Bare: true},
	"wrong-folder": {Bare: true, Other: "other-data"},
	"events":       {Zone: true, Hook: true},
	"moves":        {},
}

// Record is the configuration in a ledger. Its form never changes.
type Record struct {
	Track          string     `json:"track"`
	Profile        string     `json:"profile"`
	Image          string     `json:"image"`
	Registry       string     `json:"registry"`
	PublicRegistry string     `json:"public_registry,omitzero"`
	Region         base.Place `json:"region,omitzero"`
	Minutes        int        `json:"minutes"`
	Load           int        `json:"load_minutes,omitzero"`
	Allowance      float64    `json:"allowance_usd"`
	// Outside is only in older ledgers. Nothing reads the value.
	Outside *float64 `json:"outside_usd,omitzero"`
}

// Check refuses a ledger that no tool wrote. The limits of the other tools are in these tools.
func (c Record) Check() error {
	if _, ok := tracks[c.Track]; !ok {
		return platform.Plain("the ledger has an unknown track")
	}
	if c.Minutes < 1 || !(c.Allowance > 0 && c.Allowance <= 5) {
		return platform.Plain("the test needs a limit of at least 1 minute, and an allowance above 0, and 5 USD at most")
	}
	return cmp.Or(c.Region.Check(), c.target(base.Resource{ID: "check", Name: "check"}).Check())
}

// Account is the profile of the CLI.
func (c Record) Account() string { return c.Profile }

// Parts has the resources of a run.
func (c Record) Parts() base.Parts {
	p := tracks[c.Track]
	p.App, p.Volume, p.Region = c.Track, volumeName, c.Region
	return p
}

func (c Record) target(r base.Resource) platform.Target {
	return platform.Target{Profile: c.Profile, App: r.ID, Name: r.Name, Region: c.Region.Code(), Pod: r.Pod,
		Containers: []platform.TargetContainer{{Name: database, Image: c.Image, Registry: c.Registry}},
		Volume:     platform.TargetVolume{ID: r.Volume, Name: volumeName, GB: volumeGB}}
}

// unit is one app with its folder and its ledger. The source also has the zone.
type unit struct {
	*base.Session[Record]
	dir string
	// env has the settings of the app that the other apps do not have. Nil is the backup
	// name of the run, and no approval.
	env map[string]string
	// command replaces the program of the image. Nil is the program itself.
	command []string
	// was has how often each code was in the log of this app before its last start.
	was map[string]int
	// stopped is the proof that no instance runs. approval is from the log of this app.
	stopped  bool
	approval string
	// found gets the app after each good look at it. Nil is no function.
	found func(base.Resource)
}

// open begins to work with the folder of a run.
func (d *Driver) open(dir string, book *base.Ledger[Record]) *unit {
	u := &unit{dir: dir}
	permit := func(dir string, args []string) error {
		if d.leaks(strings.Join(args, "\x00")) {
			return stop("a secret must not be in a command")
		}
		if !d.permitted(u, dir, args) {
			return stop("the command is not permitted at this moment of the run")
		}
		return nil
	}
	u.Session = &base.Session[Record]{Runner: base.Runner{CLI: d.CLI, Dir: dir, Permit: permit, Log: d.Log},
		Book: book, Class: d.Class, Time: d.Time, Shape: base.Recorded}
	return u
}

// reserve makes the folders of all apps before anything exists on the platform.
func (d *Driver) reserve(root string, c Config, apps int) error {
	books, err := base.ReserveAll(root, d.Class, GroupNames, c.parts(apps)...)
	if err != nil {
		return err
	}
	d.config = c
	d.use(root, books)
	return nil
}

func (d *Driver) use(root string, books []*base.Ledger[Record]) {
	d.units = nil
	for _, l := range books {
		d.units = append(d.units, d.open(filepath.Join(root, l.Run), l))
	}
	if d.source = d.units[0]; len(books) > 1 {
		d.guard = d.units[1]
	}
}

// dry returns the driver of a dry run. The runs have the names RUN1, RUN2, and so on.
func dry(c Config, apps int) *Driver {
	d := &Driver{config: c}
	var books []*base.Ledger[Record]
	for i, p := range c.parts(apps) {
		books = append(books, base.NewLedger(p, fmt.Sprintf("RUN%d", i+1), ""))
	}
	d.use("", books)
	return d
}

// secretNames are the lines in .env. bunny.jsonc has only these names.
var secretNames = []string{"SECRET_POSTGRES_PASSWORD", "SECRET_BACKUP_PASSPHRASE", "SECRET_S3_SECRET_KEY"}

// settings returns bunny.jsonc. more has the settings that are not the same in all apps.
// An empty value is no setting.
func (c Config) settings(app, endpoint, zone string, more map[string]string, command []string) ([]byte, error) {
	type object = map[string]any
	env := map[string]string{"POSTGRES_PASSWORD": secretNames[0], "BACKUPS": "on", "BACKUP_PASSPHRASE": secretNames[1],
		"S3_ENDPOINT": endpoint, "S3_BUCKET": zone, "S3_SECRET_KEY": secretNames[2]}
	maps.Copy(env, more)
	maps.DeleteFunc(env, func(_, value string) bool { return value == "" })
	container := object{"image": c.Image, "registry": c.Registry, "endpoints": []string{}, "env": env,
		"volumes": []object{{"name": volumeName, "mount": mount, "size": volumeGB}}}
	if command != nil {
		container["command"] = command
	}
	return base.Settings(app, c.Region, object{database: container})
}

func placeName(run string) string { return "guard-" + run }

// named is the setting for a backup name.
func named(place string) map[string]string { return map[string]string{"BACKUP_NAME": place} }

// Plan returns the dry run as text. It starts nothing, and writes nothing.
func Plan(c Config) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	d := dry(c, 2)
	source, guard := d.source, d.guard
	text, err := c.settings(guard.Book.App.Name, source.Book.Zone.Region.S3Host(), source.Book.Zone.Name, named(placeName("RUN1")), idle)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Dry run. Nothing starts, and nothing is saved. RUN1 and RUN2 are random texts.\n\nOwned by the run:\n")
	fmt.Fprintf(&b, "- zone %s in %s\n- app  %s (source, stops before the next app exists)\n- app  %s (guard, new volume)\n\nCases in the guard app:\n",
		source.Book.Zone.Name, source.Book.Zone.Region, source.Book.App.Name, guard.Book.App.Name)
	for _, x := range cases("RUN1") {
		fmt.Fprintf(&b, "- %s: %s\n", x.name, x.expect)
	}
	fmt.Fprintf(&b, "\nLimits: %d minutes, then the cleanup. %.2f USD for this run.\n\nbunny.jsonc of the guard app. The source has no command:\n%s\n\nNot proven by a pass:\n- %s\n",
		c.Minutes, c.Allowance, text, strings.Join(NotProven, "\n- "))
	return b.String(), nil
}
