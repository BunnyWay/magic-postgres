package live

import (
	"context"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestList(t *testing.T) {
	var names []string
	for _, r := range must(List()) {
		if test, _, _ := strings.Cut(r.Key, "/"); !slices.Contains(names, test) {
			names = append(names, test)
		}
	}
	slices.Sort(names)
	if got := strings.Join(names, " "); got != "basic crash load quick-start restore restore-size retention soak staging-certificate tls update" {
		t.Errorf("the list does not have exactly the 11 tests: %s", got)
	}
	entry := func(rest string) error {
		_, err := parse([]byte(`[{"name": "a", "gate": 3, "runs": [{"name": "b", "minutes": 1, "usd": 1, ` + rest + `}]}]`))
		return err
	}
	if err := entry(`"by_hand": ["step"], "missing": "a tool"`); err != nil {
		t.Error(err)
	}
	for problem, rest := range map[string]string{
		"a command, or steps":   `"cases": ["X"]`,
		"missing for a command": `"by_hand": ["step"]`,
		"proof that all":        `"command": "x", "cleanup": "x", "file": "x", "expect": {"result": "pass"}`,
		"have the image":        `"command": "x", "cleanup": "x", "file": "x", "expect": {"result": "pass", "cleanup": "complete"}, "gone": "cleanup"`,
		"unknown value":         `"command": "{secret}", "cleanup": "x", "file": "x", "expect": {"result": "pass", "image": "{image}"}, "gone": "result"`,
		"earlier run":           `"command": "x", "needs": ["c/d"]`,
	} {
		if err := entry(rest); err == nil || !strings.Contains(err.Error(), problem) {
			t.Errorf("%s: got %v", problem, err)
		}
	}
}

// TestComplete does the complete list with stand-ins, and the results by hand.
func TestComplete(t *testing.T) {
	r := newRig(t)
	report := r.start(t.Context())
	r.want(report, "open", map[string]string{"load/load-and-replay": "missing", "quick-start/readme": "missing", "restore-size/80gb": "not necessary"})
	if text := report.Text(); !strings.Contains(text, "**quick-start/readme: missing.**") || !strings.Contains(text, "Missing for a command: A script") {
		t.Errorf("the table does not name the tests by hand:\n%s", text)
	}
	calls := r.calls()
	open := 0
	for _, call := range calls {
		switch what, _, _ := strings.Cut(call, " "); what {
		case "start":
			open++
		case "end":
			open--
		case "cleanup", "unknown":
			t.Errorf("unexpected: %s", call)
		}
		if open > r.Config.Parallel {
			t.Errorf("%d runs at the same time", open)
		}
	}
	for first, later := range map[string]string{"end update-persistence": "start update-plain", "end update-persistence-previous": "start update-backups",
		"end tls-outside": "start staging-certificate-staging", "end restore-size-75mb": "start restore-size-10gb", "deploy witness": "delete witness"} {
		if a, b := slices.Index(calls, first), slices.Index(calls, later); a < 0 || b < a {
			t.Errorf("%q must come before %q: %q", first, later, calls)
		}
	}

	r.byHand()
	report = r.start(t.Context())
	r.want(report, passed, nil)
	if calls := r.calls(); calls[0] != "" {
		t.Errorf("a passed test ran again: %q", calls)
	}
	text := string(must(os.ReadFile(filepath.Join(r.Root, "table-a123456789ab.md"))))
	for _, want := range []string{"Verdict: **pass**", "lost_window_s 4.945", "| yes, evidence |", "copy_s_per_GB 103.838"} {
		if !strings.Contains(text, want) {
			t.Errorf("the table does not have %q:\n%s", want, text)
		}
	}
	if spec, _ := filepath.Glob(filepath.Join(r.Root, "tls-outside", "*", "spec.json")); len(spec) > 0 {
		t.Error("the address of this computer is still in a file")
	}

	// The same folder with a different image: nothing counts.
	r.Image, r.Commit = name("candidate-"+strings.Repeat("2", 40)+"-1", "d"), strings.Repeat("2", 40)
	report, err := r.Table(must(List()))
	if err != nil {
		t.Fatal(err)
	}
	r.want(report, "open", map[string]string{"basic/sidecar": "missing", "load/load-and-replay": "missing"})
}

func TestFailedTest(t *testing.T) {
	r := newRig(t)
	r.byHand()
	r.Only = []string{"basic", "update"}
	r.mode("basic-guard", "fail")
	r.mode("update-persistence", "fail")
	r.want(r.start(t.Context()), failed, map[string]string{"basic/guard": failed, "basic/sidecar": passed, "update/plain": "missing"})
	if calls := r.calls(); !slices.Contains(calls, "cleanup basic-guard") || slices.Contains(calls, "start update-plain") {
		t.Errorf("got %q", calls)
	}

	// A failure does not disappear with a new start of all tests.
	r.mode("basic-guard", "")
	r.Only = nil
	r.want(r.start(t.Context()), failed, map[string]string{"basic/guard": failed})
	r.Only = []string{"basic/guard"}
	report := r.start(t.Context())
	r.want(report, failed, map[string]string{"basic/guard": passed, "update/persistence": failed})
	if !strings.Contains(report.Text(), "| basic/guard | 3 | pass (attempt ") {
		t.Errorf("the table hides the failed attempt:\n%s", report.Text())
	}
}

// TestMissingTest leaves out one test each time.
func TestMissingTest(t *testing.T) {
	r := newRig(t)
	r.Options = nil
	r.Only = []string{"staging-certificate"}
	report := r.start(t.Context())
	r.want(report, "open", map[string]string{"staging-certificate/staging": "missing", "update/persistence": passed})
	if !strings.Contains(report.Text(), "needs the option -accept-staging-terms") {
		t.Errorf("the table does not name the option:\n%s", report.Text())
	}
	all := Report{}
	for _, run := range must(List()) {
		all.Rows = append(all.Rows, Row{Run: run, Last: &Attempt{Result: passed}, Needed: true})
	}
	r.want(all, passed, nil)
	for i := range all.Rows {
		last := all.Rows[i].Last
		all.Rows[i].Last = nil
		r.want(all, "open", nil)
		all.Rows[i].Last = last
	}
	r.want(Report{}, "open", nil)
}

func TestDifferentDigest(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"basic/sidecar", "crash/fast"}
	r.mode("basic-sidecar", "digest")
	report := r.start(t.Context())
	r.want(report, failed, map[string]string{"basic/sidecar": failed, "crash/fast": passed})
	if !strings.Contains(report.Text(), "ledger.config.image has a different digest") {
		t.Errorf("got\n%s", report.Text())
	}
}

