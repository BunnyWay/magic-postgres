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
		{nil, 2, "recoveryguard plan"},
		{[]string{"--help"}, 0, "recoveryguard cleanup"},
		{[]string{"restore"}, 2, "recoveryguard plan"},
		{append([]string{"plan"}, good...), 0, `"command": [`},
		{append([]string{"plan", "-region", region}, good[:6]...), 1, "allowance"},
		{append(append([]string{"plan"}, good...), "-region", ""), 1, unlisted},
		{append(append([]string{"plan"}, good...), "-region", "XX"), 1, unlisted},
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
