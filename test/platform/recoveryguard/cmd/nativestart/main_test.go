package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

const image = "bunnyway/magic-postgres:19.0-v2.rc1@sha256:abababababababababababababababababababababababababababababababab"

// TestCommand starts no program: each run ends before its first command.
func TestCommand(t *testing.T) {
	region, unlisted := string(platform.Regions[0].Apps), fmt.Sprintf("must be one of %v", platform.RegionNames())
	good := []string{"-profile", "p", "-registry", "42", "-image", image, "-allowance-usd", "2", "-region", region}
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
		{append([]string{"restore-plan", "-group", "unclear"}, good...), 0, "must refuse with MP307"},
		{append([]string{"restore-plan", "-group", "other"}, good...), 1, "-group must be"},
		{append(append([]string{"restore"}, good...), nowhere...), 1, "root folder"},
		{append([]string{"plan"}, good...), 0, "logs?search=MP401"},
		{append([]string{"plan", "-region", region}, good[:6]...), 1, "allowance"},
		{append(append([]string{"plan"}, good...), "-region", ""), 1, unlisted},
		{append(append([]string{"plan"}, good...), "-region", "XX"), 1, unlisted},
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
