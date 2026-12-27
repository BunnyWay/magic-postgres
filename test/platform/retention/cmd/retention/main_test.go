package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

func TestCodes(t *testing.T) {
	for _, x := range []struct {
		args string
		code int
		text string
	}{
		{"", 2, "retention plan"},
		{"expire", 2, "retention plan"},
		{"plan", 2, "retention plan"},
		{"plan -spec /does/not/exist", 1, "no such file"},
		{"run -spec FILE", 2, "retention run"},
		{"run -dir /new -profile default -image postgres:19", 1, "needs a digest"},
		{"run -dir /new -profile default -region XX", 1, fmt.Sprintf("must be one of %v", platform.RegionNames())},
		{"run -dir new -profile default", 1, "absolute path"},
		{"cleanup -dir /does/not/exist", 1, "no such file"},
	} {
		var out, problems bytes.Buffer
		if code := run(strings.Fields(x.args), &out, &problems); code != x.code || !strings.Contains(problems.String(), x.text) || out.Len() > 0 {
			t.Errorf("%q: %d %s%s", x.args, code, &out, &problems)
		}
	}
}
