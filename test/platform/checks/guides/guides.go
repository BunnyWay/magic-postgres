// Package guides has the sum of the texts with the commands for a customer.
package guides

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// removed is a page that only older checkouts have. Their sum stays the same, so their results
// stay valid.
const removed = "docs/docker-hub.md"

// Sum is the SHA-256 of all files that the commands come from or use. A result counts only for
// the same text.
func Sum(repo string) (string, error) {
	h := sha256.New()
	for _, name := range []string{"README.md", "docs/magic-containers.md", removed, "templates/check.sh", "templates/sidecar/app.template.jsonc", "templates/sidecar/env.template",
		"templates/standalone/app.template.jsonc", "templates/standalone/env.template", "templates/standalone/external.template.jsonc"} {
		text, err := os.ReadFile(filepath.Join(repo, name))
		if name == removed && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s %d\n%s", name, len(text), text)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
