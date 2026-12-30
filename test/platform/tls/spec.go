// Package tls tests public TLS and ALLOWED_IPS on Magic Containers with one
// disposable app. The operator must permit the public Anycast endpoint. README.md has the commands, the missing
// inputs, and what a pass does not prove.
package tls

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

const (
	database   = "db"
	volumeName = "postgres-data"
	volumeGB   = 1
	anycast    = "anycast"
	maxFile    = 4 << 20
	// maxWitness is the longest wait for the second computer, in minutes, and spare
	// is the time that the other steps keep.
	maxWitness = 30
	spare      = 15
)

// NotProven is in each plan and each result.
var NotProven = []string{
	"A certificate of a public authority, ACME, its terms, and a renewal.",
	"A chain in the setting TLS_CERTIFICATE: the chain is only in a file.",
	"A domain in DNS: the client connects to the IP address, and checks a reserved name.",
	"CDN endpoints, and other regions.",
	"Load, or an attack on the public port.",
}

// Spec is what the operator selects. It has no field for a secret.
type Spec struct {
	Profile  string `json:"profile"`
	Registry string `json:"registry"`
	// Region has all apps of the run.
	Region    base.Place `json:"region,omitzero"`
	Image     string     `json:"image"`
	Minutes   int        `json:"minutes"`
	Allowance float64    `json:"allowance_usd"`
	// Canary is evidence/summary.json of a passed persistence run with this image.
	Canary string `json:"canary"`
	// Staging is evidence/acme.json of a passed case staging with this image. Only the case
	// production needs it.
	Staging string `json:"staging,omitzero"`
	// Authority is only for the case renewal.
	Authority Authority `json:"authority,omitzero"`
	// Allow is the public IPv4 address of this computer. Only this address goes on the restricted list.
	Allow string `json:"allow"`
	// Publish must be "anycast". It has no default.
	Publish string `json:"publish"`
	// Witness is how many minutes the run waits for the second computer. With 0, the
	// result is "partial" at most.
	Witness int `json:"witness_minutes"`
	// WitnessKey is the public key of the second computer. Only the case production needs it.
	WitnessKey string `json:"witness_key,omitzero"`
	Help       Help   `json:"help"`
}

// Help has files with the help of the installed CLI for the two commands that the
// repository did not record.
type Help struct {
	Add    string `json:"add"`
	Remove string `json:"remove"`
}

// Load reads a specification. An unknown field is an error.
func Load(path string) (s Spec, err error) {
	text, err := readFile(path)
	if err != nil || json.Unmarshal(text, &s, json.RejectUnknownMembers(true)) != nil {
		return Spec{}, platform.Plain("the specification is not readable, or does not have the known form")
	}
	return s, nil
}

func readFile(path string) ([]byte, error) {
	// A pipe or a device could block without an end.
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a file")
	}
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

// persistence is the track that the tool reliability also has. It gives the name of the app, so the
// cleanup of that tool accepts the ledger too.
const persistence = "persistence"

const (
	maxMinutes   = 60
	maxAllowance = 5
)

// Config is the part of the specification that the ledger has. Its form never changes: tls cleanup
// and the case production-renewal read it, and this tool reads the one of a persistence run.
type Config struct {
	Track    string `json:"track"`
	Profile  string `json:"profile"`
	Image    string `json:"image"`
	Registry string `json:"registry"`
	// Region has all apps of the run.
	Region    base.Place `json:"region,omitzero"`
	Minutes   int        `json:"minutes"`
	Allowance float64    `json:"allowance_usd"`
	// Outside is only in older results. Nothing reads the value.
	Outside *float64 `json:"outside_usd,omitzero"`
}

func (s Spec) config() Config {
	return Config{Track: persistence, Profile: s.Profile, Image: s.Image, Registry: s.Registry, Region: s.Region, Minutes: s.Minutes, Allowance: s.Allowance}
}

// Check refuses a configuration that is not complete.
func (c Config) Check() error {
	switch {
	case c.Track != persistence:
		return platform.Plain("the ledger has a different track")
	case c.Minutes < 1 || c.Minutes > maxMinutes:
		return platform.Plain(fmt.Sprintf("the test needs a limit from 1 to %d minutes", maxMinutes))
	case !(c.Allowance > 0 && c.Allowance <= maxAllowance):
		return platform.Plain(fmt.Sprintf("the allowance must be above 0, and %d USD at most", maxAllowance))
	}
	if err := c.Region.Check(); err != nil {
		return err
	}
	return c.target(base.Resource{ID: "check", Name: "check"}).Check()
}

