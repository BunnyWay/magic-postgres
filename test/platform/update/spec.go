// Package update tests one update and one rollback on Magic Containers, with the
// same app, the same volume, and the same major version of Postgres. One case has no
// backups, and the others have backups and an app in the same pod. The command cleanup of
// the tool reliability also reads the ledger of this tool. README.md has the commands, and
// what a pass does not prove.
package update

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

const (
	database   = "db"
	client     = "app"
	volumeName = "postgres-data"
	volumeGB   = 1
	// accessAge is how old the answer to a reader without a login can be.
	accessAge = 24 * time.Hour
	maxFile   = 4 << 20
)

// Spec is what the operator selects. It has no field for a secret.
type Spec struct {
	Profile string `json:"profile"`
	// Registry is the ID of Docker Hub without a login, in the account. Both images use it.
	Registry string `json:"registry"`
	// Region has all apps of the run.
	Region    base.Place `json:"region,omitzero"`
	Minutes   int        `json:"minutes"`
	Allowance float64    `json:"allowance_usd"`
	Initial   Image      `json:"initial"`
	Target    Image      `json:"target"`
	// Rollback must be the complete name of the initial image. It has no default.
	Rollback string `json:"rollback"`
	// Case is an option of the command, so all cases can use one file.
	Case string `json:"-"`
}

// The cases. All except Plain have backups in an own zone, and an app in the same pod.
const (
	Plain   = "plain"
	Backups = "backups"
	Legacy  = "legacy"
	// Outages has an update during an outage of S3, and then a crash during a long one.
	Outages = "outage"
	// Crashes has an update and a rollback of a database that crashed, and a restart after a crash.
	Crashes       = "crash"
	FirstUpdate   = "first-update"
	FirstRollback = "first-rollback"
)

// Cases has all cases.
var Cases = []string{Plain, Backups, Legacy, Outages, Crashes, FirstUpdate, FirstRollback}

func (s Spec) rollback() bool { return s.Case != Outages && s.Case != FirstUpdate && s.Case != Legacy }

func (s Spec) interrupt() bool { return s.Case == FirstUpdate || s.Case == FirstRollback }

// restores tells if the case ends with a restore in a second app.
func (s Spec) restores() bool { return s.Case == Legacy || s.interrupt() }

func (s Spec) backups() bool { return s.Case != Plain }

// Image is one image with its own proofs.
type Image struct {
	// Name is NAME:TAG@sha256:DIGEST.
	Name string `json:"image"`
	// Manifest is a file with the exact bytes that Docker Hub gives for the tag to a reader
	// without a login.
	Manifest string `json:"manifest"`
	// Anonymous is the HTTP status for this reader, at the time Checked. It must be 200.
	Anonymous int       `json:"anonymous_status"`
	Checked   time.Time `json:"checked_at"`
	// Canary is evidence/summary.json of a passed persistence run with this image.
	Canary string `json:"canary"`
}

func (i Image) digest() string {
	_, digest, _ := strings.Cut(i.Name, "@")
	return digest
}

var registryID = regexp.MustCompile(`^[0-9]{1,18}\z`)

// Load reads a specification. An unknown field is an error.
func Load(path string) (s Spec, err error) {
	text, err := readFile(path)
	if err == nil && json.Unmarshal(text, &s, json.RejectUnknownMembers(true)) != nil {
		err = errors.New("no known form")
	}
	if err != nil {
		return Spec{}, platform.Plain("the specification is not readable, or does not have the known form")
	}
	return s, nil
}

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	text, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err == nil && len(text) > maxFile {
		err = errors.New("too large")
	}
	return text, err
}

// Check proves both images apart from each other, and returns all problems. A
// simulation is no proof for a run on the platform.
func (s Spec) Check(class string, now time.Time) error {
	var problems []error
	add := func(text string) { problems = append(problems, platform.Plain(text)) }
	if !slices.Contains(Cases, s.Case) {
		add(fmt.Sprintf("the case must be one of %v", Cases))
	}
	if _, err := s.Region.New(); err != nil {
		problems = append(problems, err)
	}
	if s.Rollback == "" || s.Rollback != s.Initial.Name {
		add("rollback: give the complete name of the initial image again")
	}
	if s.Initial.digest() == s.Target.digest() {
		add("the initial image and the target have the same digest, so there is no update")
	}
	if !registryID.MatchString(s.Registry) {
		add("the registry needs its number from the account")
		return errors.Join(problems...)
	}
	var content, runs [2]string
	var parts [2][]string
	for n, i := range []Image{s.Initial, s.Target} {
		name := []string{"initial", "target"}[n]
		if err := s.config(i).Check(); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
			continue
		}
		var err error
		if parts[n], err = i.manifest(); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
		}
		if i.Anonymous != 200 {
			add(name + ": there is no proof that a reader without a login gets the image from Docker Hub")
		}
		if age := now.Sub(i.Checked); age < 0 || age > accessAge {
			add(name + ": the answer to a reader without a login is older than 24 hours, or has no correct time")
		}
		if runs[n], err = s.canary(i, class); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
		}
		content[n] = i.digest()
	}
	if runs[0] != "" && runs[0] == runs[1] {
		add("both images have the same persistence run")
	}
	// An index and its only image have two digests, but the same content.
	if slices.ContainsFunc(append(parts[0], content[0]), func(d string) bool {
		return d != "" && slices.Contains(append(parts[1], content[1]), d)
	}) && content[0] != content[1] {
		add("the two digests lead to the same image, so there is no update")
	}
	return errors.Join(problems...)
}

