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
	"strings"
)

// removed is a page that only older checkouts have. Their sum stays the same, so their results
// stay valid.
const removed = "docs/docker-hub.md"

// inputs skips prose only in sections outside the walkthrough. Preserve code,
// inline settings and tables even there. Include unknown sections in full.
func inputs(text string) string {
	var out strings.Builder
	var narrative bool
	var fence string
	for line := range strings.SplitAfterSeq(text, "\n") {
		s := strings.TrimSpace(line)
		if fence != "" {
			out.WriteString(line)
			if s == fence {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(s, "```") || strings.HasPrefix(s, "~~~") {
			fence = strings.TrimRightFunc(s, func(r rune) bool { return r != rune(s[0]) })
		} else if strings.HasPrefix(s, "#") {
			switch s {
			case "## Features", "## Roadmap", "### A public endpoint for your app":
				narrative = true
			default:
				narrative = false
			}
		} else if narrative && !strings.ContainsAny(line, "`|=*<>") && !strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "\t") {
			continue
		}
		out.WriteString(line)
	}
	return out.String()
}

// Sum identifies the functional inputs. Preserve the legacy format for older
// checkouts with a separate Docker Hub guide.
func Sum(repo string) (string, error) {
	h := sha256.New()
	_, missing := os.Stat(filepath.Join(repo, removed))
	for _, name := range []string{"README.md", "docs/magic-containers.md", removed, "templates/check.sh", "templates/sidecar/app.template.jsonc", "templates/sidecar/env.template",
		"templates/standalone/app.template.jsonc", "templates/standalone/env.template", "templates/standalone/external.template.jsonc"} {
		text, err := os.ReadFile(filepath.Join(repo, name))
		if name == removed && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if errors.Is(missing, fs.ErrNotExist) && (name == "README.md" || name == "docs/magic-containers.md") {
			text = []byte(inputs(string(text)))
		}
		fmt.Fprintf(h, "%s %d\n%s", name, len(text), text)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
