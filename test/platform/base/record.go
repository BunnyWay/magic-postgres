package base

import (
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

// ClassPlatform is a run with bunny.net. All other classes are only for tests.
const ClassPlatform = "platform"

// The folder of a run. Several tools share one root folder, so these names never change.
const (
	LedgerFile = "ledger.json"
	// EmptyDir is where most commands run, so the CLI finds no settings.
	EmptyDir    = "empty"
	EvidenceDir = "evidence"
	// PrivateDir has all files with secrets. The cleanup deletes it first.
	PrivateDir = "private"
	// AppDir has the settings of the app.
	AppDir = PrivateDir + "/app"
	// LinkFile is where the CLI saves the ID of the app.
	LinkFile = AppDir + "/.bunny/app.json"
	// KeyDir is where the CLI saves the password of the zone.
	KeyDir = PrivateDir + "/key"

	lockFile = "lock"
	prefix   = "mpg-rel-"
	// maxOpen is for one root folder. Four runs are permitted, and the large
	// restore is the fourth one.
	maxOpen = 3
)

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
	Kind platform.Kind `json:"kind"`
	Name string        `json:"name"`
	// Region is only for a zone. An older record has none: see Place.Code.
	Region Place  `json:"region,omitzero"`
	State  State  `json:"state"`
	ID     string `json:"id,omitempty"`
	Volume string `json:"volume,omitempty"`
	// Other is the ID of the volume with the name Parts.Other.
	Other string    `json:"other_volume,omitempty"`
	Pod   string    `json:"pod,omitempty"`
	Began time.Time `json:"began,omitzero"`
	// Absent has the looks, one after the other, that proved the end. It is not in the ledger.
	Absent []Look `json:"-"`
}

// Look is one list of all apps or zones of the account.
type Look struct {
	At time.Time
	// Listed is how many the account has.
	Listed int
}

var (
	runName = regexp.MustCompile(`^[0-9a-f]{8}\z`)
	number  = regexp.MustCompile(`^[0-9]{1,18}\z`)
)

// IsRun tells if a text has the form of the random name of a run.
func IsRun(s string) bool { return runName.MatchString(s) }

// usable tells if an ID can be in a command. With a number, the CLI reads the exact zone.
// With each other text, it looks for a name.
func (r *Resource) usable(id string) bool {
	return platform.IsWord(id) && (r.Kind != platform.Zone || number.MatchString(id))
}

// Valid tells if this kind of resource can have these values. The caller compares the name.
func (r *Resource) Valid(kind platform.Kind) bool {
	word := func(s string) bool { return s == "" || platform.IsWord(s) }
	return r.Kind == kind && slices.Contains([]State{Planned, Creating, Owned, Gone}, r.State) &&
		(r.ID == "" || r.usable(r.ID)) && (r.State != Owned || r.ID != "") && (r.State != Planned && r.State != Creating || r.ID == "") &&
		r.Region.Check() == nil && (r.Region == "" || kind == platform.Zone) && word(r.Volume) && word(r.Other) && word(r.Pod)
}

// Setup is what the operator selected for a run. Each tool has its own form, so the base
// asks. It has no secret, because it is in the ledger.
type Setup interface {
	// Check refuses values that are not complete.
	Check() error
	// Account is the profile of the CLI.
	Account() string
	// Parts is what the run can own. The names in a ledger must fit to it.
	Parts() Parts
}

// Parts is what a run plans.
type Parts struct {
	// Region has all apps and volumes. The setting then gives the one of the zone.
	Region Place
	// App is the last part of the name of the app. Each run has this app.
	App string
	// Hook is a second app with a public address, and Bare is one without Volume.
	Zone, Hook, Bare bool
	// Volume is the volume of the app. Other is one more volume of the app and of Bare,
	// or empty. No app can have a different one.
	Volume, Other string
}

// Ledger is on the disk before each creation, so a new process can clean up.
type Ledger[C Setup] struct {
	Run    string    `json:"run"`
	Class  string    `json:"class"`
	Config C         `json:"config"`
	Began  time.Time `json:"began"`
	App    *Resource `json:"app"`
	Zone   *Resource `json:"zone,omitempty"`
	Hook   *Resource `json:"hook,omitempty"`
	Bare   *Resource `json:"bare,omitempty"`
	// StartAsked is the time of the second deployment. It must start the same app.
	// If it creates a different one, that app has the same name, and goes to Extra.
	StartAsked time.Time   `json:"start_asked,omitzero"`
	Started    bool        `json:"started,omitempty"`
	Extra      []*Resource `json:"extra,omitempty"`
	// Closed is true after the proof that nothing is left.
	Closed bool `json:"closed"`
}

