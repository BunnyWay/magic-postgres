// Package host drives the manual recovery drill from the computer of the operator.
// It creates one storage zone and two private apps, runs the files of the drill
// inside them, and removes everything again.
//
// Blockers can stop a real run. All commands go through the gate. It uses the
// output of a command only for reads. After each change, it reads the exact
// resource back.
package host

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// Config is what the operator selects. It has no field for a secret.
type Config struct {
	// Profile is the profile of the CLI. It has no default.
	Profile string `json:"profile"`
	// Image is NAME:TAG@sha256:DIGEST, from one of the two places of the package platform.
	Image string `json:"image"`
	// Registry is the ID of the registry of the image in the account.
	Registry string `json:"registry"`
	// GB is the size of each of the two volumes.
	GB int `json:"gb"`
	// Scale turns the drill into the large run. See scale.go.
	Scale *scale.Spec `json:"scale,omitzero"`
	// Loss turns the drill into the crash test. See loss.go.
	Loss *rpo.Spec `json:"loss,omitzero"`
}

const (
	// region has the zone, because the tier ssd exists only there. The apps are there
	// too, but see Config.appRegion.
	region     = "DE"
	s3Host     = "de-s3.storage.bunnycdn.com"
	tier       = "ssd"
	container  = "db"
	volumeName = "postgres-data"
	backupName = "drill"
	maxGB      = 5
)

// Check refuses a configuration that is not complete.
func (c Config) Check() error {
	if c.Loss != nil {
		return c.checkLoss()
	}
	if c.Scale != nil {
		if err := c.checkScale(); err != nil {
			return err
		}
	} else if c.GB > maxGB {
		return platform.Plain(fmt.Sprintf("the volume can have %d GB at most", maxGB))
	}
	return c.target(Resource{ID: "check", Name: "check"}).Check()
}

// appRegion is the region of both apps. Only the run with up to 10 GB can use a
// different one, so that it does not disturb a run in DE. The zone stays in DE.
func (c Config) appRegion() string {
	if c.Scale != nil {
		return c.Scale.Region
	}
	return region
}

// target describes the exact private app that must run.
func (c Config) target(r Resource) platform.Target {
	return platform.Target{
		Profile: c.Profile, App: r.ID, Name: r.Name, Region: c.appRegion(), Pod: r.Pod,
		Containers: []platform.TargetContainer{{Name: container, Image: c.Image, Registry: c.Registry}},
		Volume:     platform.TargetVolume{ID: r.Volume, Name: volumeName, GB: c.GB},
	}
}

// Shape has all names in the .env file that "storage zones credentials" saves.
type Shape struct {
	Endpoint, Bucket, Secret, Region string
}

// Recorded has the names of the storage preflight of 2026-12-24 with the CLI
// 0.22.0. It did not record the values, so the driver compares them.
var Recorded = Shape{Endpoint: "AWS_ENDPOINT_URL", Bucket: "AWS_ACCESS_KEY_ID", Secret: "AWS_SECRET_ACCESS_KEY", Region: "AWS_REGION"}

// Timing has all time limits of a run.
type Timing struct {
	// Poll is the time between two looks.
	Poll time.Duration
	// Work ends the drill, and starts the cleanup. Cleanup is an extra limit.
	Work, Cleanup time.Duration
	// Call is for one command, and Change for one that changes something.
	Call, Change time.Duration
	// Ready is for each start, stop, or backup. Gone is for each deletion.
	Ready, Gone time.Duration
	// Late is how long a resource can appear after a creation without an answer.
	Late time.Duration
	// Looks is how many looks one after the other prove a stop or an absence.
	Looks int
	// Write and Settle are only for the crash test: how long the orders run before the
	// crash, and the time between the two looks after it.
	Write, Settle time.Duration
}

// Normal has the limits for a real run. All of them are assumptions.
var Normal = Timing{
	Poll: 10 * time.Second, Work: 90 * time.Minute, Cleanup: 60 * time.Minute,
	Call: time.Minute, Change: 5 * time.Minute, Ready: 10 * time.Minute, Gone: 10 * time.Minute,
	Late: 15 * time.Minute, Looks: 3,
	// More than a minute counts, and the source uploads each 30 seconds.
	Write: 150 * time.Second, Settle: 90 * time.Second,
}

type (
	appFile struct {
		Version string  `json:"version"`
		App     appBody `json:"app"`
	}
	appBody struct {
		Name       string                   `json:"name"`
		Regions    []string                 `json:"regions"`
		Scaling    map[string]int           `json:"scaling"`
		Containers map[string]containerBody `json:"containers"`
	}
	containerBody struct {
		Image     string            `json:"image"`
		Registry  string            `json:"registry"`
		Env       map[string]string `json:"env"`
		Endpoints []string          `json:"endpoints"`
		Volumes   []volumeBody      `json:"volumes"`
	}
	volumeBody struct {
		Name  string `json:"name"`
		Mount string `json:"mount"`
		Size  int    `json:"size"`
	}
)

