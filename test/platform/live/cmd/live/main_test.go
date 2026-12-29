package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

func TestCodes(t *testing.T) {
	home := t.TempDir()
	root, commit := filepath.Join(home, "root"), strings.Repeat("1", 40)
	image := platform.PublicRepository + ":19.0-v2.rc1@sha256:" + strings.Repeat("ab", 32)
	with := func(command string, more ...string) []string {
		return append([]string{command, "-image", image, "-previous", platform.PublicRepository + ":19.0-v1@sha256:" + strings.Repeat("cd", 32),
			"-cli", filepath.Join(home, "bunny"), "-home", home, "-commit", commit, "-root", root,
			"-profile", "test", "-registry", "7", "-public-registry", "7", "-restore-80gb", "no: Same product."}, more...)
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
		"reason":            {with("plan"), 0, "Restore of 80 GB: **no**. Reason: Same product."},
		"no reason":         {with("plan", "-restore-80gb", "yes: "), 2, "with a reason"},
		"no yes or no":      {with("plan", "-restore-80gb", "Same product."), 2, "with a reason"},
		"plan of one":       {with("plan", "-only", "tls"), 0, "| tls/outside |"},
		"no such test":      {with("plan", "-only", "x"), 1, "no test has the name"},
		"no digest":         {with("run", "-image", platform.PublicRepository+":19.0-v2.rc1"), 1, "DIGEST"},
		"no profile":        {with("run", "-profile", ""), 1, "the profile needs a name"},
		"no registry":       {with("run", "-registry", "docker"), 1, "each registry a number"},
		"other previous":    {with("run", "-previous", "registry.example/"+image), 1, "DIGEST"},
		"no previous":       {with("run", "-previous", ""), 1, "Give it with -previous"},
		"plan without it":   {with("plan", "-previous", "", "-only", "quick-start"), 0, "| quick-start/readme |"},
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

func TestReleaseAndLongRuns(t *testing.T) {
	args := []string{"plan", "-image", platform.PublicRepository + ":19.0-v2.rc1@sha256:" + strings.Repeat("ab", 32),
		"-previous", platform.PublicRepository + ":19.0-v1@sha256:" + strings.Repeat("cd", 32),
		"-commit", strings.Repeat("1", 40), "-root", t.TempDir(), "-profile", "test", "-registry", "7", "-public-registry", "7"}
	for _, tc := range []struct {
		options []string
		want    []string
	}{
		{nil, []string{"basic/guard", "restore-size/2gb"}},
		{[]string{"-only", "restore-size"}, []string{"basic/guard", "restore-size/2gb"}},
		{[]string{"-only", "soak/24h"}, []string{"soak/24h"}},
		{[]string{"-only", "restore-size/10gb"}, []string{"restore-size/2gb", "restore-size/10gb"}},
		{[]string{"-only", "restore-size/80gb", "-restore-80gb", "yes: WAL changed."}, []string{"restore-size/2gb", "restore-size/80gb"}},
	} {
		for _, command := range []string{"plan", "table"} {
			args[0] = command
			var out strings.Builder
			code := run(append(args, tc.options...), &out, &out)
			if command == "plan" && code != 0 || command == "table" && code != 3 {
				t.Fatalf("%s %v: %d %s", command, tc.options, code, out.String())
			}
			for _, key := range []string{"basic/guard", "restore-size/2gb", "restore-size/10gb", "restore-size/80gb", "soak/24h"} {
				want := slices.Contains(tc.want, key) && !(command == "plan" && len(tc.options) > 0 && key == "basic/guard")
				if strings.Contains(out.String(), "| "+key+" |") != want {
					t.Errorf("%s %v: %s present, want %t", command, tc.options, key, want)
				}
			}
		}
	}
}
