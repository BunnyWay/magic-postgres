package live

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// TestRealTools gives each command of the list to the real tool. A tool first checks its
// options and its specification, and then asks the CLI for its version. This CLI then stops
// the tool. It answers start.sh, which asks with timeout before it starts the tool. Only
// the tool retention is not here: it first wants the image.
func TestRealTools(t *testing.T) {
	if testing.Short() {
		t.Skip("it builds all tools")
	}
	r := newRig(t)
	runs := must(List())
	r.Regions = base.Places // Each tool must know its option or its field.
	r.Only = []string{"update/persistence", "update/persistence-previous", "restore-size/2gb", "certificate/staging"}
	r.start(t.Context())

	r.Bin = must(build(t.Context(), r.home, r.Repo, strings.Repeat("1", 40)))
	r.CLI = filepath.Join(r.home, "stop-cli")
	must(0, os.WriteFile(r.CLI, []byte(`#!/bin/sh
[ "$*" != --version ] || [ "$(cat /proc/$PPID/comm)" = timeout ] || kill -KILL $PPID
exec '`+r.home+`/path/bunny' "$@"
`), 0o700))
	r.Only = nil
	for _, run := range runs {
		if run.Command != "" && !strings.HasPrefix(run.Command, "{bin}/retention ") {
			r.Only = append(r.Only, run.Key)
		}
	}
	report := r.start(t.Context())
	for _, row := range report.Rows {
		if !slices.Contains(r.Only, row.Run.Key) || row.Last != nil && row.Last.Result == passed {
			continue // The stand-ins made the proof that other runs need.
		}
		if row.Last == nil {
			t.Errorf("%s did not start: %s", row.Run.Key, row.Note)
			continue
		}
		log := string(must(os.ReadFile(row.Last.log())))
		if !strings.Contains(log, "--version") {
			t.Errorf("%s:\n%s", row.Run.Key, log)
		}
	}

	// The drill accepts the command that continues, and reads its folder.
	list := must(r.attempts("restore-size/10gb"))
	a := list[len(list)-1]
	a.Result = running
	must(0, a.save())
	before := len(must(os.ReadFile(a.log())))
	r.Only = []string{"restore-size/10gb"}
	r.start(t.Context())
	log := string(must(os.ReadFile(a.log())))[before:]
	// The CLI killed the drill. After a refusal, the result is interrupted.
	if a = must(r.attempts(a.Key))[len(list)-1]; a.Result != failed || a.Continued != 1 || !strings.Contains(log, "drill continue") {
		t.Errorf("continue:\n%s", log)
	}
}