// NewLedger plans all resources of a run. Their names come only from it.
func NewLedger[C Setup](c C, run, class string) *Ledger[C] {
	plan := func(kind platform.Kind, part string, wanted bool) *Resource {
		if !wanted {
			return nil
		}
		return &Resource{Kind: kind, Name: prefix + run + "-" + part, State: Planned}
	}
	p := c.Parts()
	l := &Ledger[C]{Run: run, Class: class, Config: c, Began: time.Now().UTC(), App: plan(platform.App, p.App, true),
		Zone: plan(platform.Zone, "s3", p.Zone), Hook: plan(platform.App, "hook", p.Hook), Bare: plan(platform.App, "bare", p.Bare)}
	if l.Zone != nil {
		l.Zone.Region, _ = p.Region.New() // Without a region, no command can create the zone.
	}
	return l
}

// All returns the resources in the order of the cleanup.
func (l *Ledger[C]) All() []*Resource {
	list := append([]*Resource{l.App}, l.Extra...)
	for _, r := range []*Resource{l.Hook, l.Bare, l.Zone} {
		if r != nil {
			list = append(list, r)
		}
	}
	return list
}

// volumes has the planned volumes of an app, with their IDs. An ID is empty before the first look.
func (l *Ledger[C]) volumes(r *Resource) map[string]string {
	planned, p := map[string]string{}, l.Config.Parts()
	if r != l.Hook && r != l.Bare {
		planned[p.Volume] = r.Volume
	}
	if p.Other != "" {
		planned[p.Other] = r.Other
	}
	return planned
}

// Save replaces the ledger in the folder of the run.
func (l *Ledger[C]) Save(dir string) error { return WriteJSON(filepath.Join(dir, LedgerFile), l) }

// Load reads a ledger, also one of an older tool. It refuses each value that the run cannot have.
func Load[C Setup](dir string) (*Ledger[C], error) {
	l, err := read[C](dir)
	if err != nil {
		return nil, err
	}
	// The names come only from the run, so a changed file selects no other resource.
	want := NewLedger(l.Config, l.Run, l.Class)
	if (want.Zone == nil) != (l.Zone == nil) || (want.Hook == nil) != (l.Hook == nil) || (want.Bare == nil) != (l.Bare == nil) || len(l.Extra) > 0 && l.StartAsked.IsZero() {
		return nil, damaged(dir)
	}
	for _, r := range l.All() {
		plan := want.App
		switch r {
		case l.Zone:
			plan = want.Zone
		case l.Hook:
			plan = want.Hook
		case l.Bare:
			plan = want.Bare
		}
		if r.Name != plan.Name {
			return nil, damaged(dir)
		}
	}
	return l, nil
}

// anySetup is the configuration of a different tool. Nobody here knows its fields.
type anySetup map[string]any

func (c anySetup) Check() error {
	if len(c) == 0 {
		return platform.Plain("there is no configuration")
	}
	return nil
}
func (anySetup) Account() string { return "" }
func (anySetup) Parts() Parts    { return Parts{} }

func damaged(dir string) error {
	return platform.Plain("the ledger is missing or damaged: " + filepath.Base(dir))
}

// read checks everything that does not need the plan of the tool.
func read[C Setup](dir string) (*Ledger[C], error) {
	text, err := os.ReadFile(filepath.Join(dir, LedgerFile))
	if err != nil {
		return nil, damaged(dir)
	}
	var l Ledger[C]
	if json.Unmarshal(text, &l, json.RejectUnknownMembers(true)) != nil || !runName.MatchString(l.Run) || l.App == nil {
		return nil, damaged(dir)
	}
	for _, r := range l.All() {
		if r == nil {
			return nil, damaged(dir)
		}
		kind := platform.App
		if r == l.Zone {
			kind = platform.Zone
		}
		if !r.Valid(kind) || !strings.HasPrefix(r.Name, prefix+l.Run+"-") {
			return nil, damaged(dir)
		}
	}
	if l.Config.Check() != nil {
		// The base does not know the fields of the tool, but each tool has the image here.
		var x struct {
			Config struct {
				Image string `json:"image"`
			} `json:"config"`
		}
		if json.Unmarshal(text, &x) == nil && platform.Elsewhere(x.Config.Image) {
			return nil, platform.Plain("the image of the record is not from " + platform.PublicRepository + " on Docker Hub, so this tool refuses it: " + filepath.Base(dir))
		}
		return nil, damaged(dir)
	}
	return &l, nil
}

// Runs reads the ledgers of all runs in root, by their folders. others are folders that are no run.
// A damaged ledger is an error, but the other ledgers are still in the result.
func Runs[C Setup](root string, others []string) (map[string]*Ledger[C], error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, platform.Plain("the root folder is not readable")
	}
	list := map[string]*Ledger[C]{}
	var problems []error
	for _, e := range entries {
		if e.Name() == lockFile || slices.Contains(others, e.Name()) || !e.IsDir() && !runName.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if l, err := read[C](dir); err != nil {
			problems = append(problems, err)
		} else {
			list[dir] = l
		}
	}
	return list, errors.Join(problems...)
}

