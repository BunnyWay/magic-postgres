// Package guides has the sum of the texts with the commands for a customer.
package guides

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

// Sum is the SHA-256 of all files that the commands come from or use. A result counts only for
// the same text.
func Sum(repo string) (string, error) {
	h := sha256.New()
	for _, name := range []string{"README.md", "docs/magic-containers.md", "docs/docker-hub.md", "templates/check.sh", "templates/sidecar/app.template.jsonc", "templates/sidecar/env.template",
		"templates/standalone/app.template.jsonc", "templates/standalone/env.template", "templates/standalone/external.template.jsonc"} {
		text, err := os.ReadFile(filepath.Join(repo, name))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s %d\n%s", name, len(text), text)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
