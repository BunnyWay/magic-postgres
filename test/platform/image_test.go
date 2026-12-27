package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

type registry struct {
	manifest  string
	anonymous bool
	err       error
}

func (r registry) Manifest(context.Context, string) ([]byte, error) { return []byte(r.manifest), r.err }
func (r registry) Anonymous(context.Context, string) (bool, error)  { return r.anonymous, r.err }

const (
	single = `{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json", "config": {"digest": "sha256:1"}, "layers": [{"digest": "sha256:2"}]}`
	index  = `{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": [
		{"platform": {"os": "linux", "architecture": "amd64"}}, {"platform": {"os": "unknown", "architecture": "unknown"}}]}`
)

func TestCheckImage(t *testing.T) {
	at := func(repository, manifest string) string {
		return fmt.Sprintf("%s:v1@sha256:%x", repository, sha256.Sum256([]byte(manifest)))
	}
	name := func(manifest string) string { return at(Repository, manifest) }
	hub := func(manifest string) string { return at(PublicRepository, manifest) }
	for _, manifest := range []string{single, index} {
		for _, public := range []bool{false, true} {
			image := map[bool]string{false: name(manifest), true: hub(manifest)}[public]
			c, err := checkImage(t.Context(), registry{manifest: manifest, anonymous: public}, image, "test", day)
			if err != nil || c.Private == public || !strings.HasSuffix(image, ":v1@"+c.Digest) {
				t.Errorf("%s: %+v, %v", image, c, err)
			}
			if manifest == index && !slices.Equal(c.Platforms, []string{"linux/amd64"}) {
				t.Errorf("wrong platforms %q", c.Platforms)
			}
		}
	}
	for text, c := range map[string]struct {
		registry registry
		image    string
	}{
		"other content":         {registry{manifest: single + " "}, name(single)},
		"public":                {registry{manifest: single, anonymous: true}, name(single)},
		"login on Docker Hub":   {registry{manifest: single}, hub(single)},
		"other on Docker Hub":   {registry{manifest: single + " ", anonymous: true}, hub(single)},
		"no answer, Docker Hub": {registry{manifest: single, anonymous: true, err: errors.New("password=x")}, hub(single)},
		"other repository":      {registry{manifest: single, anonymous: true}, at("bunnyway/other", single)},
		"registry is down":      {registry{manifest: single, err: errors.New("password=x")}, name(single)},
		"tag":                   {registry{manifest: single}, Repository + ":latest"},
		"no manifest":           {registry{manifest: `{}`}, name(`{}`)},
		"index is empty":        {registry{manifest: strings.ReplaceAll(index, "linux", "unknown")}, name(strings.ReplaceAll(index, "linux", "unknown"))},
		"no layer":              {registry{manifest: strings.Replace(single, `{"digest": "sha256:2"}`, "", 1)}, name(strings.Replace(single, `{"digest": "sha256:2"}`, "", 1))},
		"too large":             {registry{manifest: single + strings.Repeat(" ", 5<<20)}, name(single + strings.Repeat(" ", 5<<20))},
	} {
		if _, err := checkImage(t.Context(), c.registry, c.image, "test", day); err == nil {
			t.Errorf("%s: no error", text)
		} else if strings.Contains(err.Error(), "password") {
			t.Errorf("%s: the error has the text of the registry", text)
		}
	}
}

// TestShown has names that Magic Containers showed after a deploy with the name before them.
func TestShown(t *testing.T) {
	const digest = "@sha256:0123"
	for image, want := range map[string]string{
		PublicRepository + ":19.0-v1.rc1": "bunnyway/magic-postgres",
		Repository + ":19.0-v1":           "bunnyway/magic-postgres-candidate",
		"pgvector/pgvector:pg19-trixie":   "pgvector/pgvector",
		"postgres:19-trixie":              "library/postgres",
	} {
		if got := Shown(image + digest); got != want+digest {
			t.Errorf("%s: got %s", image, got)
		}
	}
}