// TestInterruption stops the command, and then continues.
func TestInterruption(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"basic/sidecar", "basic/guard", "tls"}
	r.mode("basic-guard", "wait")
	r.mode("tls-outside", "wait")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for range 6000 { // Until both runs wait, and the third one is at its end.
			text, _ := os.ReadFile(filepath.Join(r.home, "calls"))
			if s := string(text); strings.Contains(s, "start basic-guard") && strings.Contains(s, "start tls-outside") && strings.Contains(s, "end basic-sidecar") {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	report := r.start(ctx)
	r.want(report, "open", map[string]string{"basic/sidecar": passed, "basic/guard": interrupted, "tls/outside": interrupted})
	calls := r.calls()
	for _, want := range []string{"stopped basic-guard", "cleanup basic-guard", "stopped tls-outside", "cleanup tls-outside", "delete witness"} {
		if !slices.Contains(calls, want) {
			t.Errorf("%q is missing in %q", want, calls)
		}
	}
	if len(report.Left) > 0 {
		t.Errorf("left: %q", report.Left)
	}

	r.mode("basic-guard", "")
	r.mode("tls-outside", "")
	r.want(r.start(t.Context()), "open", map[string]string{"basic/sidecar": passed, "basic/guard": passed, "tls/outside": passed})
	if calls := r.calls(); slices.Contains(calls, "start basic-sidecar") || slices.Contains(calls, "start update-persistence") {
		t.Errorf("a passed test ran again: %q", calls)
	}
}

// TestKill kills the command. Its tool continues, and the next start waits for it.
func TestKill(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"basic/sidecar"}
	r.mode("basic-sidecar", "slow")
	process := filepath.Join(r.home, "path", "live-process")
	must(0, os.Symlink(must(os.Executable()), process))
	cmd := exec.Command(process, string(must(json.Marshal(r.Config))))
	must(0, cmd.Start())
	for range 200 {
		if text, _ := os.ReadFile(filepath.Join(r.home, "calls")); len(text) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	must(0, cmd.Process.Kill())
	cmd.Wait()
	r.want(r.start(t.Context()), "open", map[string]string{"basic/sidecar": passed})
	if got := strings.Join(r.calls(), ", "); got != "start basic-sidecar, end basic-sidecar, cleanup basic-sidecar" {
		t.Errorf("got %s", got)
	}
}

// TestLeftResources starts nothing new until the cleanup of the last attempt works.
func TestLeftResources(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"basic/sidecar"}
	r.mode("basic-sidecar", "left")
	for range 2 {
		if report := r.start(t.Context()); len(report.Left) != 1 || !strings.Contains(report.Text(), "NOT PROVEN") {
			t.Errorf("got\n%s", report.Text())
		}
	}
	if calls := r.calls(); slices.Index(calls[1:], "start basic-sidecar") >= 0 {
		t.Errorf("got %q", calls)
	}
	r.mode("basic-sidecar", "")
	if report := r.start(t.Context()); len(report.Left) != 0 {
		t.Errorf("left: %q", report.Left)
	}
}

