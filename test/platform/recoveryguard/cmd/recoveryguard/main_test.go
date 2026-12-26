package main

import (
	"bytes"
	"strings"
	"testing"
)

const image = "ghcr.io/bunnyway/magic-postgres-candidate:19.0-v2.rc1@sha256:abababababababababababababababababababababababababababababababab"

// TestCommand starts no program: each run ends before its first command.
func TestCommand(t *testing.T) {
	good := []string{"-profile", "p", "-registry", "1249", "-image", image, "-allowance-usd", "2", "-outside-usd", "340"}
	nowhere := []string{"-cli", "/nowhere/bunny", "-home", "/nowhere"}
	for _, x := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "recoveryguard plan"},
		{[]string{"--help"}, 0, "recoveryguard cleanup"},
		{[]string{"restore"}, 2, "recoveryguard plan"},
		{append([]string{"plan"}, good...), 0, `"command": [`},
		{append([]string{"plan"}, good[:8]...), 1, "cost of all other runs is unknown"},
		{append([]string{"plan"}, append(good, nowhere...)...), 2, "not defined"},
		{append([]string{"run"}, good...), 1, "absolute paths"},
		{append(append([]string{"run"}, good...), nowhere...), 1, "root folder"},
		{append([]string{"cleanup"}, nowhere...), 1, "-dir is necessary"},
		{append([]string{"cleanup", "-dir", t.TempDir()}, nowhere...), 1, "ledger"},
	} {
		var out bytes.Buffer
		if code := run(x.args, &out, &out); code != x.code || !strings.Contains(out.String(), x.want) {
			t.Errorf("%q: %d\n%s", x.args, code, out.String())
		}
	}
}
