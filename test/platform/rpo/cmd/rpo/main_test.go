package main

import (
	"strings"
	"testing"
)

func TestCodes(t *testing.T) {
	for name, x := range map[string]struct {
		args []string
		code int
		text string
	}{
		"nothing":        {nil, 2, "rpo check"},
		"unknown":        {[]string{"run"}, 2, "rpo check"},
		"no folder":      {[]string{"check"}, 2, "rpo check"},
		"extra folder":   {[]string{"blockers", "-dir", "x"}, 2, "rpo check"},
		"blockers":       {[]string{"blockers"}, 3, "The abrupt end"},
		"missing folder": {[]string{"check", "-dir", t.TempDir()}, 1, "spec.json"},
	} {
		var out strings.Builder
		if code := run(x.args, &out, &out); code != x.code || !strings.Contains(out.String(), x.text) {
			t.Errorf("%s: %d %q", name, code, out.String())
		}
	}
}
