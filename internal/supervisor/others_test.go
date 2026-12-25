package supervisor

import (
	"strings"
	"testing"
)

func TestListedIsBounded(t *testing.T) {
	if got := listed([]string{"a", "b"}); got != "The other backup IDs are a, b." {
		t.Error(got)
	}
	got := listed(strings.Split(strings.Repeat("a,", shownOthers+2)+"last", ","))
	if strings.Contains(got, "last") || !strings.HasSuffix(got, ", and 3 more.") {
		t.Error(got)
	}
}
