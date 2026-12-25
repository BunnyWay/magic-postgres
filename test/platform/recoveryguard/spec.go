// Package recoveryguard proves on Magic Containers that the image refuses to start on
// a fresh volume if its place in S3 has a backup and nobody approved a recovery, and
// that it restores the volume after an approval. README.md and NATIVE.md have the
// commands, and what a result does not prove.
package recoveryguard

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

// Config is what the operator selects. It has no field for a secret.
type Config struct {
	Profile, Image, Registry string
	// Minutes limits the test. The cleanup has its own time.
	Minutes int
	// Allowance is a careful guess for this run, and never a measured cost.
	Allowance float64
	// Outside is the sum for all runs that are not in the same root folder.
	Outside *float64
}

const (
	region     = "DE"
	tier       = "ssd"
	s3Host     = "de-s3.storage.bunnycdn.com"
	database   = "db"
	volumeName = "postgres-data"
	volumeGB   = 1
	maxMinutes = 45
	// maxOpen is how many open runs reliability permits in one folder. Each app of this
	// package is one of them.
	maxOpen = 3

	ledgerFile = "ledger.json"
	emptyDir   = "empty"
	privateDir = "private"
	appDir     = privateDir + "/app"
	keyDir     = privateDir + "/key"
	// ResultFile is the result, in the folder of the source.
	ResultFile = "evidence/recoveryguard.json"
)

// idle keeps the container of the guard app alive without a start of the image. It is
// only a setting of the app: the image stays the same. It ends without a person.
var idle = []string{"tini", "--", "sleep", "3600"}

// NotProven is in each plan and each result.
var NotProven = []string{
	"The refusal in the own start of the platform. The run starts the unchanged program with the settings of the app, but through apps exec.",
	"A restore, with or without an approval.",
	"Automatic takeover and fencing. The stopped source is only a condition of this run.",
	"A volume that became empty, or that a person attached again. The volume of the guard app is new.",
	"A real outage of Bunny Storage. The run closes the name of S3 only in its own container.",
}

// parts splits the run into one ledger of the package reliability for each app, because
// one ledger has only one app. So its proven cleanup works for all. The first one is the
// source, and has the zone.
func (c Config) parts(apps int) []reliability.Config {
	list := make([]reliability.Config, apps)
	for i := range list {
		list[i] = reliability.Config{Track: reliability.Persistence, Profile: c.Profile, Image: c.Image, Registry: c.Registry,
			Minutes: c.Minutes, Allowance: c.Allowance / float64(apps), Outside: c.Outside}
	}
	list[0].Track = reliability.S3Outage
	return list
}

// Check refuses a configuration that is not complete.
func (c Config) Check() error {
	if c.Minutes > maxMinutes {
		return platform.Plain(fmt.Sprintf("the test can have %d minutes at most", maxMinutes))
	}
	return c.parts(1)[0].Check()
}

func (c Config) target(r reliability.Resource) platform.Target {
	return platform.Target{Profile: c.Profile, App: r.ID, Name: r.Name, Region: region, Pod: r.Pod,
		Containers: []platform.TargetContainer{{Name: database, Image: c.Image, Registry: c.Registry}},
		Volume:     platform.TargetVolume{ID: r.Volume, Name: volumeName, GB: volumeGB}}
}

// unit is one app with its folder and its ledger. The source also has the zone.
type unit struct {
	dir  string
	book *reliability.Ledger
	// env has the settings of the app that the other apps do not have. Nil is the backup
	// name of the run, and no approval.
	env map[string]string
	// stopped is the proof that no instance runs. approval is from the log of this app.
	stopped  bool
	approval string
}

func (u *unit) save() error { return save(filepath.Join(u.dir, ledgerFile), u.book) }

// newUnit uses the exact names of the package reliability: its cleanup accepts no others.
func newUnit(root, run, class string, c reliability.Config) *unit {
	l := &reliability.Ledger{Run: run, Class: class, Config: c, Began: time.Now().UTC(),
		App: &reliability.Resource{Kind: platform.App, Name: "mpg-rel-" + run + "-" + string(c.Track), State: reliability.Planned}}
	if c.Track == reliability.S3Outage {
		l.Zone = &reliability.Resource{Kind: platform.Zone, Name: "mpg-rel-" + run + "-s3", State: reliability.Planned}
	}
	return &unit{dir: filepath.Join(root, run), book: l}
}

var runName = regexp.MustCompile(`^[0-9a-f]{8}\z`)

func loadLedger(dir string) (*reliability.Ledger, error) {
	var l reliability.Ledger
	text, err := os.ReadFile(filepath.Join(dir, ledgerFile))
	if err != nil || json.Unmarshal(text, &l, json.RejectUnknownMembers(true)) != nil || l.App == nil || !(l.Config.Allowance > 0) {
		return nil, platform.Plain("the ledger is missing or damaged: " + filepath.Base(dir))
	}
	return &l, nil
}

// ledgers returns the ledgers of all runs in root, with their folders.
func ledgers(root string) (map[string]*reliability.Ledger, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, platform.Plain("the root folder is not readable")
	}
	list := map[string]*reliability.Ledger{}
	for _, e := range entries {
		if e.Name() == "lock" || Groups[e.Name()] > 0 || !e.IsDir() && !runName.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if list[dir], err = loadLedger(dir); err != nil {
			return nil, err // An unknown run has an unknown cost.
		}
	}
	return list, nil
}

// spent is the sum of the allowances of all runs in the folders, also of closed ones.
func spent(dirs ...string) (sum float64, err error) {
	for _, dir := range dirs {
		old, err := ledgers(dir)
		if err != nil {
			return 0, err
		}
		for _, l := range old {
			sum += l.Config.Allowance
		}
	}
	return sum, nil
}

