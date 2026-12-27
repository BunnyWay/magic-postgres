package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Registry reads the package of the image. For the private one, an implementation uses a
// login that can only read, and never puts it into an error.
type Registry interface {
	// Manifest returns the exact bytes that the registry has for the digest, and
	// not for the tag.
	Manifest(ctx context.Context, image string) ([]byte, error)
	// Anonymous tells if a reader without a login gets the manifest of the digest. An
	// unclear answer is an error.
	Anonymous(ctx context.Context, image string) (bool, error)
}

// ImageCheck is what the registry really has.
type ImageCheck struct {
	At time.Time `json:"at"`
	// Digest is the sum of the manifest that we read, and not the wanted one.
	Digest    string   `json:"digest"`
	Platforms []string `json:"platforms,omitempty"`
	// Private tells that a reader without a login was refused. It must be false for the
	// image on Docker Hub, and true for the older ones.
	Private bool   `json:"private"`
	Source  string `json:"source"`
}

const maxManifest = 4 << 20

var (
	indexTypes    = []string{"application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json"}
	manifestTypes = []string{"application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json"}
)

// checkImage reads the manifest, and compares its sum with the digest.
func checkImage(ctx context.Context, r Registry, image, source string, now time.Time) (ImageCheck, error) {
	var none ImageCheck
	want := Spec{Image: image}.Digest()
	if want == "" {
		return none, fmt.Errorf("image: use %s", ImageForm)
	}
	public, err := r.Anonymous(ctx, image)
	switch {
	case err != nil:
		return none, errors.New("image: the registry does not say if the package is private")
	case public && !Public(image):
		return none, errors.New("image: the package is public. Stop, and see docs/maintainers/publishing.md")
	case !public && Public(image):
		return none, errors.New("image: a reader without a login does not get the image from Docker Hub")
	}
	text, err := r.Manifest(ctx, image)
	if err != nil {
		return none, errors.New("image: the registry does not give the manifest")
	}
	if len(text) > maxManifest {
		return none, errors.New("image: the manifest is too large")
	}
	c := ImageCheck{At: now, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(text)), Private: !public, Source: source}
	if c.Digest != want {
		return none, fmt.Errorf("image: the manifest has the digest %s, and not %s", c.Digest, want)
	}

	var m struct {
		MediaType string            `json:"mediaType"`
		Config    *struct{}         `json:"config"`
		Layers    []json.RawMessage `json:"layers"`
		Manifests []struct {
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(text, &m); err != nil {
		return none, errors.New("image: the manifest is not JSON")
	}
	switch {
	case slices.Contains(manifestTypes, m.MediaType) && m.Config != nil && len(m.Layers) > 0:
		return c, nil
	case slices.Contains(indexTypes, m.MediaType):
		for _, p := range m.Manifests {
			// An attestation has the platform "unknown".
			if name := p.Platform.OS + "/" + p.Platform.Architecture; !strings.Contains(name, "unknown") && name != "/" {
				c.Platforms = append(c.Platforms, name)
			}
		}
		if len(c.Platforms) > 0 {
			return c, nil
		}
	}
	return none, errors.New("image: this is not the manifest of an image")
}
