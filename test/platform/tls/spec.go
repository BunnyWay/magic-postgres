// Package tls tests public TLS and ALLOWED_IPS on Magic Containers with one
// disposable app. The app starts private. Only after its proofs, and with an explicit
// choice, port 5432 gets one Anycast address. README.md has the commands, the missing
// inputs, and what a pass does not prove.
package tls

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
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
	// Allow is the public IPv4 address of this computer. It is the complete list, and
	// nothing changes it during the run.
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

// config is the part that the package reliability knows. Its track gives the name of
// the app, so its cleanup accepts the ledger.
func (s Spec) config() reliability.Config {
	return reliability.Config{Track: reliability.Persistence, Profile: s.Profile, Image: s.Image, Registry: s.Registry, Region: s.Region,
		Minutes: s.Minutes, Allowance: s.Allowance}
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
		add(`publish: the run opens port 5432 to the internet. Write "anycast" to accept this`)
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

// canary accepts only a passed private run with exactly this image and this registry,
// whose cleanup was complete.
func (s Spec) canary(class string) error {
	var c reliability.Summary
	text, err := readFile(s.Canary)
	if err != nil || json.Unmarshal(text, &c, json.RejectUnknownMembers(true)) != nil || c.Ledger == nil || c.Ledger.App == nil {
		return platform.Plain("canary: there is no result of a persistence run")
	}
	l := c.Ledger
	switch {
	case c.Class != class || l.Class != class:
		return platform.Plain("canary: a simulation and a real run must stay apart")
	case c.Track != reliability.Persistence || l.Config.Track != reliability.Persistence:
		return platform.Plain("canary: the result is not from a persistence run")
	case c.Result != "pass" || len(c.Passed) == 0 || c.Problems != "":
		return platform.Plain("canary: the persistence run did not pass")
	case c.Cleanup != "complete" || !l.Closed || l.App.State != reliability.Gone || l.App.ID == "" || l.App.Volume == "":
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
	case c.Cleanup != "complete" || !l.Closed || l.App.State != reliability.Gone:
		return platform.Plain("staging: the case staging has no complete cleanup")
	case c.Image != s.Image || l.Config.Image != s.Image || l.Config.Registry != s.Registry || l.Config.Profile != s.Profile:
		return platform.Plain("staging: the case staging had a different image, registry, or profile")
	}
	return nil
}

// settings returns bunny.jsonc. The app starts without an endpoint. A secret is only
// the name of a line in .env.
func (s Spec) settings(app, allow string) ([]byte, error) {
	return s.file(app, []string{}, map[string]any{"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD", "BACKUPS": "off", "ALLOWED_IPS": allow,
		"TLS_CERTIFICATE": "SECRET_TLS_CERTIFICATE", "TLS_KEY": "SECRET_TLS_KEY"})
}

func (s Spec) file(app string, endpoints any, env map[string]any) ([]byte, error) {
	type object = map[string]any
	// The guard of the test host reads the name, and wants it as the first field.
	type first struct {
		Name       string   `json:"name"`
		Regions    []string `json:"regions"`
		Scaling    object   `json:"scaling"`
		Containers object   `json:"containers"`
	}
	return json.Marshal(object{"version": "2026-05-11", "app": first{app, []string{s.Region.Code()},
		object{"min": 1, "max": 1}, object{database: object{
			"image": s.Image, "registry": s.Registry, "endpoints": endpoints,
			"env":     env,
			"volumes": []object{{"name": volumeName, "mount": "/var/lib/postgresql", "size": volumeGB}},
		}}}}, jsontext.WithIndent("  "), json.Deterministic(true))
}

// Plan returns the dry run as text. It starts nothing, writes nothing, and does not
// show the address of this computer.
func (s Spec) Plan() (string, error) {
	if err := s.Check(reliability.ClassPlatform); err != nil {
		return "", err
	}
	if _, err := s.Region.New(); err != nil {
		return "", err
	}
	text, err := s.settings(appName("RUN"), "ADDRESS_FROM_ALLOW")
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

func appName(run string) string { return "mpg-rel-" + run + "-" + string(reliability.Persistence) }
