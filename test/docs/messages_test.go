// Package docs compares the guides with the program.
package docs

import (
	"os"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// TestStartCodes finds each code of a start in the list of the guide, with its
// level. The other groups do not have such a test yet.
func TestStartCodes(t *testing.T) {
	guide, err := os.ReadFile("../../docs/messages.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range message.All {
		if strings.HasPrefix(m.Code, "MP2") && !strings.Contains(string(guide), "\n| `"+m.Code+"` | "+string(m.Level)+" | ") {
			t.Errorf("docs/messages.md does not have %s with the level %s", m.Code, m.Level)
		}
	}
}

// TestOldClaims finds texts from before the check of the sort order.
func TestOldClaims(t *testing.T) {
	for _, name := range []string{"README.md", "docs/official-image.md"} {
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
