// Package history has real backups from past days, and the rule for which of their files are old.
// The same rule is in the documentation. It is not the code of the product.
package history

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	day = 24 * time.Hour
	// clocks is the difference between two clocks that the product permits.
	clocks = 5 * time.Minute
	// Spare is the time that a run needs before the fixture is too old.
	Spare = time.Hour
	// longest is the longest time between two needed backups.
	longest = 3 * day

	// Backups and Archive are the two parts of a repository.
	Backups = "backup/main/"
	Archive = "archive/main/"
	// MaxFile is larger than each file of a fixture.
	MaxFile = 64 << 20
)

// Fixture is a real repository of the backup tool with backups from past days. A
// local container made it, with a wrong clock and without bunny.net. All programs
// that use it later have the correct clock.
type Fixture struct {
	ID string `json:"id"`
	// Name is the BACKUP_NAME. It separates this repository from all others.
	Name string `json:"name"`
	// Passphrase is empty for backups without encryption. It is invented, and no secret.
	Passphrase  string         `json:"passphrase,omitempty"`
	Image       string         `json:"image"`
	SystemID    string         `json:"system_id"`
	SegmentSize int64          `json:"segment_size"`
	Days        int            `json:"days"`
	Journal     jsontext.Value `json:"journal"`
	Backups     []Backup       `json:"backups"`
	Moments     []Moment       `json:"moments"`
	Objects     []Object       `json:"objects"`
}

// Backup is one line of "pgbackrest info". First is its first change file.
type Backup struct {
	Label string    `json:"label"`
	First string    `json:"first"`
	Start time.Time `json:"start"`
	Stop  time.Time `json:"stop"`
}

// Moment is a restore target, with the rows that it must have. An empty target
// is the newest state.
type Moment struct {
	Name   string `json:"name"`
	Target string `json:"target"`
	Rows   string `json:"rows"`
}

// MomentNames are the moments that must restore after a deletion.
var MomentNames = []string{"oldest", "first kept", "newest"}

// VolumeKey is the name of the volume with the database of a fixture.
const VolumeKey = "volume.tgz"

// Object is one file. Its key starts below the root of the repository.
type Object struct {
	Key    string `json:"key"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// NewObject describes a file.
func NewObject(key string, data []byte) Object {
	sum := sha256.Sum256(data)
	return Object{Key: key, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
}

var (
	idPattern    = regexp.MustCompile(`^[a-z0-9]{12}\z`)
	hashPattern  = regexp.MustCompile(`^[0-9a-f]{64}\z`)
	keyPattern   = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*\z`)
	labelPattern = regexp.MustCompile(`^\d{8}-\d{6}F(_\d{8}-\d{6}[DI])?\z`)
	walPattern   = regexp.MustCompile(`^[0-9A-F]{24}\z`)
	walFile      = regexp.MustCompile(`^19-1/[0-9A-F]{16}/([0-9A-F]{24})[-.][A-Za-z0-9.-]+\z`)
	keptArchive  = regexp.MustCompile(`^(archive\.info(\.copy)?|19-1/[0-9A-F]{8}\.history(-[a-z0-9.]+)?)\z`)
)

// Root is the place of the repository in the zone.
func (f Fixture) Root() string { return "magic-postgres/" + f.Name + "/repo/" }

// Phrase is the permission for the deletion. It is only correct for one zone and
// one fixture.
func (f Fixture) Phrase(zone string) string {
	return "delete old backups of fixture " + f.ID + " in " + zone + "/" + f.Root()
}

// Selection is what a deletion must do. It uses the rule of the documentation, and
// not the code of the product, so that a wrong product fails.
type Selection struct {
	// Base is the oldest full backup that stays.
	Base Backup
	// Old are the labels to delete.
	Old          []string
	Delete, Keep []Object
	// Info are the two lists that the tool writes again.
	Info []string
}

// Select returns an error if anything is not known.
func (f Fixture) Select(now time.Time) (s Selection, err error) {
	var fulls []Backup
	for _, b := range f.Backups {
		if !strings.Contains(b.Label, "_") {
			fulls = append(fulls, b)
		}
	}
	limit, base := now.Add(-time.Duration(f.Days)*day-clocks), 0
	for i := range len(fulls) - 1 {
		if fulls[i].Stop.Before(limit) {
			base = i
		}
	}
	if base < 2 {
		return s, errors.New("the fixture needs two old full backups: one for the interruption, and one for the next deletion")
	}
	s.Base = fulls[base]
	for _, b := range f.Backups {
		if b.Label < s.Base.Label {
			s.Old = append(s.Old, b.Label)
		}
	}
	for _, o := range f.Objects {
		old := false
		if rest, ok := strings.CutPrefix(o.Key, Backups); ok {
			label, _, inFolder := strings.Cut(rest, "/")
			switch {
			case rest == "backup.info" || rest == "backup.info.copy":
				s.Info = append(s.Info, o.Key)
				continue
			case inFolder && label == "backup.history":
			case inFolder && slices.ContainsFunc(f.Backups, func(b Backup) bool { return b.Label == label }):
				old = label < s.Base.Label
			default:
				return s, fmt.Errorf("nobody knows the file %s", o.Key)
			}
		} else if rest, ok := strings.CutPrefix(o.Key, Archive); ok {
			if m := walFile.FindStringSubmatch(rest); m != nil {
				old = m[1] < s.Base.First
			} else if !keptArchive.MatchString(rest) {
				return s, fmt.Errorf("nobody knows the file %s", o.Key)
			}
		} else {
			return s, fmt.Errorf("nobody knows the file %s", o.Key)
		}
		if old {
			s.Delete = append(s.Delete, o)
		} else {
			s.Keep = append(s.Keep, o)
		}
	}
	if len(s.Info) != 2 || len(s.Delete) == 0 || len(s.Keep) == 0 {
		return s, errors.New("the fixture is not complete")
	}
	return s, nil
}

