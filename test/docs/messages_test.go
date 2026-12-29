// Package docs compares the guides with the program.
package docs

import (
	"os"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// TestCodes checks the log tables against the message catalogue in both directions.
func TestCodes(t *testing.T) {
	guide, err := os.ReadFile("../../docs/log-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(guide)
	known := map[string]bool{}
	for _, m := range message.All {
		known[m.Code] = true
		if !strings.Contains(text, "\n| `"+m.Code+"` | "+string(m.Level)+" | ") {
			t.Errorf("docs/log-codes.md does not have %s with the level %s", m.Code, m.Level)
		}
	}
	for line := range strings.Lines(text) {
		row, ok := strings.CutPrefix(line, "|")
		if !ok {
			continue
		}
		cell, _, _ := strings.Cut(row, "|")
		code := strings.Trim(cell, " \t`")
		if strings.HasPrefix(code, "MP") && !known[code] {
			t.Errorf("docs/log-codes.md lists an unknown code %s", code)
		}
	}
}

// TestOldClaims finds texts from before the check of the sort order.
func TestOldClaims(t *testing.T) {
	for _, name := range []string{"README.md", "docs/magic-containers-optimizations.md"} {
		text, err := os.ReadFile("../../" + name)
		if err != nil {
			t.Fatal(err)
		}
		for _, claim := range []string{"The image does not check this", "The image cannot find or repair this yet"} {
			if strings.Contains(string(text), claim) {
				t.Errorf("%s still says %q", name, claim)
			}
		}
	}
}