// target is the only correct app.
func (c Config) target(r base.Resource) platform.Target {
	return platform.Target{Profile: c.Profile, App: r.ID, Name: r.Name, Region: c.Region.Code(), Pod: r.Pod,
		Containers: []platform.TargetContainer{{Name: database, Image: c.Image, Registry: c.Registry}},
		Volume:     platform.TargetVolume{ID: r.Volume, Name: volumeName, GB: volumeGB}}
}

// Account is the profile of the CLI.
func (c Config) Account() string { return c.Profile }

// Parts has one app. The authority of the case renewal has its own ledger with the same form.
func (c Config) Parts() base.Parts {
	return base.Parts{Region: c.Region, App: persistence, Volume: volumeName}
}

// Check returns all problems. A simulation is no proof for a run on the platform.
func (s Spec) Check(class string) error {
	problems := []error{s.config().Check(), s.canary(class), s.Help.check()}
	add := func(text string) { problems = append(problems, platform.Plain(text)) }
	if !numberText.MatchString(s.Registry) {
		add("the registry needs its number from the account")
	}
	if a, err := netip.ParseAddr(s.Allow); err != nil || !witness.PublicIPv4(a) || a.String() != s.Allow {
		add("allow: give exactly one public IPv4 address, the one of this computer. A range is not permitted")
	}
	if s.Publish != anycast {
		add(`publish: the run opens a database port to the internet. Write "anycast" to accept this`)
	}
	if s.Witness < 0 || s.Witness > maxWitness || s.Witness > 0 && s.Witness+spare > s.Minutes {
		add(fmt.Sprintf("witness_minutes: use 0 to %d, and %d less than minutes", maxWitness, spare))
	}
	return errors.Join(problems...)
}

var numberText = regexp.MustCompile(`^[0-9]{1,18}\z`)

// check compares the options that the run uses with the help of the CLI.
func (h Help) check() error {
	var problems []error
	for _, x := range []struct {
		path, command string
		words         []string
	}{
		{h.Add, "apps endpoints add", []string{"--id", "--container", "--type", "--public-port", "--container-port", "--ssl", anycast}},
		{h.Remove, "apps endpoints remove", []string{"--id", "--force"}},
	} {
		text, err := readFile(x.path)
		if err != nil || !strings.HasPrefix(strings.TrimSpace(string(text)), "bunny "+x.command) {
			problems = append(problems, platform.Plain("help: there is no file with the help of bunny "+x.command))
			continue
		}
		words := strings.FieldsFunc(string(text), func(r rune) bool { return strings.ContainsRune(" \n\r\t,\"'[]()=:", r) })
		for _, w := range x.words {
			if !slices.Contains(words, w) {
				problems = append(problems, platform.Plain("help: bunny "+x.command+" does not have "+w))
			}
		}
	}
	return errors.Join(problems...)
}

// persistenceRun is the result of the tool reliability for one image. It has all fields, because an
// unknown one is refused.
type persistenceRun struct {
	Result    string               `json:"result"`
	Track     string               `json:"track"`
	Class     string               `json:"class"`
	Takeover  string               `json:"automatic_takeover"`
	Fencing   string               `json:"fencing"`
	Refusal   string               `json:"product_refusal"`
	Passed    []base.Step          `json:"passed_steps"`
	Failed    *base.Step           `json:"failed_step,omitzero"`
	NotProven []string             `json:"not_proven"`
	Cleanup   string               `json:"cleanup"`
	Problems  string               `json:"problems,omitempty"`
	Ledger    *base.Ledger[Config] `json:"ledger"`
	Ended     time.Time            `json:"ended_at"`
}

