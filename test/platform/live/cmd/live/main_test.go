package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

func TestCodes(t *testing.T) {
	root, commit := filepath.Join(t.TempDir(), "root"), strings.Repeat("1", 40)
	image := platform.Repository + ":candidate-" + commit + "-1@sha256:" + strings.Repeat("ab", 32)
	with := func(command string, more ...string) []string {
		return append([]string{command, "-image", image, "-previous", platform.Repository + ":old@sha256:" + strings.Repeat("cd", 32),
			"-commit", commit, "-root", root, "-spent-usd", "100", "-limit-usd", "100"}, more...)
	}
	for name, x := range map[string]struct {
		args []string
		code int
		text string
	}{
		"nothing":           {nil, 2, "live plan"},
		"unknown":           {[]string{"start"}, 2, "live plan"},
		"extra word":        {with("plan", "x"), 2, ""},
		"plan":              {with("plan"), 0, "Starts nothing"},
		"plan of one":       {with("plan", "-only", "tls"), 0, "| tls/outside |"},
		"no such test":      {with("plan", "-only", "x"), 1, "no test has the name"},
		"no digest":         {with("run", "-image", platform.Repository+":v1"), 1, "DIGEST"},
		"other commit":      {with("run", "-commit", strings.Repeat("2", 40)), 1, "different commit"},
		"unknown cost":      {with("run", "-spent-usd", "-1"), 1, "must be known"},
		"no production":     {with("run", "-accept-production-terms"), 2, "live plan"},
		"no results":        {with("table"), 3, "verdict=open"},
		"record, no run":    {with("record", "-result", "pass"), 1, "needs -only"},
		"record, no option": {with("table", "-result", "pass"), 2, "live plan"},
	} {
		var out strings.Builder
		if code := run(x.args, &out, &out); code != x.code || !strings.Contains(out.String(), x.text) {
			t.Errorf("%s: %d %q", name, code, out.String())
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Error("a command that starts nothing made the root folder")
	}
}
