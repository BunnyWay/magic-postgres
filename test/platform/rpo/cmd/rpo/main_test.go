package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

func TestCodes(t *testing.T) {
	image := platform.PublicRepository + ":v1@sha256:" + strings.Repeat("ab", 32)
	region, unlisted := string(platform.Regions[0].Apps), fmt.Sprintf("must be one of %v", platform.RegionNames())
	spec := []string{"-profile", "p", "-registry", "42", "-image", image, "-allowance-usd", "5", "-region", region}
	with := func(command string, more ...string) []string {
		return append(append([]string{command}, spec...), more...)
	}
	created := filepath.Join(t.TempDir(), "run")
	for name, x := range map[string]struct {
		args []string
		code int
		text string
	}{
		"nothing":         {nil, 2, "rpo check"},
		"unknown":         {[]string{"start"}, 2, "rpo check"},
		"no folder":       {[]string{"check"}, 2, "rpo check"},
		"extra folder":    {[]string{"blockers", "-dir", "x"}, 2, "rpo check"},
		"blockers":        {[]string{"blockers"}, 0, "Nothing blocks"},
		"missing folder":  {[]string{"check", "-dir", t.TempDir()}, 1, "spec.json"},
		"plan":            {with("plan"), 0, "mpg-rpo-"},
		"slow writer":     {with("plan", "-pause-ms", "3000"), 0, "one order each 3s"},
		"later crash":     {with("plan", "-hold-seconds", "4"), 0, "and 4s more"},
		"too late":        {with("plan", "-hold-seconds", "31"), 1, "hold_seconds"},
		"no writer":       {with("plan", "-pause-ms", "3001"), 1, "pause_ms"},
		"plan and folder": {with("plan", "-dir", "x"), 2, "rpo plan"},
		"unknown cost":    {[]string{"plan", "-profile", "p", "-registry", "42", "-image", image, "-region", region}, 1, "allowance"},
		"no region":       {with("plan", "-region", ""), 1, unlisted},
		"not listed":      {with("plan", "-region", "XX"), 1, unlisted},
		"no digest":       {with("plan", "-image", platform.PublicRepository+":v1"), 1, "digest"},
		"run, no folder":  {with("run"), 2, "rpo run"},
		"run, no digest":  {with("run", "-dir", created, "-image", "x", "-repo", "../../../../.."), 1, "digest"},
		"no run":          {[]string{"cleanup", "-dir", t.TempDir()}, 1, "no ledger"},
	} {
		var out strings.Builder
		if code := run(x.args, &out, &out); code != x.code || !strings.Contains(out.String(), x.text) {
			t.Errorf("%s: %d %q", name, code, out.String())
		}
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Error("a refused run made its folder")
	}
}
