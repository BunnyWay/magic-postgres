package image

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// recorded has answers of the backup tool in the image. The fast tests read them.
const recorded = "../../internal/backup/testdata"

// tool runs the backup tool as the image does, and returns the raw answer.
func tool(t *testing.T, d *Database, args ...string) backup.Output {
	t.Helper()
	all := backup.Args("/run/magic-postgres/backup.conf", args...)
	out, err := d.Exec(append([]string{"bash", "-c", `
		answer=$(mktemp -d); pgbackrest "$@" > $answer/out 2> $answer/err; echo $?
		base64 -w0 $answer/out; echo; base64 -w0 $answer/err; echo .`, "tool"}, all...)...)
	lines := strings.Split(out, "\n")
	if err != nil || len(lines) != 3 {
		t.Fatalf("%v %q", err, out)
	}
	var o backup.Output
	var err1, err2, err3 error
	o.Exit, err1 = strconv.Atoi(lines[0])
	o.Stdout, err2 = base64.StdEncoding.DecodeString(lines[1])
	o.Stderr, err3 = base64.StdEncoding.DecodeString(strings.TrimSuffix(lines[2], "."))
	if err1 != nil || err2 != nil || err3 != nil {
		t.Fatal(err1, err2, err3)
	}
	return o
}

// changing are the parts of a name that are different in each run.
var changing = regexp.MustCompile(`\d{8}-\d{6}|[0-9a-f]{40}|[0-9A-F]{16,24}|bundle/\d+|history/\d{4}`)

// shape replaces each value with its type, so that two answers of one version
// are equal.
func shape(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for name, inner := range v {
			out[changing.ReplaceAllString(name, "*")] = shape(inner)
		}
		return out
	case []any:
		var out []any
		for _, inner := range v {
			out = append(out, shape(inner))
		}
		return out
	case string:
		return changing.ReplaceAllString(v, "*")
	case nil:
		return nil
	}
	return fmt.Sprintf("%T", value)
}

func shapeOf(t *testing.T, content []byte) string {
	t.Helper()
	var value any
	if err := json.Unmarshal(content, &value); err != nil {
		t.Fatal(err)
	}
	text, _ := json.MarshalIndent(shape(value), "", " ")
	return string(text)
}

// TestToolAnswers compares the answers of the real tool with the recorded ones.
// RECORD=1 writes them again, for a new version of the tool.
func TestToolAnswers(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), S3: s})
	waitFor(t, d, fullDone, 1, time.Minute)
	compare := func(name string, more ...string) {
		t.Helper()
		for part, args := range map[string][]string{
			"info":  {"info", "--output=json"},
			"files": {"repo-ls", "--recurse", "--output=json"},
		} {
			o := tool(t, d, append(args, more...)...)
			if o.Exit != 0 || len(o.Stderr) != 0 {
				t.Fatalf("%s %s: exit %d %s", name, part, o.Exit, o.Stderr)
			}
			path := filepath.Join(recorded, name+"-"+part+".json")
			if os.Getenv("RECORD") != "" {
				if err := os.WriteFile(path, append(bytes.TrimRight(o.Stdout, "\n"), '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := shapeOf(t, o.Stdout), shapeOf(t, want); got != want {
				t.Errorf("%s has a new format:\n%s\nrecorded:\n%s", path, got, want)
			}
		}
	}
	compare("empty", "--repo1-path=/magic-postgres/empty/repo")
	const created = "--repo1-path=/magic-postgres/created/repo"
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		// The archive can hold the lock.
		o := tool(t, d, "stanza-create", "--no-online", created)
		if o.Exit == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("exit %d %s", o.Exit, o.Stderr)
		}
	}
	compare("created", created)
	if o := tool(t, d, "backup", "--type=incr"); o.Exit != 0 {
		t.Fatalf("exit %d %s", o.Exit, o.Stderr)
	}
	compare("backups")
}

// TestToolFailures shows that the image understands the real texts of failures.
// An outage must not look like a wrong key, and nothing may look like "no
// backup".
func TestToolFailures(t *testing.T) {
	s := S3(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), S3: s})
	waitFor(t, d, fullDone, 1, time.Minute)
	for name, c := range map[string]struct {
		fault s3.Fault
		more  string
		want  backup.Failure
	}{
		"cut":        {fault: s3.Outage(), want: backup.FailureTemporary},
		"no answer":  {fault: s3.Slow(1, time.Hour), want: backup.FailureTemporary},
		"500":        {fault: s3.Failing(1, 500), want: backup.FailureTemporary},
		"503":        {fault: s3.Failing(1, 503), want: backup.FailureTemporary},
		"429":        {fault: s3.Failing(1, 429), want: backup.FailureTemporary},
		"401":        {fault: s3.Failing(1, 401), want: backup.FailureDenied},
		"403":        {fault: s3.Failing(1, 403), want: backup.FailureDenied},
		"404":        {fault: s3.Failing(1, 404), want: backup.FailureUnknown},
		"no zone":    {fault: s3.NoZone(), want: backup.FailureZone},
		"501":        {fault: s3.Failing(1, 501), want: backup.FailureUnknown},
		"no server":  {more: "--repo1-storage-port=1", want: backup.FailureTemporary},
		"no address": {more: "--repo1-s3-endpoint=no-such-host.invalid", want: backup.FailureAddress},
	} {
		if c.more == "" {
			s.SetFaults(c.fault)
			c.more = "--log-level-file=off"
		} else {
			s.SetFaults()
		}
		info := tool(t, d, "info", "--output=json", "--io-timeout=1", c.more)
		files := tool(t, d, "repo-ls", "--recurse", "--output=json", "--io-timeout=1", c.more)
		r := backup.Inspect(info, "", files, backup.Want{Major: "19"})
		if r.State != backup.Unknown || r.Failure != c.want {
			t.Errorf("%s: %v (%v), want %v\n%s\n%s", name, r.State, r.Failure, c.want, info.Stdout, files.Stderr)
		}
	}
	s.SetFaults()
}
