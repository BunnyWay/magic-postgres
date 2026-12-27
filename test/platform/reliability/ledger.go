// Package reliability runs small, isolated reliability tests on Magic Containers.
// Each run creates one private app of its own, for S3 one zone, for the soak one receiver
// of the webhook, and for no-volume and wrong-folder one app without a volume for the
// database, and removes them again.
// README.md has the commands, and what a result does not prove.
package reliability

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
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

// Config is what the operator selects. It has no field for a secret.
type Config struct {
	Track    Track  `json:"track"`
	Profile  string `json:"profile"`
	Image    string `json:"image"`
	Registry string `json:"registry"`
	// PublicRegistry is the ID of Docker Hub in the account. Moves and Events need it for official images.
	PublicRegistry string `json:"public_registry,omitzero"`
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
}

const (
	region       = "DE"
	tier         = "ssd"
	s3Host       = "de-s3.storage.bunnycdn.com"
	database     = "db"
	client       = "app"
	receiver     = "hook"
	volumeName   = "postgres-data"
	otherName    = "other-data" // The volume of the track wrong-folder, at otherFolder.
	otherFolder  = "/data"
	volumeGB     = 1
	soakGB       = 10
	maxMinutes   = 60
	maxLoad      = 24 * 60
	maxSoak      = maxLoad + 4*60
	maxAllowance = 5
	// maxOpen is for one root folder. Four runs are permitted, and the large
	// restore is the fourth one.
	maxOpen = 3
)

