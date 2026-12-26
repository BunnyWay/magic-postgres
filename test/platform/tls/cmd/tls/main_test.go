package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommand(t *testing.T) {
	file := func(text string) string {
		path := filepath.Join(t.TempDir(), "file.json")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, x := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "tls plan"},
		{[]string{"publish"}, 2, "tls plan"},
		{[]string{"plan"}, 1, "not readable"},
		{[]string{"plan", "-spec", file(`{"password": "hunter2"}`)}, 1, "not readable"},
		{[]string{"plan", "-spec", file(`{}`)}, 1, "publish"},
		{[]string{"run", "-spec", file(`{}`)}, 1, "absolute"},
		{[]string{"run", "-spec", file(`{}`), "-cli", "/nowhere/bunny", "-home", "/nowhere"}, 1, "canary"},
		{[]string{"acme", "-spec", file(`{}`), "-cli", "/nowhere/bunny", "-home", "/nowhere"}, 1, "needs -case"},
		{[]string{"run", "-case", "staging", "-spec", file(`{}`)}, 2, "not defined"},
		{[]string{"witness", "-request", file(`{}`)}, 1, "known form"},
		{[]string{"cleanup", "-dir", "/nowhere"}, 1, "absolute"},
		{[]string{"cleanup", "-dir", "/nowhere", "-cli", "/nowhere/bunny", "-home", "/nowhere"}, 1, "not usable"},
	} {
		var out bytes.Buffer
		if code := run(x.args, &out, &out); code != x.code || !strings.Contains(out.String(), x.want) || strings.Contains(out.String(), "hunter2") {
			t.Errorf("%q: %d\n%s", x.args, code, out.String())
		}
	}
}