// Reserve makes the folder of a new run in root. It permits only some open runs in root,
// and counts the runs of all tools. The region must be in the setting.
func Reserve[C Setup](root string, c C, class string) (dir string, l *Ledger[C], err error) {
	list, err := ReserveAll(root, class, nil, c)
	if err != nil {
		return "", nil, err
	}
	return filepath.Join(root, list[0].Run), list[0], nil
}

// ReserveAll is Reserve for a test with several apps. Each one has its own folder and ledger, and
// is one open run. others are folders in root that are no run.
func ReserveAll[C Setup](root, class string, others []string, all ...C) (list []*Ledger[C], err error) {
	for _, c := range all {
		if _, err := c.Parts().Region.New(); err != nil {
			return nil, err
		}
	}
	if err := SafeRoot(root, class); err != nil {
		return nil, err
	}
	unlock, err := Lock(root, "a different run starts now. Try again")
	if err != nil {
		return nil, err
	}
	defer unlock()
	old, err := Runs[anySetup](root, others)
	if err != nil {
		return nil, err // An unknown run can be open.
	}
	open := 0
	for _, l := range old {
		if !l.Closed {
			open++
		}
	}
	if open+len(all) > maxOpen {
		return nil, platform.Plain(fmt.Sprintf("%d runs are open in this folder, and the test needs %d of %d places. End one, or use cleanup", open, len(all), maxOpen))
	}
	for _, c := range all {
		l := NewLedger(c, RandomHex(4), class)
		dir := filepath.Join(root, l.Run)
		for _, path := range []string{dir, filepath.Join(dir, EmptyDir), filepath.Join(dir, EvidenceDir), filepath.Join(dir, PrivateDir)} {
			if err := os.Mkdir(path, 0o700); err != nil {
				return nil, err
			}
		}
		if err := l.Save(dir); err != nil {
			return nil, err
		}
		list = append(list, l)
	}
	return list, nil
}

// SafeRoot refuses a folder in a repository, and one below settings of the CLI. The CLI
// looks there too, and could change a foreign app. A link can hide such a folder, so the real
// path counts too. The stand-in does not look.
func SafeRoot(root, class string) error {
	info, err := os.Lstat(root)
	if !filepath.IsAbs(root) || err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return platform.Plain("the root folder needs an absolute path, must exist, and needs the mode 700")
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return platform.Plain("the root folder has a link that leads to nothing")
	}
	if class != ClassPlatform {
		return nil
	}
	return errors.Join(Apart(filepath.Clean(root)), Apart(real))
}

// Apart refuses a folder in a repository, or below settings of the CLI. It follows no link.
func Apart(folder string) error {
	if name := Above(folder, append([]string{".git"}, SettingsFiles...)...); name != "" {
		return platform.Plain("the root folder, or one above it, has " + name)
	}
	return nil
}

// SettingsFiles are what the CLI looks for in its folder, and in all folders above.
var SettingsFiles = []string{".env", ".bunny", "bunny.jsonc"}

// Above returns the first of these names that is in the folder or in one above it. A name that
// nobody can look for counts as found. It follows no link.
func Above(folder string, names ...string) string {
	for up := folder; ; up = filepath.Dir(up) {
		for _, name := range names {
			if _, err := os.Lstat(filepath.Join(up, name)); !errors.Is(err, os.ErrNotExist) {
				return name
			}
		}
		if up == filepath.Dir(up) {
			return ""
		}
	}
}

// Lock permits only one process for a folder. The system removes it with the process, also
// after SIGKILL. busy is the error for a second process.
func Lock(dir, busy string) (unlock func(), err error) {
	return LockFile(filepath.Join(dir, lockFile), busy)
}

// LockFile is Lock with a different file, for one more rule of a tool.
func LockFile(path, busy string) (unlock func(), err error) {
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

// WriteJSON is WriteFile for a value.
func WriteJSON(path string, v any) error {
	text, err := json.Marshal(v, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return err
	}
	return WriteFile(path, text)
}

// WriteFile replaces a file, so that a crash leaves the old or the new one. It adds the end of the
// last line.
func WriteFile(path string, text []byte) error {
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

// Settings returns bunny.jsonc for one app in this region of the setting. The name comes first, so that a check
// of the file can read it there.
func Settings(name string, place Place, containers map[string]any) ([]byte, error) {
	if _, err := place.New(); err != nil {
		return nil, err
	}
	type object = map[string]any
	type app struct {
		Name       string   `json:"name"`
		Regions    []string `json:"regions"`
		Scaling    object   `json:"scaling"`
		Containers object   `json:"containers"`
	}
	return json.Marshal(object{"version": "2026-05-11", "app": app{name, []string{string(place)}, object{"min": 1, "max": 1}, containers}},
		jsontext.WithIndent("  "), json.Deterministic(true))
}
