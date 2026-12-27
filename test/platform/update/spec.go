// Package update tests one update and one rollback on Magic Containers, with the
// same app, the same volume, and the same major version of Postgres. One case has no
// backups, and the other one has backups and an app in the same pod. The ledger has
// the form of the package reliability, which does the complete cleanup. README.md
// has the commands, and what a pass does not prove.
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
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

const (
	region     = "DE"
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
	Profile   string  `json:"profile"`
	Minutes   int     `json:"minutes"`
	Allowance float64 `json:"allowance_usd"`
	Initial   Image   `json:"initial"`
	Target    Image   `json:"target"`
	// Rollback must be the complete name of the initial image. It has no default.
	Rollback string `json:"rollback"`
	// Case is an option of the command, so all cases can use one file.
	Case string `json:"-"`
}

// The cases. All except Plain have backups in an own zone, and an app in the same pod.
const (
	Plain   = "plain"
	Backups = "backups"
	// Outages has an update during an outage of S3, and then a crash during a long one.
	Outages = "outage"
	// Crashes has an update and a rollback of a database that crashed, and a restart after a crash.
	Crashes = "crash"
)

// Cases has all cases.
var Cases = []string{Plain, Backups, Outages, Crashes}

func (s Spec) backups() bool { return s.Case != Plain }

