// Package reliability runs small, isolated reliability tests on Magic Containers.
// Each run creates one private app of its own, for S3 one zone, for the soak one receiver
// of the webhook, and for no-volume and wrong-folder one app without a volume for the
// database, and removes them again.
// README.md has the commands, and what a result does not prove.
package reliability

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// Track is one test.
type Track string

const (
	Persistence Track = "persistence"
	S3Outage    Track = "s3-outage"
	Sidecar     Track = "sidecar"
	Soak        Track = "soak"
	NoVolume    Track = "no-volume"
	// WrongFolder has a volume outside the database folder.
	WrongFolder Track = "wrong-folder"
	// Events causes the events of the webhook, and uses all extensions.
	Events Track = "events"
	// Moves brings data into the image, and out of it.
	Moves Track = "moves"
)

// Tracks has all tests.
var Tracks = []Track{Persistence, S3Outage, Sidecar, Soak, NoVolume, WrongFolder, Events, Moves}

// Case changes one fact of a track. Without it, the track has its normal form.
type Case string

const (
	// PublicPort opens port 5432 of Sidecar.
	PublicPort Case = "public-port"
	// WithDatabase and WithFiles fill the volume of WrongFolder before the image starts.
	WithDatabase Case = "database"
	WithFiles    Case = "files"
	// The other cases replace the parts of Events by one deletion of old backups. deletions has what each one expects.
	AfterRestore      Case = "after-restore"
	AfterInterruption Case = "after-interruption"
	LostFile          Case = "lost-file"
)

var cases = map[Case]Track{PublicPort: Sidecar, WithDatabase: WrongFolder, WithFiles: WrongFolder,
	AfterRestore: Events, AfterInterruption: Events, LostFile: Events}

// Config is what the operator selects. It has no field for a secret.
type Config struct {
	Track Track `json:"track"`
	// Case is not in the ledger: other tools read its form, and the cleanup does not need it. The
	// summary has it.
	Case     Case   `json:"-"`
	Profile  string `json:"profile"`
	Image    string `json:"image"`
	Registry string `json:"registry"`
	// PublicRegistry is the ID of Docker Hub in the account. Moves and Events need it for official images.
	PublicRegistry string `json:"public_registry,omitzero"`
	// Region has all apps of the run.
	Region base.Place `json:"region,omitzero"`
	// Minutes limits the test. The cleanup has its own time.
	Minutes int `json:"minutes"`
	// Load is how many minutes the soak writes. It is a part of Minutes, and zero for
	// all other tracks.
	Load int `json:"load_minutes,omitzero"`
	// Allowance is a careful guess for this run, and never a measured cost.
	Allowance float64 `json:"allowance_usd"`
	// Outside is only in older ledgers and results. Without it, one closed run stops all new
	// runs in its folder. Nothing reads the value.
	Outside *float64 `json:"outside_usd,omitzero"`

	// past is the name of the backups from past days, and lost is their file that LostFile deletes. The
	// run knows them only after it made the backups.
	past, lost string
}

const (
	database     = "db"
	client       = "app"
	receiver     = "hook"
	port         = 5432
	anycast      = "anycast"
	volumeName   = "postgres-data"
	otherName    = "other-data" // The volume of the track wrong-folder, at otherFolder.
	otherFolder  = "/data"
	volumeGB     = 1
	soakGB       = 10
	maxMinutes   = 60
	maxLoad      = 24 * 60
	maxSoak      = maxLoad + 4*60
	maxAllowance = 5
)

// Check refuses a configuration that is not complete.
func (c Config) Check() error {
	switch {
	case !slices.Contains(Tracks, c.Track):
		return platform.Plain(fmt.Sprintf("the track must be one of %v", Tracks))
	case c.Case != "" && cases[c.Case] != c.Track:
		return platform.Plain("the case public-port is only for the track sidecar, the cases database and files are only for wrong-folder, and the cases after-restore, after-interruption, and lost-file are only for events")
	case c.Track == Soak && (c.Load < 1 || c.Load > maxLoad || c.Minutes <= c.Load || c.Minutes > maxSoak):
		return platform.Plain(fmt.Sprintf("the soak needs 1 to %d minutes of load, and a longer limit for the test, up to %d minutes", maxLoad, maxSoak))
	case c.Track != Soak && c.Load != 0:
		return platform.Plain("only the soak has minutes of load")
	case c.Track != Soak && (c.Minutes < 1 || c.Minutes > maxMinutes):
		return platform.Plain(fmt.Sprintf("the test needs a limit from 1 to %d minutes", maxMinutes))
	case c.official() != number.MatchString(c.PublicRegistry) || !c.official() && c.PublicRegistry != "":
		return platform.Plain("the tracks events and moves need the ID of the public registry, and no other one can have it")
	case !(c.Allowance > 0 && c.Allowance <= maxAllowance):
		return platform.Plain(fmt.Sprintf("the allowance must be above 0, and %d USD at most", maxAllowance))
	}
	if err := c.Region.Check(); err != nil {
		return err
	}
	return c.target(Resource{ID: "check", Name: "check"}, true).Check()
}