// canary accepts only a passed private run with exactly this image and this registry,
// whose cleanup was complete.
func (s Spec) canary(class string) error {
	var c persistenceRun
	text, err := readFile(s.Canary)
	if err != nil || json.Unmarshal(text, &c, json.RejectUnknownMembers(true)) != nil || c.Ledger == nil || c.Ledger.App == nil {
		return platform.Plain("canary: there is no result of a persistence run")
	}
	l := c.Ledger
	switch {
	case c.Class != class || l.Class != class:
		return platform.Plain("canary: a simulation and a real run must stay apart")
	case c.Track != persistence || l.Config.Track != persistence:
		return platform.Plain("canary: the result is not from a persistence run")
	case c.Result != "pass" || len(c.Passed) == 0 || c.Problems != "":
		return platform.Plain("canary: the persistence run did not pass")
	case c.Cleanup != "complete" || !l.Closed || l.App.State != base.Gone || l.App.ID == "" || l.App.Volume == "":
		return platform.Plain("canary: the persistence run has no complete cleanup")
	case l.Config.Image != s.Image || l.Config.Registry != s.Registry || l.Config.Profile != s.Profile:
		return platform.Plain("canary: the persistence run had a different image, registry, or profile")
	}
	return nil
}

// staged accepts only a passed case staging with exactly this image and this registry. The
// limits of the production directory are strict, so a problem must show before it.
func (s Spec) staged(class string) error {
	var c Summary
	text, err := readFile(s.Staging)
	if err != nil || json.Unmarshal(text, &c, json.RejectUnknownMembers(true)) != nil || c.Ledger == nil || c.Ledger.App == nil {
		return platform.Plain("staging: the case production needs the result of the case staging")
	}
	l := c.Ledger
	switch {
	case c.Class != class || l.Class != class:
		return platform.Plain("staging: a simulation and a real run must stay apart")
	case c.Case != Staging || c.Result != Pass || c.Problems != "":
		return platform.Plain("staging: the case staging did not pass")
	case c.Cleanup != "complete" || !l.Closed || l.App.State != base.Gone:
		return platform.Plain("staging: the case staging has no complete cleanup")
	case c.Image != s.Image || l.Config.Image != s.Image || l.Config.Registry != s.Registry || l.Config.Profile != s.Profile:
		return platform.Plain("staging: the case staging had a different image, registry, or profile")
	}
	return nil
}

// settings returns bunny.jsonc. A secret is only
// the name of a line in .env.
func (s Spec) settings(app, allow string, endpoints any) ([]byte, error) {
	return s.file(app, endpoints, map[string]any{"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD", "BACKUPS": "off", "ALLOWED_IPS": allow,
		"TLS_CERTIFICATE": "SECRET_TLS_CERTIFICATE", "TLS_KEY": "SECRET_TLS_KEY"})
}

func (s Spec) file(app string, endpoints any, env map[string]any) ([]byte, error) {
	type object = map[string]any
	containers := object{database: object{
		"image": s.Image, "registry": s.Registry, "endpoints": endpoints,
		"env":     env,
		"volumes": []object{{"name": volumeName, "mount": "/var/lib/postgresql", "size": volumeGB}},
	}}
	if env["TLS_AUTO_CERTIFICATE"] == "off" {
		containers[webContainer] = object{"image": webImage, "registry": s.Registry, "command": webCommand(app)}
	}
	return base.Settings(app, s.Region, containers)
}

// Plan returns the dry run as text. It starts nothing, writes nothing, and does not
// show the address of this computer.
func (s Spec) Plan() (string, error) {
	if err := s.Check(base.ClassPlatform); err != nil {
		return "", err
	}
	text, err := s.settings(base.NewLedger(s.config(), "RUN", base.ClassPlatform).App.Name, "ADDRESS_FROM_ALLOW", []string{})
	if err != nil {
		return "", err
	}
	second := fmt.Sprintf("The run waits %d minutes for the second computer.", s.Witness)
	if s.Witness == 0 {
		second = "NO SECOND COMPUTER: the result is \"partial\" at most."
	}
	return fmt.Sprintf("Dry run. Nothing starts, and nothing is saved. RUN is a random text.\n\n"+
		"1. Private app without an endpoint:\n%s\n\n2. Only after its proofs, PUBLIC:\nbunny %s\n\n%s\n\n"+
		"3. The certificate from files on the volume, a good change, and a wrong one.\n\n"+
		"Limits: %d minutes, then the cleanup. %.2f USD for this run.\n\nNot proven by a pass:\n- %s\n",
		text, strings.Join(addArgs("APP_ID", s.Profile), " "), second, s.Minutes, s.Allowance, strings.Join(NotProven, "\n- ")), nil
}
