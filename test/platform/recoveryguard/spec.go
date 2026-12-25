// Package recoveryguard proves on Magic Containers that the image refuses to start on
// a fresh volume if its place in S3 has a backup and nobody approved a recovery. It
// restores nothing. README.md has the commands, and what a result does not prove.
package recoveryguard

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
	// Each run uses two of the three open runs that reliability permits in one folder.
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

// parts splits the run into two ledgers of the package reliability, because one ledger
// has only one app. So its proven cleanup works for both.
func (c Config) parts() (source, guard reliability.Config) {
	source = reliability.Config{Track: reliability.S3Outage, Profile: c.Profile, Image: c.Image, Registry: c.Registry,
		Minutes: c.Minutes, Allowance: c.Allowance / 2, Outside: c.Outside}
	guard = source
	guard.Track = reliability.Persistence
	return source, guard
}

// Check refuses a configuration that is not complete.
func (c Config) Check() error {
	if c.Minutes > maxMinutes {
		return platform.Plain(fmt.Sprintf("the test can have %d minutes at most", maxMinutes))
	}
	source, _ := c.parts()
	return source.Check()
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
}

func (u *unit) save() error { return save(filepath.Join(u.dir, ledgerFile), u.book) }

// newUnit uses the exact names of the package reliability: its cleanup accepts no others.
func newUnit(root, run, class string, c reliability.Config) *unit {
	l := &reliability.Ledger{Run: run, Class: class, Config: c, Began: time.Now().UTC(),
		App: &reliability.Resource{Kind: platform.App, Name: "mpg-rel-" + run + "-" + string(c.Track), State: reliability.Planned}}
	if c.Track == reliability.S3Outage {
		l.Zone = &reliability.Resource{Kind: platform.Zone, Name: "mpg-rel-" + run + "-s3", State: reliability.Planned}
	}
	return &unit{filepath.Join(root, run), l}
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

// reserve makes both folders before anything exists on the platform. The allowances of
// all runs in root count, also of closed ones.
func reserve(root string, c Config, class string) (source, guard *unit, err error) {
	if err := safeRoot(root, class); err != nil {
		return nil, nil, err
	}
	unlock, err := lock(filepath.Join(root, "lock"))
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, nil, platform.Plain("the root folder is not readable")
	}
	sum, open := *c.Outside+c.Allowance, 0
	for _, e := range entries {
		if e.Name() == "lock" || !e.IsDir() && !runName.MatchString(e.Name()) {
			continue
		}
		old, err := loadLedger(filepath.Join(root, e.Name()))
		if err != nil {
			return nil, nil, err // An unknown run has an unknown cost.
		}
		if sum += old.Config.Allowance; !old.Closed {
			open++
		}
	}
	if sum > platform.TotalLimit {
		return nil, nil, platform.Plain(fmt.Sprintf("all runs together would cost %.2f USD, and the limit is %d USD", sum, platform.TotalLimit))
	}
	if open+2 > maxOpen {
		return nil, nil, platform.Plain(fmt.Sprintf("%d runs are open in this folder, and this run needs two free places", open))
	}
	first, second := c.parts()
	source, guard = newUnit(root, randomHex(4), class, first), newUnit(root, randomHex(4), class, second)
	for _, u := range []*unit{source, guard} {
		if err := os.Mkdir(u.dir, 0o700); err != nil {
			return nil, nil, err
		}
		for _, name := range []string{emptyDir, "evidence", privateDir} {
			if err := os.Mkdir(filepath.Join(u.dir, name), 0o700); err != nil {
				return nil, nil, err
			}
		}
		if err := u.save(); err != nil {
			return nil, nil, err
		}
	}
	return source, guard, nil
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

// settings returns bunny.jsonc. Both apps have the same settings for the same place in
// S3. Only the guard app has a command, and nobody set an approval.
func (c Config) settings(app, endpoint, zone, place string, guard bool) ([]byte, error) {
	type object = map[string]any
	container := object{"image": c.Image, "registry": c.Registry, "endpoints": []string{},
		"env": map[string]string{
			"POSTGRES_PASSWORD": secretNames[0], "BACKUPS": "on", "BACKUP_NAME": place, "BACKUP_PASSPHRASE": secretNames[1],
			"S3_ENDPOINT": endpoint, "S3_BUCKET": zone, "S3_SECRET_KEY": secretNames[2]},
		"volumes": []object{{"name": volumeName, "mount": mount, "size": volumeGB}}}
	if guard {
		container["command"] = idle
	}
	return json.Marshal(object{"version": "2026-05-11", "app": object{"name": app, "regions": []string{region},
		"scaling": object{"min": 1, "max": 1}, "containers": object{database: container}}}, jsontext.WithIndent("  "), json.Deterministic(true))
}

func placeName(run string) string { return "guard-" + run }

// Plan returns the dry run as text. It starts nothing, and writes nothing.
func Plan(c Config) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	first, second := c.parts()
	source, guard := newUnit("", "RUN1", "", first), newUnit("", "RUN2", "", second)
	text, err := c.settings(guard.book.App.Name, s3Host, source.book.Zone.Name, placeName("RUN1"), true)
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