func TestCost(t *testing.T) {
	r := newRig(t)
	runs := must(List())
	r.Limit = 50
	if _, err := r.Start(t.Context(), runs); err == nil || !strings.Contains(err.Error(), "nothing started") {
		t.Errorf("got %v", err)
	}
	r.Only, r.Limit = []string{"basic/sidecar"}, 3
	r.mode("basic-sidecar", "fail")
	r.start(t.Context())
	if _, err := r.Start(t.Context(), runs); err == nil || !strings.Contains(err.Error(), "nothing started") {
		t.Errorf("a failed attempt costs nothing: %v", err)
	}
	r.Spent = 499
	if r.Check() == nil {
		t.Error("the limit for all runs has no effect")
	}
}

func TestRecord(t *testing.T) {
	r := newRig(t)
	runs, proof := must(List()), filepath.Join(r.home, "proof")
	put(proof, "proof")
	values := []Measured{{"first_query_s", 24}, {"first_backup_s", 35}}
	for problem, err := range map[string]error{
		"not a run by hand": r.Record(runs, "basic/sidecar", passed, nil, proof, proof),
		"is missing":        r.Record(runs, "quick-start/readme", passed, values[:1], proof, proof),
		"absolute paths":    r.Record(runs, "quick-start/readme", passed, values, proof, ""),
		"no value":          r.Record(runs, "quick-start/readme", passed, []Measured{{"x", 1}}, proof, proof),
	} {
		if err == nil || !strings.Contains(err.Error(), problem) {
			t.Errorf("%s: got %v", problem, err)
		}
	}
	must(0, r.Record(runs, "quick-start/readme", passed, values, proof, proof))
	r.want(must(r.Table(runs)), "open", map[string]string{"quick-start/readme": passed})
	values[0].Value = 301
	must(0, r.Record(runs, "quick-start/readme", passed, values, proof, proof))
	r.want(must(r.Table(runs)), failed, map[string]string{"quick-start/readme": failed})
}

// TestLargerRestore makes the replay 34% slower, as in the run of the candidate in AMS.
func TestLargerRestore(t *testing.T) {
	r := newRig(t)
	file := filepath.Join(r.home, "evidence.json")
	put(file, strings.Replace(string(must(os.ReadFile(file))), `"replay": 152.715`, `"replay": 204.75`, 1))
	r.Only = []string{"restore-size"}
	report := r.start(t.Context())
	r.want(report, "open", map[string]string{"restore-size/10gb": passed, "restore-size/80gb": "missing"})
	if !strings.Contains(report.Text(), "replay_s_per_GB 20.390, limit 16.700") {
		t.Errorf("got\n%s", report.Text())
	}
}

// TestSource refuses tools without a commit, and a product that is not in the image.
func TestSource(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t"}, args...)...)
		return strings.TrimSpace(string(must(cmd.Output())))
	}
	change := func(path string) string {
		put(filepath.Join(repo, path), path)
		git("add", ".")
		git("commit", "-qm", path)
		return git("rev-parse", "HEAD")
	}
	git("init", "-q")
	image := change("internal/x.go")
	tools := change("test/x.go")
	if got, err := source(t.Context(), repo, image); err != nil || got != tools {
		t.Errorf("newer tools: got %q, %v", got, err)
	}
	put(filepath.Join(repo, "new"), "new")
	if _, err := source(t.Context(), repo, image); err == nil || !strings.Contains(err.Error(), "without a commit") {
		t.Errorf("a new file: got %v", err)
	}
	change("internal/y.go")
	if _, err := source(t.Context(), repo, image); err == nil || !strings.Contains(err.Error(), "not the one of the commit") {
		t.Errorf("a different product: got %v", err)
	}
}
