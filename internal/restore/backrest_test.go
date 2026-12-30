package restore

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// script is a program that takes the place of a real one.
func script(t *testing.T, body string) func(context.Context, string, ...string) *exec.Cmd {
	t.Helper()
	return func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", append([]string{"-c", body, name}, args...)...)
	}
}

// harmless is a real line of pgBackRest 2.60.2. Each restore of a folder from
// the official image has it.
const harmless = "WARN: unknown group 'root' in backup manifest mapped to current group"

// Real lines of pgBackRest 2.60.2 for a link to a directory, and to a file.
const (
	walLine  = "WARN: contents of directory link 'pg_wal' will be restored in a directory at the same location"
	fileLine = "WARN: file link 'pg_hba.conf' will be restored as a file at the same location"
)

// TestToolRestore has the real answers of the tool. The exit code alone proves
// nothing.
func TestToolRestore(t *testing.T) {
	for title, c := range map[string]struct {
		body string
		good bool
	}{
		"good":            {"true", true},
		"harmless":        {`echo "` + harmless + `" >&2`, true},
		"failed":          {"exit 26", false},
		"damaged page":    {`echo "WARN: invalid page checksum(s) found in file /x/base/5/16384" >&2`, false},
		"both":            {`echo "` + harmless + `" >&2; echo "WARN: restore command encountered page checksum error(s) in 1 file(s), check the log file for details" >&2`, false},
		"unknown warning": {`echo "WARN: something new" >&2`, false},
		"other text":      {`echo "      HINT: something" >&2`, false},
		"error, exit 0":   {`echo "ERROR: [026]: invalid" >&2`, false},
		"hidden":          {`echo "WARN: something ` + harmless + `" >&2`, false},
		"long text":       {`i=0; while [ $i -lt 3000 ]; do echo "` + harmless + `"; i=$((i+1)); done >&2; echo "WARN: late" >&2`, false},
		"killed":          {"kill -9 $$", false},
	} {
		// A link in the backup changes nothing for these.
		for _, linked := range []bool{false, true} {
			b, p := Backrest{Config: "/c", Stanza: "main", Command: script(t, c.body)}, newestPlan()
			p.LinkedWAL = linked
			if err := b.Restore(t.Context(), p, t.TempDir(), func(int64, int64) {}); (err == nil) != c.good {
				t.Errorf("%s, link %v: %v", title, linked, err)
			} else if err != nil && reasonOf(err) != ReasonTool {
				t.Errorf("%s, link %v: %v", title, linked, err)
			}
		}
	}

	for title, c := range map[string]struct {
		lines  []string
		linked bool
		good   bool
	}{
		"pg_wal":             {[]string{walLine}, true, true},
		"pg_wal, and a user": {[]string{harmless, walLine, harmless}, true, true},
		"pg_wal, no link":    {[]string{walLine}, false, false},
		"pg_wal, two times":  {[]string{walLine, walLine}, true, false},
		"other link":         {[]string{strings.Replace(walLine, "pg_wal", "log", 1)}, true, false},
		"file link":          {[]string{fileLine}, true, false},
		"file link, pg_wal":  {[]string{fileLine, walLine}, true, false},
		"pg_wal, and more":   {[]string{walLine + " x"}, true, false},
	} {
		b, p := Backrest{Config: "/c", Stanza: "main", Command: script(t, `echo "`+strings.Join(c.lines, "\n")+`" >&2`)}, newestPlan()
		p.LinkedWAL = c.linked
		err := b.Restore(t.Context(), p, t.TempDir(), func(int64, int64) {})
		if (err == nil) != c.good || err != nil && err.Error() != string(ReasonTool)+": the backup tool gave a warning" {
			t.Errorf("%s: %v", title, err)
		}
	}
}

