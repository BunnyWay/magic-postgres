package platform

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// These values are from the folder templates. The CLI accepts them in a dry run.
const (
	configVersion = "2026-05-11"
	volumeName    = "postgres-data"
	volumeMount   = "/var/lib/postgresql"
	postgresPort  = 5432
	checkPort     = 80 // for the certificate
)

var guarded = regexp.MustCompile(`"app"\s*:\s*\{\s*"name"\s*:\s*"[^"]+"`)

// NameFirst tells if the guard of the test host accepts a bunny.jsonc. It ends
// `apps deploy` with GuardCode if the name is not the first field of the app.
func NameFirst(settings []byte) bool { return guarded.Match(settings) }

// GuardCode is the exit code of the guard.
const GuardCode = 77

// config is a bunny.jsonc with only the fields that the templates use.
type config struct {
	Version string `json:"version"`
	App     struct {
		Name    string   `json:"name"`
		Regions []string `json:"regions"`
		Scaling struct {
			Min int `json:"min"`
			Max int `json:"max"`
		} `json:"scaling"`
		Containers map[string]configContainer `json:"containers"`
	} `json:"app"`
}

type configContainer struct {
	Image     string            `json:"image"`
	Registry  string            `json:"registry"`
	Env       map[string]string `json:"env"`
	Endpoints []configEndpoint  `json:"endpoints"`
	Volumes   []configVolume    `json:"volumes"`
}

type configVolume struct {
	Name  string `json:"name"`
	Mount string `json:"mount"`
	Size  int64  `json:"size"` // whole GB
}

type configEndpoint struct {
	Type  string       `json:"type"`
	Ports []configPort `json:"ports"`
}

type configPort struct {
	Public    int `json:"public"`
	Container int `json:"container"`
}

var (
	pinned     = regexp.MustCompile(`^[^@\s]+/[^@/:\s]+:[^@/:\s]+@sha256:[0-9a-f]{64}\z`)
	secretName = regexp.MustCompile(`^SECRET_[A-Z0-9_]+\z`)
	secretKey  = regexp.MustCompile(`(PASSWORD|PASSPHRASE|TOKEN|_KEY|TLS_CERTIFICATE|DATABASE_URL)\z`)
	comment    = regexp.MustCompile(`(?m)^[ \t]*//.*$`)
	everybody  = regexp.MustCompile(`/0+(\D|\z)`)
)

// CheckConfig compares a completed template with the plan of an app. The CLI
// takes the name, the size, and the image from this file, so a different file
// makes resources that the run does not know. It saves nothing, and an error
// never shows a value from the file.
func (s *Session) CheckConfig(name string, text []byte) error {
	r, err := s.Read()
	if err != nil {
		return err
	}
	return r.checkConfig(name, text)
}

func (r *Run) checkConfig(name string, text []byte) error {
	if e := r.find(App, name); e == nil || e.State != Planned {
		return errors.New("config: the app has no open plan")
	}
	var c config
	// Like templates/check.sh, this accepts only comments on their own lines.
	if err := Decode(comment.ReplaceAll(text, nil), &c); err != nil {
		return fmt.Errorf("config: the file does not have the form of a template%s", place(err))
	}
	if problems := r.configProblems(name, c, strings.Contains(string(comment.ReplaceAll(text, nil)), "REPLACE_")); len(problems) > 0 {
		return fmt.Errorf("config: the file does not fit the plan:\n- %s", strings.Join(problems, "\n- "))
	}
	return nil
}

// place returns the position of an error, without the text of the file.
func place(err error) string {
	if e, ok := errors.AsType[*json.SemanticError](err); ok && e.JSONPointer != "" {
		return fmt.Sprintf(", see %s", e.JSONPointer)
	}
	if e, ok := errors.AsType[*jsontext.SyntacticError](err); ok && e.JSONPointer != "" {
		return fmt.Sprintf(", see %s", e.JSONPointer)
	}
	return ""
}