// Image is one image with its own proofs.
type Image struct {
	// Name is NAME:TAG@sha256:DIGEST.
	Name string `json:"image"`
	// Registry is the ID of the registry of this image in the account.
	Registry string `json:"registry"`
	// Manifest is a file with the exact bytes that the registry has for the digest. For the
	// image on Docker Hub, it is the answer to a reader without a login. For a private image,
	// it can be empty: the persistence run proves the digest, and Build in Revision proves
	// that the two images are different. The file then only shows a mistake before the start.
	Manifest string `json:"manifest"`
	// Anonymous is the HTTP status for a reader without a login, at the time Checked. Docker
	// Hub must give the image, and the private registry must refuse.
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

// config is the part that the package reliability knows. Its track gives the name of
// the app, so its cleanup accepts the ledger.
func (s Spec) config(i Image) reliability.Config {
	track := reliability.Persistence
	if s.backups() {
		track = reliability.S3Outage // The one with a zone.
	}
	return reliability.Config{Track: track, Profile: s.Profile, Image: i.Name, Registry: i.Registry,
		Minutes: s.Minutes, Allowance: s.Allowance}
}

// Check proves both images apart from each other, and returns all problems. A
// simulation is no proof for a run on the platform.
func (s Spec) Check(class string, now time.Time) error {
	var problems []error
	add := func(text string) { problems = append(problems, platform.Plain(text)) }
	if !slices.Contains(Cases, s.Case) {
		add(fmt.Sprintf("the case must be one of %v", Cases))
	}
	if s.Rollback == "" || s.Rollback != s.Initial.Name {
		add("rollback: give the complete name of the initial image again")
	}
	if s.Initial.digest() == s.Target.digest() {
		add("the initial image and the target have the same digest, so there is no update")
	}
	var content, runs [2]string
	var parts [2][]string
	for n, i := range []Image{s.Initial, s.Target} {
		name := []string{"initial", "target"}[n]
		if !registryID.MatchString(i.Registry) {
			add(name + ": the registry needs its number from the account")
			continue
		}
		if err := s.config(i).Check(); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
			continue
		}
		var err error
		if parts[n], err = i.manifest(); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
		}
		switch {
		case !platform.Public(i.Name) && i.Anonymous != 401 && i.Anonymous != 403:
			add(name + ": there is no proof that the package is private")
		case platform.Public(i.Name) && (i.Anonymous != 200 || i.Manifest == ""):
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
	if i.Manifest == "" {
		return nil, nil
	}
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

// canary accepts only a passed persistence run with exactly this image and this
// registry, whose cleanup was complete. It returns the name of the run.
func (s Spec) canary(i Image, class string) (string, error) {
	var c reliability.Summary
	text, err := readFile(i.Canary)
	if err != nil || json.Unmarshal(text, &c, json.RejectUnknownMembers(true)) != nil || c.Ledger == nil || c.Ledger.App == nil {
		return "", platform.Plain("there is no result of a persistence run")
	}
	l := c.Ledger
	switch {
	case c.Class != class || l.Class != class:
		return "", platform.Plain("the persistence run has the class " + c.Class + ", and not " + class)
	case c.Track != reliability.Persistence || l.Config.Track != reliability.Persistence:
		return "", platform.Plain("the result is not from a persistence run")
	case c.Result != "pass" || len(c.Passed) == 0 || c.Problems != "":
		return "", platform.Plain("the persistence run did not pass")
	case c.Cleanup != "complete" || !l.Closed || l.App.State != reliability.Gone || l.App.ID == "" || l.App.Volume == "":
		return "", platform.Plain("the persistence run has no complete cleanup")
	case l.Config.Image != i.Name || l.Config.Registry != i.Registry || l.Config.Profile != s.Profile:
		return "", platform.Plain("the persistence run had a different image, registry, or profile")
	}
	return l.Run, nil
}

// The lines in .env. bunny.jsonc has only these names.
const (
	secretPassword   = "SECRET_POSTGRES_PASSWORD"
	secretPassphrase = "SECRET_BACKUP_PASSPHRASE"
	secretKey        = "SECRET_S3_SECRET_KEY"
)

// settings returns bunny.jsonc. The app in the same pod is a loop in the initial image,
// because its digest is proven. An update never changes it.
func (s Spec) settings(l *reliability.Ledger, i Image, endpoint string) ([]byte, error) {
	type object = map[string]any
	env := object{"POSTGRES_PASSWORD": secretPassword, "BACKUPS": "off"}
	containers := object{database: object{"image": i.Name, "registry": i.Registry, "endpoints": []string{}, "env": env,
		"volumes": []object{{"name": volumeName, "mount": "/var/lib/postgresql", "size": volumeGB}}}}
	if s.backups() {
		// Like a customer, the run gives no BACKUP_NAME.
		env["BACKUPS"], env["BACKUP_PASSPHRASE"] = "on", secretPassphrase
		env["S3_ENDPOINT"], env["S3_BUCKET"], env["S3_SECRET_KEY"] = endpoint, l.Zone.Name, secretKey
		containers[client] = object{"image": s.Initial.Name, "registry": s.Initial.Registry, "endpoints": []string{},
			"command": []string{"tini", "--", "bash", "-c", beatScript},
			"env":     object{"PGHOST": "localhost", "PGUSER": "postgres", "PGDATABASE": "postgres", "PGPASSWORD": secretPassword, "PGCONNECT_TIMEOUT": "2"}}
	}
	if s.Case == Outages {
		containers[database].(object)["command"] = reliability.OutageCommand(endpoint)
	}
	return reliability.File(l.App.Name, containers)
}

// containers are the exact containers that must run with this image of the database.
func (s Spec) containers(i Image) []platform.TargetContainer {
	list := []platform.TargetContainer{{Name: database, Image: i.Name, Registry: i.Registry}}
	if s.backups() {
		list = append(list, platform.TargetContainer{Name: client, Image: s.Initial.Name, Registry: s.Initial.Registry})
	}
	return list
}

// Plan returns the dry run as text. It starts nothing, and writes nothing.
func (s Spec) Plan(now time.Time) (string, error) {
	if err := s.Check(reliability.ClassPlatform, now); err != nil {
		return "", err
	}
	l := s.ledger("RUN", reliability.ClassPlatform)
	text, err := s.settings(l, s.Initial, "S3_ENDPOINT_OF_THE_ZONE")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Dry run of the case "+s.Case+". Nothing starts, and nothing is saved. RUN is a random text.\n\n1. %s\n2. %s\n3. %s\n\n"+
		"Limits: %d minutes, then the cleanup. %.2f USD for this run.\n\nbunny.jsonc:\n%s\n\nNot proven by a pass:\n- %s\n",
		s.Initial.Name, s.Target.Name, s.Rollback, s.Minutes, s.Allowance, text, strings.Join(s.notProven(), "\n- ")), nil
}

// ledger uses the exact names of the package reliability: its cleanup accepts no others.
func (s Spec) ledger(run, class string) *reliability.Ledger {
	c := s.config(s.Initial)
	l := &reliability.Ledger{Run: run, Class: class, Config: c, Began: time.Now().UTC(),
		App: &reliability.Resource{Kind: platform.App, Name: "mpg-rel-" + run + "-" + string(c.Track), State: reliability.Planned}}
	if s.backups() {
		l.Zone = &reliability.Resource{Kind: platform.Zone, Name: "mpg-rel-" + run + "-s3", State: reliability.Planned}
	}
	return l
}
