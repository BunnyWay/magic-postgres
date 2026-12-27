package plan

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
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
	name := func(manifest string) string { return at(platform.PublicRepository, manifest) }
	for _, manifest := range []string{single, index} {
		image := name(manifest)
		c, err := checkImage(t.Context(), registry{manifest: manifest, anonymous: true}, image, "test", day)
		if err != nil || !strings.HasSuffix(image, ":v1@"+c.Digest) {
			t.Errorf("%s: %+v, %v", image, c, err)
		}
		if manifest == index && !slices.Equal(c.Platforms, []string{"linux/amd64"}) {
			t.Errorf("wrong platforms %q", c.Platforms)
		}
	}
	for text, c := range map[string]struct {
		registry registry
		image    string
	}{
		"other content":    {registry{manifest: single + " ", anonymous: true}, name(single)},
		"login":            {registry{manifest: single}, name(single)},
		"other repository": {registry{manifest: single, anonymous: true}, at("bunnyway/other", single)},
		"registry is down": {registry{manifest: single, anonymous: true, err: errors.New("password=x")}, name(single)},
		"tag":              {registry{manifest: single, anonymous: true}, platform.PublicRepository + ":latest"},
		"no manifest":      {registry{manifest: `{}`, anonymous: true}, name(`{}`)},
		"index is empty":   {registry{manifest: strings.ReplaceAll(index, "linux", "unknown"), anonymous: true}, name(strings.ReplaceAll(index, "linux", "unknown"))},
		"no layer":         {registry{manifest: strings.Replace(single, `{"digest": "sha256:2"}`, "", 1), anonymous: true}, name(strings.Replace(single, `{"digest": "sha256:2"}`, "", 1))},
		"too large":        {registry{manifest: single + strings.Repeat(" ", 5<<20), anonymous: true}, name(single + strings.Repeat(" ", 5<<20))},
	} {
		if _, err := checkImage(t.Context(), c.registry, c.image, "test", day); err == nil {
			t.Errorf("%s: no error", text)
		} else if strings.Contains(err.Error(), "password") {
			t.Errorf("%s: the error has the text of the registry", text)
		}
	}
}