// reserve makes the folders of all apps before anything exists on the platform. The
// allowances of all runs in root count, also of closed ones.
func (d *Driver) reserve(root string, c Config, apps int) error {
	if err := safeRoot(root, d.Class); err != nil {
		return err
	}
	unlock, err := lock(filepath.Join(root, "lock"))
	if err != nil {
		return err
	}
	defer unlock()
	old, err := ledgers(root)
	if err != nil {
		return err
	}
	sum, err := spent(append(groupDirs(root), root)...)
	if err != nil {
		return err
	}
	sum += *c.Outside + c.Allowance
	open := 0
	for _, l := range old {
		if !l.Closed {
			open++
		}
	}
	if sum > platform.TotalLimit {
		return platform.Plain(fmt.Sprintf("all runs together would cost %.2f USD, and the limit is %d USD", sum, platform.TotalLimit))
	}
	if open+apps > maxOpen {
		return platform.Plain(fmt.Sprintf("%d runs are open in this folder, and this run needs %d of %d places", open, apps, maxOpen))
	}
	d.config, d.units = c, nil
	for _, part := range c.parts(apps) {
		u := newUnit(root, randomHex(4), d.Class, part)
		if err := os.Mkdir(u.dir, 0o700); err != nil {
			return err
		}
		for _, name := range []string{emptyDir, "evidence", privateDir} {
			if err := os.Mkdir(filepath.Join(u.dir, name), 0o700); err != nil {
				return err
			}
		}
		if err := u.save(); err != nil {
			return err
		}
		d.units = append(d.units, u)
	}
	d.source, d.guard = d.units[0], d.units[1]
	return nil
}

// safeRoot refuses a folder in a repository, and one below settings of the CLI: the
// CLI looks there too, and could change a foreign app.
func safeRoot(root, class string) error {
	info, err := os.Lstat(root)
	if !filepath.IsAbs(root) || err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return platform.Plain("the root folder needs an absolute path, must exist, and needs the mode 700")
	}
	for up := filepath.Clean(root); class == reliability.ClassPlatform; up = filepath.Dir(up) {
		for _, name := range []string{".git", ".env", ".bunny", "bunny.jsonc"} {
			if _, err := os.Lstat(filepath.Join(up, name)); !os.IsNotExist(err) {
				return platform.Plain("the root folder, or one above it, has " + name)
			}
		}
		if up == filepath.Dir(up) {
			break
		}
	}
	return nil
}

func lock(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, platform.Plain("a folder is not usable")
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, platform.Plain("a different process uses this folder. Try again")
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// save replaces a file, so that a crash leaves the old or the new one.
func save(path string, v any) error {
	text, err := json.Marshal(v, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return err
	}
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

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// secretNames are the lines in .env. bunny.jsonc has only these names.
var secretNames = []string{"SECRET_POSTGRES_PASSWORD", "SECRET_BACKUP_PASSPHRASE", "SECRET_S3_SECRET_KEY"}

// settings returns bunny.jsonc. more has the settings that are not the same in all apps.
// Only the guard app has a command. The name of the app comes first, because the guard
// of the test host reads it there.
func (c Config) settings(app, endpoint, zone string, more map[string]string, guard bool) ([]byte, error) {
	type object = map[string]any
	env := map[string]string{"POSTGRES_PASSWORD": secretNames[0], "BACKUPS": "on", "BACKUP_PASSPHRASE": secretNames[1],
		"S3_ENDPOINT": endpoint, "S3_BUCKET": zone, "S3_SECRET_KEY": secretNames[2]}
	maps.Copy(env, more)
	container := object{"image": c.Image, "registry": c.Registry, "endpoints": []string{}, "env": env,
		"volumes": []object{{"name": volumeName, "mount": mount, "size": volumeGB}}}
	if guard {
		container["command"] = idle
	}
	type body struct {
		Name       string   `json:"name"`
		Regions    []string `json:"regions"`
		Scaling    object   `json:"scaling"`
		Containers object   `json:"containers"`
	}
	return json.Marshal(object{"version": "2026-05-11", "app": body{app, []string{region}, object{"min": 1, "max": 1}, object{database: container}}},
		jsontext.WithIndent("  "), json.Deterministic(true))
}

func placeName(run string) string { return "guard-" + run }

// named is the setting for a backup name.
func named(place string) map[string]string { return map[string]string{"BACKUP_NAME": place} }

// Plan returns the dry run as text. It starts nothing, and writes nothing.
func Plan(c Config) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	part := c.parts(2)
	source, guard := newUnit("", "RUN1", "", part[0]), newUnit("", "RUN2", "", part[1])
	text, err := c.settings(guard.book.App.Name, s3Host, source.book.Zone.Name, named(placeName("RUN1")), true)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Dry run. Nothing starts, and nothing is saved. RUN1 and RUN2 are random texts.\n\nOwned by the run:\n")
	fmt.Fprintf(&b, "- zone %s\n- app  %s (source, stops before the next app exists)\n- app  %s (guard, new volume)\n\nCases in the guard app:\n",
		source.book.Zone.Name, source.book.App.Name, guard.book.App.Name)
	for _, x := range cases("RUN1") {
		fmt.Fprintf(&b, "- %s: %s\n", x.name, x.expect)
	}
	fmt.Fprintf(&b, "\nLimits: %d minutes, then the cleanup. %.2f USD for this run, and %.2f USD for the runs outside.\n\nbunny.jsonc of the guard app. The source has no command:\n%s\n\nNot proven by a pass:\n- %s\n",
		c.Minutes, c.Allowance, *c.Outside, text, strings.Join(NotProven, "\n- "))
	return b.String(), nil
}