func (r *Run) configProblems(name string, c config, placeholder bool) (problems []string) {
	need := func(ok bool, format string, args ...any) {
		if !ok {
			problems = append(problems, fmt.Sprintf(format, args...))
		}
	}
	a, db := c.App, c.App.Containers[container]
	need(!placeholder, "a value REPLACE_... is left")
	need(c.Version == configVersion, "version: use %s", configVersion)
	need(a.Name == name, "name: use the name from the plan")
	need(slices.Equal(a.Regions, []string{r.Spec.Region}), "regions: use only the region of the specification")
	need(a.Scaling.Min == 1 && a.Scaling.Max == 1, "scaling: use exactly one instance. Each other one has its own empty volume")
	count := 1
	if r.Spec.Template == Sidecar {
		count = 2
	}
	need(len(a.Containers) == count, "containers: this template has exactly %d", count)
	need(db.Image == r.Spec.Image, "%s: image: use the image of the specification", container)
	// The budget is for one volume of this size.
	want := configVolume{volumeName, volumeMount, int64(r.Spec.Volume / 1e9)}
	need(slices.Equal(db.Volumes, []configVolume{want}), "%s: volume: use only %s at %s, with %d GB", container, want.Name, want.Mount, want.Size)

	for _, key := range []string{"POSTGRES_PASSWORD", "BACKUP_PASSPHRASE", "S3_SECRET_KEY"} {
		need(db.Env[key] != "", "%s: %s is not set", container, key)
	}
	owned := slices.ContainsFunc(r.Entries, func(e *Entry) bool {
		return e.Kind == Zone && e.State == Owned && e.Name == db.Env["S3_BUCKET"]
	})
	need(owned, "%s: S3_BUCKET is not a zone of this run", container)

	for id, x := range a.Containers {
		if id != container {
			id = "other container"
			need(len(x.Volumes) == 0, "%s: a volume is not planned", id)
			need(len(x.Endpoints) == 0, "%s: a public port is not planned", id)
		}
		need(pinned.MatchString(x.Image), "%s: image: use NAME:TAG@sha256:DIGEST", id)
		need(word.MatchString(x.Registry), "%s: registry: use its ID from the account", id)
		for key, value := range x.Env {
			if secretKey.MatchString(key) {
				need(secretName.MatchString(value), "%s: %s: use a name SECRET_..., and never the secret", id, key)
			} else {
				need(!secret.MatchString(value), "%s: a value in env looks like a secret", id)
			}
		}
	}

	if r.Spec.Template != Standalone {
		need(len(db.Endpoints) == 0, "%s: a public port is not planned for this template", container)
		return problems
	}
	open := len(db.Endpoints) == 1 && db.Endpoints[0].Type == "anycast" &&
		slices.Equal(db.Endpoints[0].Ports, []configPort{{postgresPort, postgresPort}, {checkPort, checkPort}})
	need(open, "%s: this template has exactly two public ports, %d and %d", container, postgresPort, checkPort)
	need(db.Env["ALLOWED_IPS"] != "", "%s: the port is public, so ALLOWED_IPS is necessary", container)
	need(!everybody.MatchString(db.Env["ALLOWED_IPS"]), "%s: ALLOWED_IPS must not permit everybody", container)
	return problems
}

// checkFile is the gate before a creation. It returns what the entry keeps of
// the file. Only a simulation can create an app without one.
func (r *Run) checkFile(kind Kind, name string, file []byte) (string, error) {
	switch {
	case kind != App && len(file) > 0:
		return "", errors.New("config: only an app has a file")
	case kind != App:
		return "", nil
	case len(file) == 0 && r.Simulated:
		return "SIMULATED, nobody checked a file", nil
	case len(file) == 0:
		return "", errors.New("config: the creation of an app needs the completed template")
	}
	if err := r.checkConfig(name, file); err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(file)), nil
}