// manifest compares the bytes with the digest. It returns the digests inside: the
// configuration of an image, or the images of an index.
func (i Image) manifest() (parts []string, err error) {
	text, err := readFile(i.Manifest)
	if err != nil {
		return nil, platform.Plain("the manifest is missing or too large")
	}
	if fmt.Sprintf("sha256:%x", sha256.Sum256(text)) != i.digest() {
		return nil, platform.Plain("the manifest does not have this digest. Save the exact bytes of the registry")
	}
	var m struct {
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
		Layers    []jsontext.Value `json:"layers"`
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if json.Unmarshal(text, &m) != nil {
		return nil, platform.Plain("the manifest is not JSON")
	}
	if len(m.Layers) > 0 && m.Config.Digest != "" {
		return []string{m.Config.Digest}, nil
	}
	for _, x := range m.Manifests {
		if x.Digest != "" && x.Platform.OS == "linux" && x.Platform.Architecture == "amd64" {
			parts = append(parts, x.Digest)
		}
	}
	if len(parts) != 1 {
		return nil, platform.Plain("the manifest does not have exactly one image for linux/amd64")
	}
	return parts, nil
}

// The lines in .env. bunny.jsonc has only these names.
const (
	secretPassword   = "SECRET_POSTGRES_PASSWORD"
	secretPassphrase = "SECRET_BACKUP_PASSPHRASE"
	secretKey        = "SECRET_S3_SECRET_KEY"
)

// settings returns bunny.jsonc. The app in the same pod is a loop in the initial image,
// because its digest is proven. An update never changes it.
func (s Spec) settings(l *base.Ledger[Config], i Image, endpoint string) ([]byte, error) {
	zone := ""
	if l.Zone != nil {
		zone = l.Zone.Name
	}
	return s.appSettings(l.App.Name, i, endpoint, zone, "", "")
}

// place and moment are only for a restore. Without a moment, it restores the latest data.
func (s Spec) appSettings(app string, i Image, endpoint, zone, place, moment string) ([]byte, error) {
	type object = map[string]any
	env := object{"POSTGRES_PASSWORD": secretPassword, "BACKUPS": "off"}
	containers := object{database: object{"image": i.Name, "registry": s.Registry, "endpoints": []string{}, "env": env,
		"volumes": []object{{"name": volumeName, "mount": "/var/lib/postgresql", "size": volumeGB}}}}
	if s.backups() {
		// Only the restore app needs the name of the source.
		env["BACKUPS"], env["BACKUP_PASSPHRASE"] = "on", secretPassphrase
		env["S3_ENDPOINT"], env["S3_BUCKET"], env["S3_SECRET_KEY"] = endpoint, zone, secretKey
		if place != "" {
			env["BACKUP_NAME"] = place
			if moment != "" {
				env["RESTORE_TO"] = moment
			}
			return base.Settings(app, s.Region, containers)
		}
		containers[client] = object{"image": s.Initial.Name, "registry": s.Registry, "endpoints": []string{},
			"command": []string{"tini", "--", "bash", "-c", beatScript},
			"env":     object{"PGHOST": "localhost", "PGSSLMODE": "prefer", "PGUSER": "postgres", "PGDATABASE": "postgres", "PGPASSWORD": secretPassword, "PGCONNECT_TIMEOUT": "2"}}
	}
	if s.interrupt() {
		containers[database].(object)["command"] = []string{"tini", "--", "bash", "-c", pauseFirst}
	}
	if s.Case == Outages {
		containers[database].(object)["command"] = outageCommand(endpoint)
	}
	return base.Settings(app, s.Region, containers)
}

// containers are the exact containers that must run with this image of the database.
func (d *Driver) containers() []platform.TargetContainer {
	s, i := d.spec, d.image
	list := []platform.TargetContainer{{Name: database, Image: i.Name, Registry: s.Registry}}
	if d.Book.Zone != nil {
		list = append(list, platform.TargetContainer{Name: client, Image: s.Initial.Name, Registry: s.Registry})
	}
	return list
}

const restoreFirst = "Stop the source. Restore the first full backup with approval on a new volume in a second app."

// Plan returns the dry run as text. It starts nothing, and writes nothing.
func (s Spec) Plan(now time.Time) (string, error) {
	if err := s.Check(base.ClassPlatform, now); err != nil {
		return "", err
	}
	l := base.NewLedger(s.config(s.Initial), "RUN", base.ClassPlatform)
	text, err := s.settings(l, s.Initial, "S3_ENDPOINT_OF_THE_ZONE")
	if err != nil {
		return "", err
	}
	last := s.Rollback
	switch s.Case {
	case Legacy:
		last = "Stop the source. Restore with approval on a new volume in a second app."
	case FirstUpdate:
		last = restoreFirst
	case FirstRollback:
		last += "\n4. " + restoreFirst
	}
	return fmt.Sprintf("Dry run of the case "+s.Case+". Nothing starts, and nothing is saved. RUN is a random text.\n\n1. %s\n2. %s\n3. %s\n\n"+
		"Limits: %d minutes, then the cleanup. %.2f USD for this run.\n\nbunny.jsonc:\n%s\n\nNot proven by a pass:\n- %s\n",
		s.Initial.Name, s.Target.Name, last, s.Minutes, s.Allowance, text, strings.Join(s.notProven(), "\n- ")), nil
}
