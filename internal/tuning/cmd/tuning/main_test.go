package main

import (
	"strings"
	"testing"
)

func none(string) string { return "" }

func TestRender(t *testing.T) {
	var out strings.Builder
	if err := run(t.Context(), []string{"render", "-memory", "1GB", "-cpu", "1.5", "-volume", "100GB", "-segment", "1MB"}, none, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Profile 1GB, not measured. Memory: explicit. CPU: explicit.", "shared_buffers = 256MB", "max_wal_size = 1GB"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
}

func TestRefusals(t *testing.T) {
	const secret = "very-secret"
	for name, args := range map[string][]string{
		"no command":         nil,
		"unknown command":    {"apply"},
		"no unit":            {"render", "-memory", "1000"},
		"wrong unit":         {"render", "-memory", "1XB"},
		"negative":           {"render", "-memory", "-1GB"},
		"too large":          {"render", "-memory", "99999999999GB"},
		"wrong CPU":          {"render", "-cpu", "many"},
		"infinite CPU":       {"render", "-cpu", "Inf"},
		"zero CPU":           {"render", "-cpu", "0"},
		"argument at end":    {"render", "more"},
		"no connection":      {"capture"},
		"wrong connection":   {"capture", "-memory", "1GB"},
		"segment of capture": {"capture", "-segment", "1MB"},
	} {
		env := none
		if name == "wrong connection" {
			env = func(string) string { return "postgres://u:" + secret + "@127.0.0.1:1/x?connect_timeout=1" }
		}
		var out strings.Builder
		err := run(t.Context(), args, env, &out)
		if err == nil || out.Len() > 0 {
			t.Errorf("%s: got %q, %v", name, out.String(), err)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error has the password", name)
		}
	}
}
