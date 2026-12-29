// Package docs compares the guides with the program.
package docs

import (
	"os"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// TestCodes finds each code in the lists of the guide, with its level.
func TestCodes(t *testing.T) {
	guide, err := os.ReadFile("../../docs/log-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range message.All {
		if !strings.Contains(string(guide), "\n| `"+m.Code+"` | "+string(m.Level)+" | ") {
			t.Errorf("docs/log-codes.md does not have %s with the level %s", m.Code, m.Level)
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
