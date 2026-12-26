package main

import (
	"bytes"
	"strings"
	"testing"
)

const image = "ghcr.io/bunnyway/magic-postgres-candidate:19.0-v2.rc1@sha256:abababababababababababababababababababababababababababababababab"

// TestCommand starts no program: each run ends before its first command.
func TestCommand(t *testing.T) {
	good := []string{"-profile", "p", "-registry", "1249", "-image", image, "-allowance-usd", "2", "-outside-usd", "342"}
	nowhere := []string{"-cli", "/nowhere/bunny", "-home", "/nowhere"}
	for _, x := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "nativestart plan"},
		{[]string{"--help"}, 0, "nativestart cleanup"},
		{[]string{"other"}, 2, "nativestart plan"},
		{[]string{"cleanup"}, 1, "absolute paths"},
		{append([]string{"cleanup", "-root", "/nowhere"}, nowhere...), 1, "root folder"},
		{append([]string{"restore-plan"}, good...), 0, "apps env set RESTORE_APPROVAL ID2/db-RANDOM/APPROVAL --id ID2"},
		{append([]string{"restore-plan", "-group", "lost"}, good...), 0, "for each of 1 groups"},
		{append([]string{"restore-plan", "-group", "other"}, good...), 1, "-group must be"},
		{append(append([]string{"restore"}, good...), nowhere...), 1, "root folder"},
		{append([]string{"plan"}, good...), 0, "logs?search=MP401"},
		{append([]string{"plan"}, good[:8]...), 1, "cost of all other runs is unknown"},
		{append([]string{"plan"}, append(good, nowhere...)...), 2, "not defined"},
		{append([]string{"run"}, good...), 1, "absolute paths"},
		{append(append([]string{"run"}, good...), nowhere...), 1, "root folder"},
	} {
		var out bytes.Buffer
		if code := run(x.args, &out, &out); code != x.code || !strings.Contains(out.String(), x.want) {
			t.Errorf("%q: %d\n%s", x.args, code, out.String())
		}
	}
}