// app returns bunny.jsonc in the form of the canary: one instance, one volume, and
// an empty list of endpoints. A secret is only the name of a line in .env.
func (c Config) app(name string, env map[string]string) ([]byte, error) {
	return json.Marshal(appFile{"2026-05-11", appBody{
		Name: name, Regions: []string{c.appRegion()}, Scaling: map[string]int{"min": 1, "max": 1},
		Containers: map[string]containerBody{container: {
			Image: c.Image, Registry: c.Registry, Env: env, Endpoints: []string{},
			Volumes: []volumeBody{{volumeName, "/var/lib/postgresql", c.GB}},
		}},
	}}, jsontext.WithIndent("  "), json.Deterministic(true))
}

func sourceEnv(endpoint, zone string) map[string]string {
	return map[string]string{
		"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD",
		"BACKUPS":           "on", "BACKUP_NAME": backupName, "BACKUP_PASSPHRASE": "SECRET_BACKUP_PASSPHRASE",
		"S3_ENDPOINT": endpoint, "S3_BUCKET": zone, "S3_SECRET_KEY": "SECRET_S3_SECRET_KEY",
	}
}

// destinationEnv has no setting of the image for S3, and only the read-only key.
func destinationEnv() map[string]string {
	return map[string]string{
		"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD", "BACKUPS": "off",
		"DRILL_S3_READ_KEY": "SECRET_DRILL_S3_READ_KEY", "DRILL_PASSPHRASE": "SECRET_DRILL_PASSPHRASE",
	}
}

// loadEnv is for the load of the large run. With an S3 setting and without backups, the
// image does not create a database.
func loadEnv() map[string]string {
	return map[string]string{"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD", "BACKUPS": "off"}
}

// copyEnv is for the new app that restores the backups of the source. Without BACKUP_NAME,
// the ID of an app is the name of its backups.
func copyEnv(endpoint, zone, source string) map[string]string {
	env := sourceEnv(endpoint, zone)
	env["BACKUP_NAME"] = source
	return env
}

// Plan returns the dry run as text. It starts nothing, and writes nothing.
func Plan(c Config) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	var b strings.Builder
	l := newLedger(c, "RUN", false)
	fmt.Fprintf(&b, "Dry run. Nothing starts, and nothing is saved. RUN is a random text.\n\nOwned by the run:\n")
	for _, r := range l.all() {
		fmt.Fprintf(&b, "- %-4s %s\n", r.Kind, r.Name)
	}
	from, to := sourceEnv(s3Host, l.Zone.Name), destinationEnv()
	if c.Scale != nil {
		from, to = loadEnv(), copyEnv(s3Host, l.Zone.Name, "ID-OF-THE-SOURCE")
	}
	for _, f := range []struct {
		name string
		env  map[string]string
	}{{l.Source.Name, from}, {l.Destination.Name, to}} {
		text, err := c.app(f.name, f.env)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "\nbunny.jsonc of %s:\n%s\n", f.name, text)
	}
	if c.Scale != nil {
		b.WriteString("\n" + c.scalePlan())
	}
	if c.Loss != nil {
		b.WriteString("\n" + c.lossPlan())
	}
	b.WriteString("\n" + GapText())
	return b.String(), nil
}

func randomHex(bytes int) string {
	b := make([]byte, bytes)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// usable is a value that .env can have without quotes, for each reader.
var usable = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{8,200}\z`)

// newFolder makes the folder of a run. It must be new, outside of Git, and for a
// real run also outside of each folder with settings for the CLI.
func newFolder(dir string, simulated bool) error {
	if !filepath.IsAbs(dir) {
		return platform.Plain("the folder of the run needs an absolute path")
	}
	for up := filepath.Dir(dir); ; up = filepath.Dir(up) {
		if _, err := os.Lstat(filepath.Join(up, ".git")); err == nil {
			return platform.Plain("the folder of the run must be outside of a Git repository")
		}
		if up == filepath.Dir(up) {
			break
		}
	}
	if err := noSettings(filepath.Dir(dir)); err != nil && !simulated {
		return err
	}
	if os.Mkdir(dir, 0o700) != nil {
		return platform.Plain("the folder of the run must be new, in a folder that exists")
	}
	for _, name := range []string{emptyDir, evidenceDir, privateDir} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			return err
		}
	}
	return nil
}

const (
	// emptyDir is where most commands run, so the CLI finds no other file.
	emptyDir    = "empty"
	evidenceDir = "evidence"
	// privateDir has all files with secrets. The cleanup deletes it first.
	privateDir = "private"
	// writeDir and readDir are the folders in privateDir for the two passwords.
	writeDir, readDir = "write-key", "read-key"
	settingsFile      = "bunny.jsonc"
	// backupsDir has the file that turns on the backups of the large run.
	backupsDir, backupsFile = "backups", "backups.env"
)