func (c Config) volumeGB() int {
	if c.Track == Soak {
		return soakGB
	}
	return volumeGB
}

func (c Config) backups() bool { return c.Track == S3Outage || c.hook() }

// official tells if the run has containers with official images.
func (c Config) official() bool { return c.Track == Moves || c.Track == Events }

// hook tells if the run has a receiver of the webhook.
func (c Config) hook() bool { return c.Track == Soak || c.Track == Events }

// target is the wanted app. ours is only false for Moves before its change of the image.
func (c Config) target(r Resource, ours bool) platform.Target {
	t := platform.Target{Profile: c.Profile, App: r.ID, Name: r.Name, Region: c.Region.Code(), Pod: r.Pod,
		Containers: []platform.TargetContainer{{Name: database, Image: c.Image, Registry: c.Registry}},
		Volume:     platform.TargetVolume{ID: r.Volume, Name: volumeName, GB: c.volumeGB()}}
	if c.Track == Sidecar {
		t.Containers = append(t.Containers, platform.TargetContainer{Name: client, Image: c.Image, Registry: c.Registry})
	}
	if c.Track == Events && !c.deletes() {
		t.Containers = append(t.Containers, platform.TargetContainer{Name: alpine19, Image: alpine, Registry: c.PublicRegistry})
	}
	if c.Track == Moves {
		if !ours {
			t.Containers[0] = platform.TargetContainer{Name: database, Image: official19, Registry: c.PublicRegistry}
			t.Foreign = true
		}
		t.Containers = append(t.Containers, platform.TargetContainer{Name: old18, Image: official18, Registry: c.PublicRegistry},
			platform.TargetContainer{Name: other19, Image: official19, Registry: c.PublicRegistry})
	}
	return t
}

// The record, the resources, and the cleanup are in the package base.
type (
	Resource = base.Resource
	Ledger   = base.Ledger[Config]
	Step     = base.Step
	fatal    = base.Fatal
)

const (
	ClassPlatform = base.ClassPlatform

	Planned  = base.Planned
	Creating = base.Creating
	Owned    = base.Owned

	ledgerFile  = base.LedgerFile
	emptyDir    = base.EmptyDir
	evidenceDir = base.EvidenceDir
	privateDir  = base.PrivateDir
	appDir      = base.AppDir
	hookDir     = privateDir + "/hook"
	bareDir     = privateDir + "/bare"
	keyDir      = base.KeyDir
)

// File returns bunny.jsonc.
var File = base.Settings

var (
	stop       = base.Stop
	newLedger  = base.NewLedger[Config]
	loadLedger = base.Load[Config]
	reserve    = base.Reserve[Config]
)

// number is the ID of a registry.
var number = regexp.MustCompile(`^[0-9]{1,18}\z`)

// Account is the profile of the CLI.
func (c Config) Account() string { return c.Profile }

// Parts has the resources of a track.
func (c Config) Parts() base.Parts {
	p := base.Parts{Region: c.Region, App: string(c.Track), Zone: c.backups(), Hook: c.hook(), Bare: c.Track == NoVolume || c.Track == WrongFolder, Volume: volumeName}
	if c.Track == WrongFolder {
		p.Other = otherName
	}
	return p
}

// target is the wanted app of a ledger. Moves starts with the official image.
func target(l *Ledger, r Resource) platform.Target {
	return l.Config.target(r, l.Config.Track != Moves || !l.StartAsked.IsZero())
}

type object = map[string]any

