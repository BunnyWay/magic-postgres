package main

import (
	"bytes"
	"strings"
	"testing"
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
		{"run", 3, "BLOCKED"},
		{"run -spec FILE -force", 3, "BLOCKED"},
	} {
		var out, problems bytes.Buffer
		if code := run(strings.Fields(x.args), &out, &problems); code != x.code || !strings.Contains(problems.String(), x.text) || out.Len() > 0 {
			t.Errorf("%q: %d %s%s", x.args, code, &out, &problems)
		}
	}
}
