package server

import (
	"slices"
	"strings"
	"testing"
)

// unquote reads a text as Postgres reads it in postgresql.conf.
func unquote(t *testing.T, text string) string {
	t.Helper()
	inner, ok := strings.CutPrefix(text, "'")
	inner, end := strings.CutSuffix(inner, "'")
	if !ok || !end {
		t.Fatalf("no quotes: %s", text)
	}
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '\n':
			t.Fatalf("a line break inside %q", text)
		case '\'':
			i++
			if i == len(inner) || inner[i] != '\'' {
				t.Fatalf("a quote ends the text too early: %s", text)
			}
		case '\\':
			i++
			if i == len(inner) {
				t.Fatalf("a backslash removes the last quote: %s", text)
			}
			// Other letters are an octal number, or stand for themselves.
			if at := strings.IndexByte("bfnrt", inner[i]); at >= 0 {
				b.WriteByte("\b\f\n\r\t"[at])
				continue
			}
		}
		b.WriteByte(inner[i])
	}
	return b.String()
}

func TestQuote(t *testing.T) {
	for _, text := range []string{"", "shop", "it's", `back\slash`, `new\table`, `end\`, `\'`, `\\`, "two\nlines", `ü "x"`} {
		if got := unquote(t, quote(text)); got != text {
			t.Errorf("%q becomes %q", text, got)
		}
	}
}

func TestConfigurationKeepsNames(t *testing.T) {
	s := &Server{Database: `a\b'c`}
	config := s.configuration(`/v/d\n`)
	for start, want := range map[string]string{"cron.database_name = ": `a\b'c`, "include_if_exists ": `/v/d\n/postgresql.conf`} {
		_, rest, _ := strings.Cut(config, start)
		line, _, _ := strings.Cut(rest, "\n")
		if got := unquote(t, line); got != want {
			t.Errorf("%s%q, want %q", start, got, want)
		}
	}
}

// TestDropJobs shows that Postgres starts without pg_cron, and keeps all other
// libraries.
func TestDropJobs(t *testing.T) {
	for before, after := range map[string]string{
		"pg_cron, pg_stat_statements":                       "pg_stat_statements",
		"auto_explain, pg_cron, pg_stat_statements":         "auto_explain, pg_stat_statements",
		`$libdir/pg_cron, "pg_cron.so", pg_stat_statements`: "pg_stat_statements",
		"my_pg_cron, pg_cron_x, pg_cron":                    "my_pg_cron, pg_cron_x",
	} {
		s := &Server{preload: before}
		if !s.DropJobs() {
			t.Errorf("%s: no change", before)
		}
		if s.preload != after {
			t.Errorf("%s: %q, want %q", before, s.preload, after)
		}
		if want := "shared_preload_libraries=" + after; !slices.Contains(s.options("/v"), want) {
			t.Errorf("no %s in the command", want)
		}
		// A second start without pg_cron would never end.
		if s.DropJobs() {
			t.Errorf("%s: a second change", before)
		}
	}
}

func TestIgnored(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		want bool
	}{
		"nothing":        {nil, false},
		"other option":   {[]string{"-c", "work_mem=9MB", "-N", "50"}, false},
		"official guide": {[]string{"-c", "config_file=/etc/postgresql/postgresql.conf"}, true},
		"one word":       {[]string{"-cconfig_file=/x"}, true},
		"long":           {[]string{"--config_file=/x"}, true},
		"long, dash":     {[]string{"--config-file=/x"}, true},
		"capitals":       {[]string{"-c", "Config_File=/x"}, true},
		"after others":   {[]string{"-c", "work_mem=9MB", "-c", "config_file=/x"}, true},
		"two times":      {[]string{"-c", "config_file=/x", "--config_file=/y"}, true},
		"similar name":   {[]string{"-c", "my.config_file=/x", "--config_files=/x"}, false},
		"only a value":   {[]string{"-c", "cluster_name=config_file=/x"}, false},
		"no option":      {[]string{"config_file=/x"}, false},
		"incomplete":     {[]string{"-c"}, false},
	} {
		got := Ignored(c.args)
		if c.want && len(got) != 1 || !c.want && len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
		if strings.Contains(strings.Join(got, ""), "/x") {
			t.Errorf("%s: the value is in %v", name, got)
		}
	}
}
