package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

const image = "bunnyway/magic-postgres:19.0-v2.rc1@sha256:abababababababababababababababababababababababababababababababab"

func TestCommand(t *testing.T) {
	region, unlisted := string(platform.Regions[0].Apps), fmt.Sprintf("must be one of %v", platform.RegionNames())
	good := []string{"-track", "s3-outage", "-profile", "p", "-registry", "42", "-image", image, "-allowance-usd", "2", "-region", region}
	for _, x := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "reliability plan"},
		{[]string{"failover"}, 2, "reliability plan"},
		{append([]string{"plan"}, good...), 0, `"endpoints": []`},
		{append([]string{"plan"}, good[:8]...), 1, "allowance"},
		{append([]string{"plan"}, good[:10]...), 1, unlisted},
		{append(append([]string{"plan"}, good...), "-region", "XX"), 1, unlisted},
		{append([]string{"plan", "-load-minutes", "5"}, good...), 1, "only the soak"},
		{append(append([]string{"plan"}, good...), "-track", "soak", "-load-minutes", "1440", "-minutes", "1560"), 0, "mpg-rel-RUN-hook"},
		{append([]string{"run", "-cleanup-minutes", "0"}, good...), 2, "from 1 to 600"},
		{append([]string{"run"}, good...), 1, "root folder"},
		{[]string{"cleanup", "-dir", t.TempDir(), "-cli", "/nowhere/bunny", "-home", "/nowhere"}, 1, "ledger"},
	} {
		var out bytes.Buffer
		if code := run(x.args, &out, &out); code != x.code || !strings.Contains(out.String(), x.want) {
			t.Errorf("%q: %d\n%s", x.args, code, out.String())
		}
	}
}