// TestToolRestoreEnds stops the tool, and also a process that it started.
func TestToolRestoreEnds(t *testing.T) {
	folder := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	late := filepath.Join(folder, "late")
	b := Backrest{Config: "/c", Stanza: "main", Every: 10 * time.Millisecond,
		Command: script(t, `(trap "" TERM; sleep 1; touch "`+late+`") >/dev/null 2>&1 & head -c 5000 /dev/zero > "`+folder+`/file"; wait; sleep 9`)}
	var done, total int64
	err := b.Restore(ctx, Plan{Size: 9000}, folder, func(d, all int64) {
		if done, total = d, all; d >= 5000 {
			cancel()
		}
	})
	if err == nil || done != 5000 || total != 9000 {
		t.Errorf("%v %d %d", err, done, total)
	}
	time.Sleep(1200 * time.Millisecond)
	if _, err := os.Stat(late); err == nil {
		t.Error("a process of the tool still writes after the end")
	}
}

func TestToolCommand(t *testing.T) {
	var got []string
	b := Backrest{Config: "/c", Stanza: "main", Command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		got = append([]string{name}, args...)
		return exec.CommandContext(ctx, "true")
	}}
	if err := b.Restore(t.Context(), newestPlan(), "/x", func(int64, int64) {}); err != nil {
		t.Fatal(err)
	}
	text := strings.Join(got, " ")
	for _, want := range []string{"pgbackrest --config=/c --stanza=main ", " --log-level-stderr=warn", " --log-level-console=off", " restore --pg1-path=/x ", " --checksum-page-error"} {
		if !strings.Contains(text+" ", want) {
			t.Errorf("%q is not in %q", want, text)
		}
	}
}

// TestFetch runs the command that Postgres gets, with a tool that fails.
func TestFetch(t *testing.T) {
	folder := t.TempDir()
	calls := filepath.Join(folder, "calls")
	for title, c := range map[string]struct {
		body     string
		patience time.Duration
		exit     int
		calls    int
	}{
		"there":          {"exit 0", time.Minute, 0, 1},
		"missing":        {"exit 1", time.Minute, 1, 1},
		"one failure":    {`[ $(wc -l < "` + calls + `") -gt 1 ] || exit 103`, time.Minute, 0, 2},
		"then missing":   {`[ $(wc -l < "` + calls + `") -gt 1 ] && exit 1; exit 103`, time.Minute, 1, 2},
		"no end":         {"exit 103", 0, 255, 1},
		"program killed": {"kill -9 $$", 0, 255, 1},
	} {
		os.Remove(calls)
		bin := filepath.Join(folder, "it's 100%")
		os.MkdirAll(bin, 0o755)
		// The arguments prove that the shell does not change a path.
		tool := "#!/bin/sh\nprintf '%s|' \"$@\" >> '" + calls + "'; echo >> '" + calls + "'\n" + c.body + "\n"
		if err := os.WriteFile(filepath.Join(folder, "pgbackrest"), []byte(tool), 0o755); err != nil {
			t.Fatal(err)
		}
		b := Backrest{Config: bin + "/c", Stanza: "main"}
		// Postgres replaces these parts.
		text := strings.NewReplacer("%%", "%", "%f", "FILE", "%p", "pg_wal/RECOVERYXLOG").Replace(b.fetch(bin, c.patience))
		cmd := exec.Command("sh", "-c", text)
		cmd.Env = append(os.Environ(), "PATH="+folder+":"+os.Getenv("PATH"))
		out, _ := cmd.CombinedOutput()
		content, _ := os.ReadFile(calls)
		if got := cmd.ProcessState.ExitCode(); got != c.exit || bytes.Count(content, []byte("\n")) != c.calls {
			t.Errorf("%s: exit %d, calls %s, %s", title, got, content, out)
		}
		if want := "--config=" + bin + "/c|--stanza=main|--pg1-path=" + bin + "|--no-archive-async|archive-get|FILE|pg_wal/RECOVERYXLOG|\n"; !strings.HasPrefix(string(content), want) {
			t.Errorf("%s: %s", title, content)
		}
	}
}
