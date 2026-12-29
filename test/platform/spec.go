// Package platform is the form of the Bunny CLI for the live tests: its commands, its
// answers, the exact comparison of an app, and the rule for the image. It starts no
// program, and it does not need the package scale. README.md has the facts about the
// CLI.
package platform

import (
	"regexp"
	"strings"
)

const (
	// RoundLimit is the most that one complete round of live tests can cost, in USD.
	// The command live compares the sum of a round with it, and each run its own cost.
	// The package scale has the same limit. A test in each package fixes it.
	RoundLimit = 1000

	// PublicRepository is on Docker Hub. A run accepts an image from this place only, and a reader
	// without a login must get it.
	PublicRepository = "bunnyway/magic-postgres"
	// ImageForm is the name of an image, for an error.
	ImageForm = PublicRepository + ":TAG@sha256:DIGEST"

	// MinVolume and MaxVolume are the limits of the CLI, in whole GB. See the
	// folder templates.
	MinVolume = 1
	MaxVolume = 100

	// GuardCode is the exit code of the guard. See NameFirst.
	GuardCode = 77
)

// Spec has the values that the commands of a run need. It has no field for a secret or
// for a command. A command checks only the values that it uses.
type Spec struct {
	// Profile is the profile of the Bunny CLI. It has no default.
	Profile       string
	Region        string
	StorageRegion string
	StorageTier   string
	Image         string
}

var (
	// word is a value that can be an argument of the CLI. It never starts with a
	// hyphen, so it is never an option.
	word = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}\z`)
	// imageName has a tag too, because the CLI always sends one. Only the digest
	// selects the image.
	imageName = regexp.MustCompile(`^` + PublicRepository + `:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}@(sha256:[0-9a-f]{64})\z`)
	pinned    = regexp.MustCompile(`^[^@\s]+/[^@/:\s]+:[^@/:\s]+@sha256:[0-9a-f]{64}\z`)
	guarded   = regexp.MustCompile(`"app"\s*:\s*\{\s*"name"\s*:\s*"[^"]+"`)
)

// IsWord tells if a value can be an argument of the CLI: a name or an ID, and never an option.
func IsWord(s string) bool { return word.MatchString(s) }

// NameFirst tells if the guard of the test host accepts a bunny.jsonc. It ends
// `apps deploy` with GuardCode if the name is not the first field of the app.
func NameFirst(settings []byte) bool { return guarded.Match(settings) }

// Digest returns the digest of the image, or nothing if the name is wrong.
func (s Spec) Digest() string {
	if m := imageName.FindStringSubmatch(s.Image); m != nil {
		return m[1]
	}
	return ""
}

// Elsewhere tells if a complete name of an image is from a different place than PublicRepository. The
// runs from before Docker Hub have one. For a name without a tag or a digest, it is false.
func Elsewhere(image string) bool {
	return pinned.MatchString(image) && !strings.HasPrefix(image, PublicRepository+":")
}

// Shown is the name that the platform shows for an image: without the host and the tag. An
// official image of Docker Hub gets the owner library. The registry ID tells the host.
func Shown(image string) string {
	name, digest, _ := strings.Cut(image, "@")
	if host, rest, _ := strings.Cut(name, "/"); rest != "" && strings.ContainsAny(host, ".:") {
		name = rest
	}
	if name, _, _ = strings.Cut(name, ":"); !strings.Contains(name, "/") {
		name = "library/" + name
	}
	return name + "@" + digest
}