// Permits tells if the image can write this new file. An old backup or an old change file must
// not come back.
func (s Selection) Permits(f Fixture, key string) bool {
	name, ok := strings.CutPrefix(key, f.Root())
	if !ok {
		return strings.HasPrefix(key, strings.TrimSuffix(f.Root(), "repo/"))
	}
	if m := walFile.FindStringSubmatch(strings.TrimPrefix(name, Archive)); m != nil && m[1] < s.Base.First {
		return false
	}
	return !slices.ContainsFunc(s.Old, func(label string) bool { return strings.HasPrefix(name, Backups+label+"/") })
}

// Made tells if a file is from the fixture, or the marker of one of its folders.
func (f Fixture) Made(key string, size int64) bool {
	return slices.ContainsFunc(f.Objects, func(o Object) bool {
		full := f.Root() + o.Key
		return key == full || size == 0 && strings.HasSuffix(key, "/") && strings.HasPrefix(full, key)
	})
}

// Deadline is when the product wants a new backup. After it, the fixture is too old.
func (f Fixture) Deadline() time.Time {
	return f.Backups[len(f.Backups)-1].Start.Add(day)
}

// Check finds everything that makes the fixture unusable now.
func (f Fixture) Check(now time.Time) error {
	if !idPattern.MatchString(f.ID) || f.Name != "retention-"+f.ID {
		return errors.New("the fixture has no correct name")
	}
	if f.Image == "" || f.SystemID == "" || f.SegmentSize < 1 || f.Days < 1 || !f.Journal.IsValid() || len(f.Backups) == 0 {
		return errors.New("the fixture is not complete")
	}
	seen := map[string]bool{}
	for _, o := range f.Objects {
		if !keyPattern.MatchString(o.Key) || o.Size < 0 || o.Size > MaxFile || !hashPattern.MatchString(o.SHA256) || seen[o.Key] {
			return fmt.Errorf("the entry of the file %q is not correct", o.Key)
		}
		seen[o.Key] = true
	}
	for i, b := range f.Backups {
		if !labelPattern.MatchString(b.Label) || !walPattern.MatchString(b.First) || b.Stop.Before(b.Start) || b.Stop.After(now) ||
			i > 0 && (b.Label <= f.Backups[i-1].Label || !b.Start.After(f.Backups[i-1].Stop)) {
			return fmt.Errorf("the backup %q is not correct, or from the future", b.Label)
		}
	}
	if left := f.Deadline().Sub(now); left < Spare {
		return fmt.Errorf("the fixture is too old: it was usable until %s, and a run needs %s", f.Deadline().UTC().Format(time.RFC3339), Spare)
	}
	s, err := f.Select(now)
	if err != nil {
		return err
	}
	// The selection must not change during the run.
	if later, err := f.Select(f.Deadline()); err != nil || later.Base != s.Base {
		return errors.New("the backups to delete change during the run")
	}
	for i, b := range f.Backups {
		if b.Label > s.Base.Label && b.Start.Sub(f.Backups[i-1].Stop) > longest {
			return errors.New("the product deletes nothing, because there is a long time between two backups")
		}
	}
	return f.checkMoments(s.Base)
}

func (f Fixture) checkMoments(base Backup) error {
	if len(f.Moments) != 2 || f.Moments[0].Name != "oldest" || f.Moments[1].Name != "newest" || f.Moments[1].Target != "" ||
		f.Moments[0].Rows == "" || !strings.HasPrefix(f.Moments[1].Rows, f.Moments[0].Rows+" ") {
		return errors.New("the fixture needs the oldest and the newest moment, with different rows")
	}
	at, err := time.Parse(time.RFC3339, f.Moments[0].Target)
	if err != nil || !at.After(base.Stop) || at.Sub(base.Stop) > time.Hour {
		return errors.New("the oldest moment must be directly after the oldest backup that stays")
	}
	return nil
}

// Save writes the fixture into a new folder. Each file has its checksum as its name.
func (f Fixture) Save(dir string, content map[string][]byte) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	for _, o := range f.Objects {
		data, ok := content[o.Key]
		if !ok || NewObject(o.Key, data) != o {
			return fmt.Errorf("the content of %s is different", o.Key)
		}
		if err := os.WriteFile(filepath.Join(dir, o.SHA256), data, 0o600); err != nil {
			return err
		}
	}
	text, err := json.Marshal(f, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "fixture.json"), text, 0o600)
}

// Load reads a fixture, and compares each file with its checksum.
func Load(dir string) (f Fixture, content map[string][]byte, err error) {
	text, err := ReadFile(filepath.Join(dir, "fixture.json"))
	if err != nil {
		return f, nil, err
	}
	if err := json.Unmarshal(text, &f, json.RejectUnknownMembers(true)); err != nil {
		return f, nil, errors.New("fixture.json does not have the known form")
	}
	content = map[string][]byte{}
	for _, o := range f.Objects {
		if !hashPattern.MatchString(o.SHA256) {
			return f, nil, fmt.Errorf("the entry of the file %q is not correct", o.Key)
		}
		data, err := ReadFile(filepath.Join(dir, o.SHA256))
		if err != nil {
			return f, nil, err
		}
		if NewObject(o.Key, data) != o {
			return f, nil, fmt.Errorf("the content of %s is different", o.Key)
		}
		content[o.Key] = data
	}
	return f, content, nil
}

// ReadFile reads a normal file that is not too large.
func ReadFile(path string) ([]byte, error) {
	// A pipe or a device could block without an end.
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxFile {
		return nil, fmt.Errorf("%s is not a normal file, or too large", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, MaxFile+1))
}
