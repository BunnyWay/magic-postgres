package backup

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/start"
)

// TestStartDecision has each state of a place, for a volume with a database. The
// decision must be the same as with the complete list. Only the own place does
// not need this list.
func TestStartDecision(t *testing.T) {
	const (
		starts  = ""
		noZone  = "HTTP request failed with 404 (Not Found):\n<Error><Code>NoSuchBucket</Code></Error>"
		denied  = "HTTP request failed with 403 (Forbidden)"
		away    = "[HostConnectError] unable to connect to 'a'"
		missing = "missing stanza path"
	)
	entry := func(number int, id uint64) string {
		return fmt.Sprintf(`{"id":%d,"repo-key":1,"system-id":%d,"version":"19"}`, number, id)
	}
	place := func(change func(*repo)) func(fake) {
		return func(f fake) {
			r := goodRepo()
			change(r)
			f.has("", r)
		}
	}
	answers := func(info Output, files, problem string) func(fake) {
		return func(f fake) {
			f.put("info", string(info.Stdout))
			f.put("repo-ls", files)
			if problem != "" {
				f.put("repo-ls-error", problem)
			}
		}
	}
	good := place(func(*repo) {})
	for name, c := range map[string]struct {
		prepare func(fake)
		want    Want
		code    string
		failure Failure
		lists   int
	}{
		"own, with a backup":           {good, ours, starts, 0, 0},
		"own, without a backup":        {place(func(r *repo) { r.backups = nil }), ours, starts, 0, 0},
		"own, the backup has no files": {place(func(r *repo) { r.files = map[string]int64{"backup/main/backup.info": 5} }), ours, starts, 0, 0},
		"own, after a different one":   {place(func(r *repo) { r.db = entry(1, 77) + "," + entry(2, testSystemID) }), ours, starts, 0, 1},
		"empty":                        {answers(info(1, missing, "", "", ""), emptyRoot, ""), ours, starts, 0, 1},

		"foreign":                  {place(func(r *repo) { r.db = entry(1, 77) }), ours, "MP306", 0, 1},
		"foreign, without backup":  {place(func(r *repo) { r.db, r.backups = entry(1, 77), nil }), ours, "MP306", 0, 1},
		"foreign, ours is older":   {place(func(r *repo) { r.db += "," + entry(2, 77) }), ours, "MP306", 0, 1},
		"different major version":  {good, Want{SystemID: testSystemID, Major: "20"}, "MP306", 0, 1},
		"files without a database": {answers(info(1, missing, "", "", ""), oneFile, ""), ours, "MP307", 0, 1},
		"S3 away":                  {answers(info(99, away, "", "", ""), "", away), ours, "MP304", FailureTemporary, 1},
		"wrong key":                {answers(info(99, denied, "", "", ""), "", denied), ours, "MP304", FailureDenied, 1},
		"missing zone":             {answers(info(99, noZone, "", "", ""), "", noZone), ours, "MP304", FailureZone, 1},
		"wrong passphrase":         {answers(info(99, "cipher header invalid", "", "", ""), oneFile, ""), ours, "MP304", FailurePassphrase, 1},
		"own, but with an error":   {answers(info(99, "other", entry(1, testSystemID), "", ""), oneFile, ""), ours, "MP304", 0, 1},
		"unclear answer":           {answers(ok(`[{"name":"main"}]`), oneFile, ""), ours, "MP304", 0, 1},
		"no answer":                {answers(ok(""), oneFile, ""), ours, "MP304", 0, 1},
		"major is not known":       {good, Want{SystemID: testSystemID}, "MP304", 0, 1},
	} {
		f := newFake(t)
		c.prepare(f)
		lists := 0
		tool := f.tool()
		run := tool.Command
		tool.Command = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if slices.Contains(args, "repo-ls") {
				lists++
			}
			return run(ctx, name, args...)
		}
		decide := func(r Repository) (start.Action, string, Failure) {
			action, reason := start.Decide(start.Facts{Volume: start.HasData, BackupsOn: true, Backup: r.Answer(c.want.SystemID)})
			return action, reason.Code, r.Failure
		}
		action, code, failure := decide(tool.identify(t.Context(), c.want))
		if (action == start.Start) != (c.code == starts) || code != c.code || failure != c.failure {
			t.Errorf("%s: action %v, %q (%v), want %q (%v)", name, action, code, failure, c.code, c.failure)
		}
		if lists != c.lists {
			t.Errorf("%s: %d complete lists, want %d", name, lists, c.lists)
		}
		if a, b, d := decide(tool.inspect(t.Context(), c.want)); a != action || b != code || d != failure {
			t.Errorf("%s: with the complete list, the decision is %v, %q (%v)", name, a, b, d)
		}
	}

	// An empty volume needs the complete list, because only this proves a backup.
	f := newFake(t)
	good(f)
	if r := f.tool().identify(t.Context(), Want{Major: "19"}); r.State != Usable || len(r.Backups) != 4 {
		t.Errorf("empty volume: %v with %d backups", r.State, len(r.Backups))
	}
}