// Check refuses a configuration that is not complete.
func (c Config) Check() error {
	switch {
	case !slices.Contains(Tracks, c.Track):
		return platform.Plain(fmt.Sprintf("the track must be one of %v", Tracks))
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
	t := platform.Target{Profile: c.Profile, App: r.ID, Name: r.Name, Region: region, Pod: r.Pod,
		Containers: []platform.TargetContainer{{Name: database, Image: c.Image, Registry: c.Registry}},
		Volume:     platform.TargetVolume{ID: r.Volume, Name: volumeName, GB: c.volumeGB()}}
	if c.Track == Sidecar {
		t.Containers = append(t.Containers, platform.TargetContainer{Name: client, Image: c.Image, Registry: c.Registry})
	}
	if c.Track == Events {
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

// State is how far a resource is.
type State string

const (
	Planned  State = "planned"  // No command to create it started.
	Creating State = "creating" // It can exist, also after an error.
	Owned    State = "owned"    // Its ID is known.
	Gone     State = "gone"     // Several looks proved that it does not exist.
)

// Resource is something that only this run creates.
type Resource struct {
	Kind   platform.Kind `json:"kind"`
	Name   string        `json:"name"`
	State  State         `json:"state"`
	ID     string        `json:"id,omitempty"`
	Volume string        `json:"volume,omitempty"`
	// Other is the ID of the volume with the name otherName.
	Other string    `json:"other_volume,omitempty"`
	Pod   string    `json:"pod,omitempty"`
	Began time.Time `json:"began,omitzero"`
}

// Ledger is on the disk before each creation, so a new process can clean up.
type Ledger struct {
	Run    string    `json:"run"`
	Class  string    `json:"class"`
	Config Config    `json:"config"`
	Began  time.Time `json:"began"`
	App    *Resource `json:"app"`
	Zone   *Resource `json:"zone,omitempty"`
	// Hook is the app that receives the webhook. Only it has a public address.
	Hook *Resource `json:"hook,omitempty"`
	// Bare is the app without a volume for the database.
	Bare *Resource `json:"bare,omitempty"`
	// StartAsked is the time of the second deployment. It must start the same app.
	// If it creates a different one, that app has the same name, and goes to Extra.
	StartAsked time.Time   `json:"start_asked,omitzero"`
	Started    bool        `json:"started,omitempty"`
	Extra      []*Resource `json:"extra,omitempty"`
	// Closed is true after the proof that nothing is left.
	Closed bool `json:"closed"`
}

const (
	ledgerFile = "ledger.json"
	// emptyDir is where most commands run, so the CLI finds no settings.
	emptyDir    = "empty"
	evidenceDir = "evidence"
	// privateDir has all files with secrets. The cleanup deletes it first.
	privateDir = "private"
	appDir     = privateDir + "/app"
	hookDir    = privateDir + "/hook"
	bareDir    = privateDir + "/bare"
	keyDir     = privateDir + "/key"
)

func newLedger(c Config, run, class string) *Ledger {
	l := &Ledger{Run: run, Class: class, Config: c, Began: time.Now().UTC(),
		App: &Resource{Kind: platform.App, Name: "mpg-rel-" + run + "-" + string(c.Track), State: Planned}}
	if c.backups() {
		l.Zone = &Resource{Kind: platform.Zone, Name: "mpg-rel-" + run + "-s3", State: Planned}
	}
	if c.hook() {
		l.Hook = &Resource{Kind: platform.App, Name: "mpg-rel-" + run + "-hook", State: Planned}
	}
	if c.Track == NoVolume || c.Track == WrongFolder {
		l.Bare = &Resource{Kind: platform.App, Name: "mpg-rel-" + run + "-bare", State: Planned}
	}
	return l
}

// ours tells if the database has the image of the test, and not yet the official one.
func (l *Ledger) ours() bool { return l.Config.Track != Moves || !l.StartAsked.IsZero() }

func (l *Ledger) target(r Resource) platform.Target { return l.Config.target(r, l.ours()) }

// volumes has the planned volumes of an app, with their IDs. An ID is empty before the first look.
func (l *Ledger) volumes(r *Resource) map[string]string {
	planned := map[string]string{}
	if r != l.Hook && r != l.Bare {
		planned[volumeName] = r.Volume
	}
	if l.Config.Track == WrongFolder {
		planned[otherName] = r.Other
	}
	return planned
}

// all returns the resources in the order of the cleanup.
func (l *Ledger) all() []*Resource {
	list := append([]*Resource{l.App}, l.Extra...)
	if l.Hook != nil {
		list = append(list, l.Hook)
	}
	if l.Bare != nil {
		list = append(list, l.Bare)
	}
	if l.Zone != nil {
		list = append(list, l.Zone)
	}
	return list
}

func (l *Ledger) save(dir string) error {
	text, err := json.Marshal(l, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	return writeSynced(filepath.Join(dir, ledgerFile), text)
}

// writeSynced replaces a file, so that a crash leaves the old or the new one.
func writeSynced(path string, text []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".new-") // It has the mode 600.
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(text, '\n'))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	folder, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(folder.Sync(), folder.Close())
}

var (
	runName  = regexp.MustCompile(`^[0-9a-f]{8}\z`)
	identity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}\z`)
	number   = regexp.MustCompile(`^[0-9]{1,18}\z`)
)

// usableID tells if an ID can be in a command. With a number, the CLI reads the
// exact zone. With each other text, it looks for a name.
func (r *Resource) usableID(id string) bool {
	return identity.MatchString(id) && (r.Kind != platform.Zone || number.MatchString(id))
}

func loadLedger(dir string) (*Ledger, error) {
	damaged := platform.Plain("the ledger is missing or damaged: " + filepath.Base(dir))
	text, err := os.ReadFile(filepath.Join(dir, ledgerFile))
	if err != nil {
		return nil, damaged
	}
	var l Ledger
	if json.Unmarshal(text, &l, json.RejectUnknownMembers(true)) != nil || !runName.MatchString(l.Run) || l.App == nil || l.Config.Check() != nil {
		return nil, damaged
	}
	// The names come only from the run, so a changed file selects no other resource.
	want := newLedger(l.Config, l.Run, l.Class)
	if (want.Zone == nil) != (l.Zone == nil) || (want.Hook == nil) != (l.Hook == nil) || (want.Bare == nil) != (l.Bare == nil) || len(l.Extra) > 0 && l.StartAsked.IsZero() {
		return nil, damaged
	}
	for _, r := range l.all() {
		if r == nil {
			return nil, damaged
		}
		name := want.App.Name
		switch r {
		case l.Zone:
			name = want.Zone.Name
		case l.Hook:
			name = want.Hook.Name
		case l.Bare:
			name = want.Bare.Name
		}
		known := slices.Contains([]State{Planned, Creating, Owned, Gone}, r.State)
		if !known || r.Name != name || (r.Kind == platform.Zone) != (r == l.Zone) || r.ID != "" && !r.usableID(r.ID) ||
			r.State == Owned && r.ID == "" || (r.State == Planned || r.State == Creating) && r.ID != "" ||
			r.Volume != "" && !identity.MatchString(r.Volume) || r.Other != "" && !identity.MatchString(r.Other) || r.Pod != "" && !identity.MatchString(r.Pod) {
			return nil, damaged
		}
	}
	return &l, nil
}

func lock(path, busy string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, platform.Plain("a folder is not usable")
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, platform.Plain(busy)
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN) // A child between fork and exec has the file too.
		f.Close()
	}, nil
}

// reserve makes the folder of a new run in root. It permits only some open runs in root.
func reserve(root string, c Config, class string) (dir string, l *Ledger, err error) {
	if err := safeRoot(root, class); err != nil {
		return "", nil, err
	}
	unlock, err := lock(filepath.Join(root, "lock"), "a different run starts now. Try again")
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil, platform.Plain("the root folder is not readable")
	}
	open := 0
	for _, e := range entries {
		if e.Name() == "lock" || !e.IsDir() && !runName.MatchString(e.Name()) {
			continue
		}
		old, err := loadLedger(filepath.Join(root, e.Name()))
		if err != nil {
			return "", nil, err // An unknown run can be open.
		}
		if !old.Closed {
			open++
		}
	}
	if open >= maxOpen {
		return "", nil, platform.Plain(fmt.Sprintf("%d runs are open in this folder. End one, or use cleanup", open))
	}
	l = newLedger(c, randomHex(4), class)
	dir = filepath.Join(root, l.Run)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", nil, err
	}
	for _, name := range []string{emptyDir, evidenceDir, privateDir} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			return "", nil, err
		}
	}
	return dir, l, l.save(dir)
}

// safeRoot refuses a folder in a repository, and one below settings of the CLI. The
// CLI looks there too, and could change a foreign app. The stand-in does not look.
func safeRoot(root, class string) error {
	info, err := os.Lstat(root)
	if !filepath.IsAbs(root) || err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return platform.Plain("the root folder needs an absolute path, must exist, and needs the mode 700")
	}
	for up := filepath.Clean(root); ; up = filepath.Dir(up) {
		for _, name := range []string{".git", ".env", ".bunny", "bunny.jsonc"} {
			if _, err := os.Lstat(filepath.Join(up, name)); !os.IsNotExist(err) && class == ClassPlatform {
				return platform.Plain("the root folder, or one above it, has " + name)
			}
		}
		if up == filepath.Dir(up) {
			return nil
		}
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

type object = map[string]any

// File returns bunny.jsonc. The name comes first, so that a check of the file can read
// it there.
func File(name string, containers object) ([]byte, error) {
	type app struct {
		Name       string   `json:"name"`
		Regions    []string `json:"regions"`
		Scaling    object   `json:"scaling"`
		Containers object   `json:"containers"`
	}
	return json.Marshal(object{"version": "2026-05-11", "app": app{name, []string{region}, object{"min": 1, "max": 1}, containers}},
		jsontext.WithIndent("  "), json.Deterministic(true))
}

// settings returns bunny.jsonc of the database. A secret is only the name of a line in
// .env. The list of the endpoints is always empty.
func (l *Ledger) settings(endpoint string) ([]byte, []string, error) {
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
	want := l.target(Resource{}).Containers
	containers := object{database: object{"image": want[0].Image, "registry": want[0].Registry, "env": env, "endpoints": []string{},
		"volumes": []object{{"name": volumeName, "mount": "/var/lib/postgresql", "size": c.volumeGB()}}}}
	switch c.Track {
	case Events:
		env["BACKUP_INTERVAL"] = "5s"
		containers[database].(object)["command"] = eventsCommand(endpoint)
		containers[alpine19] = object{"image": want[1].Image, "registry": want[1].Registry, "endpoints": []string{},
			"env": map[string]string{"POSTGRES_PASSWORD": "SECRET_OWN_PASSWORD", "PGPORT": alpinePort}}
		secrets = append(secrets, "SECRET_OWN_PASSWORD")
	case Moves:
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
	if c.Track == Sidecar {
		// The same image stands in for the app of a customer, because its digest is
		// proven. Its own database has a different port, and no volume.
		containers[client] = object{"image": c.Image, "registry": c.Registry, "endpoints": []string{}, "env": map[string]string{
			"POSTGRES_PASSWORD": "SECRET_OWN_PASSWORD", "BACKUPS": "off", "POSTGRES_CONFIG": "port = 5433",
			"CLIENT_PASSWORD": "SECRET_POSTGRES_PASSWORD"}}
		secrets = append(secrets, "SECRET_OWN_PASSWORD")
	}
	text, err := File(l.App.Name, containers)
	return text, secrets, err
}

// Plan returns the dry run as text. It starts nothing, and writes nothing.
func Plan(c Config) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	l := newLedger(c, "RUN", ClassPlatform)
	text, _, err := l.settings(s3Host)
	if err != nil {
		return "", err
	}
	if l.Hook != nil {
		hook, _, err := l.hookSettings()
		if err != nil {
			return "", err
		}
		text = append(append(text, "\n\nbunny.jsonc of the receiver:\n"...), hook...)
	}
	if l.Bare != nil {
		bare, _, err := l.bareSettings()
		if err != nil {
			return "", err
		}
		text = append(append(text, "\n\nbunny.jsonc of the app without a volume for the database:\n"...), bare...)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Dry run. Nothing starts, and nothing is saved. RUN is a random text.\n\nOwned by the run:\n")
	for _, r := range l.all() {
		fmt.Fprintf(&b, "- %s %s\n", r.Kind, r.Name)
	}
	fmt.Fprintf(&b, "\nLimits: %d minutes, then the cleanup. %.2f USD for this run.\n\nbunny.jsonc:\n%s\n\nNot proven by a pass:\n- %s\n",
		c.Minutes, c.Allowance, text, strings.Join(notProven(c.Track), "\n- "))
	return b.String(), nil
}