// settings returns bunny.jsonc of the database. A secret is only the name of a line in
// .env. Only the case PublicPort has an endpoint.
func settings(l *Ledger, endpoint string) ([]byte, []string, error) {
	c := l.Config
	env := map[string]string{"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD", "BACKUPS": "off"}
	secrets := []string{"SECRET_POSTGRES_PASSWORD"}
	if c.backups() {
		env["BACKUPS"], env["BACKUP_NAME"], env["BACKUP_PASSPHRASE"] = "on", "reliability-"+l.Run, "SECRET_BACKUP_PASSPHRASE"
		env["S3_ENDPOINT"], env["S3_BUCKET"], env["S3_SECRET_KEY"] = endpoint, l.Zone.Name, "SECRET_S3_SECRET_KEY"
		secrets = append(secrets, "SECRET_BACKUP_PASSPHRASE", "SECRET_S3_SECRET_KEY")
	}
	if c.hook() {
		env["WEBHOOK_URL"] = "SECRET_WEBHOOK_URL"
		secrets = append(secrets, "SECRET_WEBHOOK_URL")
	}
	want := target(l, Resource{}).Containers
	containers := object{database: object{"image": want[0].Image, "registry": want[0].Registry, "env": env, "endpoints": []string{},
		"volumes": []object{{"name": volumeName, "mount": "/var/lib/postgresql", "size": c.volumeGB()}}}}
	switch {
	case c.deletes():
		// The backups have no passphrase, and all settings of the image are the normal ones.
		delete(env, "BACKUP_PASSPHRASE")
		secrets = slices.DeleteFunc(secrets, func(name string) bool { return name == "SECRET_BACKUP_PASSPHRASE" })
		env["BACKUP_NAME"] = cmp.Or(c.past, "retention-ID") // A dry run has no backups.
		file := ""
		if c.Case == LostFile {
			file = cmp.Or(c.lost, "FILE")
		}
		containers[database].(object)["command"] = deletionCommand(file)
	case c.Track == Events:
		env["BACKUP_INTERVAL"] = "5s"
		containers[database].(object)["command"] = eventsCommand(endpoint)
		containers[alpine19] = object{"image": want[1].Image, "registry": want[1].Registry, "endpoints": []string{},
			"env": map[string]string{"POSTGRES_PASSWORD": "SECRET_OWN_PASSWORD", "PGPORT": alpinePort}}
		secrets = append(secrets, "SECRET_OWN_PASSWORD")
	case c.Track == Moves:
		env["POSTGRES_CONFIG"] = "work_mem = '9MB'"
		for i, x := range want[1:] {
			containers[x.Name] = object{"image": x.Image, "registry": x.Registry, "endpoints": []string{},
				"env": map[string]string{"POSTGRES_PASSWORD": "SECRET_OWN_PASSWORD", "PGPORT": normalPorts[i]}}
		}
		secrets = append(secrets, "SECRET_OWN_PASSWORD")
	}
	if c.Track == WrongFolder {
		db := containers[database].(object)
		db["volumes"] = append(db["volumes"].([]object), otherVolume)
	}
	if c.Case == PublicPort {
		containers[database].(object)["endpoints"] = []object{{"type": anycast, "name": "outside", "ssl": false, "ports": []object{{"public": port, "container": port}}}}
	}
	if c.Track == Sidecar {
		// The same image stands in for the app of a customer, because its digest is
		// proven. Its own database has a different port, and no volume.
		containers[client] = object{"image": c.Image, "registry": c.Registry, "endpoints": []string{}, "env": map[string]string{
			"POSTGRES_PASSWORD": "SECRET_OWN_PASSWORD", "BACKUPS": "off", "POSTGRES_CONFIG": "port = 5433",
			"CLIENT_PASSWORD": "SECRET_POSTGRES_PASSWORD"}}
		secrets = append(secrets, "SECRET_OWN_PASSWORD")
	}
	text, err := File(l.App.Name, c.Region, containers)
	return text, secrets, err
}

// Plan returns the dry run as text. It starts nothing, and writes nothing.
func Plan(c Config) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	zone, err := c.Region.New()
	if err != nil {
		return "", err
	}
	l := newLedger(c, "RUN", ClassPlatform)
	text, _, err := settings(l, zone.S3Host())
	if err != nil {
		return "", err
	}
	if l.Hook != nil {
		hook, _, err := hookSettings(l)
		if err != nil {
			return "", err
		}
		text = append(append(text, "\n\nbunny.jsonc of the receiver:\n"...), hook...)
	}
	if l.Bare != nil {
		bare, _, err := bareSettings(l)
		if err != nil {
			return "", err
		}
		text = append(append(text, "\n\nbunny.jsonc of the app without a volume for the database:\n"...), bare...)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Dry run. Nothing starts, and nothing is saved. RUN is a random text.\n\nOwned by the run:\n")
	for _, r := range l.All() {
		place := c.Region
		if r.Kind == platform.Zone {
			place = r.Region
		}
		fmt.Fprintf(&b, "- %s %s in %s\n", r.Kind, r.Name, place)
	}
	fmt.Fprintf(&b, "\nLimits: %d minutes, then the cleanup. %.2f USD for this run.\n\nbunny.jsonc:\n%s\n\nNot proven by a pass:\n- %s\n",
		c.Minutes, c.Allowance, text, strings.Join(notProven(c), "\n- "))
	return b.String(), nil
}
