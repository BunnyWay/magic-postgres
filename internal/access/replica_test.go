package access

import (
	"strings"
	"testing"
)

// TestWithout: Postgres takes the first rule that fits, so the refusal is first.
func TestWithout(t *testing.T) {
	got := Without("copy", Pod)
	if !strings.HasPrefix(got, "local all copy reject\nhost all copy all reject\n") || !strings.HasSuffix(got, Pod) {
		t.Errorf("the rules are %q", got)
	}
}
