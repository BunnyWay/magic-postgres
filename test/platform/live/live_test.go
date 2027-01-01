package live

import (
	"context"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// The stand-in selects its evidence by argument. The TLS launcher passes this case in the environment.
func init() {
	if c := os.Getenv("MAGIC_POSTGRES_TLS_CASE"); c != "" && os.Getenv("STANDIN") != "" && filepath.Base(os.Args[0]) == "tls" && len(os.Args) > 1 && os.Args[1] == "run" {
		os.Args = append(os.Args, "-case", c)
	}
}

func TestList(t *testing.T) {
	known := map[string]bool{}
	for _, r := range must(List()) {
		for _, key := range r.Needs {
			if !known[key] {
				t.Errorf("%s starts before %s", r.Key, key)
			}
		}
		known[r.Key] = true
	}
	// Without one of these, a release passes without its proof.
	for _, key := range []string{"basic/sidecar", "basic/sidecar-public-port", "basic/s3-outage", "basic/guard", "basic/native-guard", "basic/unclear-place", "basic/no-volume",
		"basic/wrong-folder", "basic/wrong-folder-database", "basic/wrong-folder-files",
		"crash/slow", "crash/slow-later", "crash/fast", "load/load-and-replay", "quick-start/readme", "quick-start/secret-name",
		"restore/lost", "restore/copy", "restore/interrupted", "restore-size/2gb", "restore-size/10gb", "restore-size/80gb",
		"retention/plain", "retention/passphrase", "retention/image", "retention/after-restore", "retention/after-interruption", "retention/default-days", "soak/24h",
		"certificate/staging", "certificate/domain", "certificate/production", "certificate/no-port-80", "certificate/web", "certificate/renewal", "tls/outside", "tls/port-6432",
		"replica/setup", "replica/address", "replica/faults",
		"update/plain", "update/backups", "update/legacy", "update/first-update", "update/first-rollback", "long-outage/update-and-crash", "crash-restart/update-and-rollback", "events/all", "events/deletion-wrong", "moves/all"} {
		if !known[key] {
			t.Errorf("%s is not in the list", key)
		}
	}
	file := func(name, text string) error {
		_, err := load(fstest.MapFS{"tests/" + name + ".json": {Data: []byte(text)}})
		return err
	}
	entry := func(rest string) error {
		return file("a", `{"name": "a", "gate": 3, "runs": [{"name": "b", "minutes": 1, "usd": 1, "region_in": ["x"], `+rest+`}]}`)
	}
	if err := entry(`"by_hand": ["step"], "missing": "a tool"`); err != nil {
		t.Error(err)
	}
	if err := file("x", `{"name": "a", "gate": 3, "runs": []}`); err == nil || !strings.Contains(err.Error(), "same name") {
		t.Errorf("a file with a different name: got %v", err)
	}
	good := `"command": "{region}", "cleanup": "x", "file": "x", "expect": {"result": "pass", "image": "{image}"}, "gone": "result"`
	for problem, rest := range map[string]string{
		"a command, or steps":   `"cases": ["X"]`,
		"missing for a command": `"by_hand": ["step"]`,
		"proof that all":        `"command": "{region}", "cleanup": "x", "file": "x", "expect": {"result": "pass"}`,
		"have the image":        `"command": "{region}", "cleanup": "x", "file": "x", "expect": {"result": "pass", "cleanup": "complete"}, "gone": "cleanup"`,
		"unknown value":         strings.Replace(good, "x", "{secret}", 1),
		"run with a command":    `"command": "x", "needs": ["c/d"]`,
		"waits for itself":      good + `, "needs": ["a/b"]`,
		"two runs":              good + `}, {"name": "b"`,
	} {
		if err := entry(rest); err == nil || !strings.Contains(err.Error(), problem) {
			t.Errorf("%s: got %v", problem, err)
		}
	}
}

// A pass needs all three checks on the mapped port.
func TestPort6432Evidence(t *testing.T) {
	runs := must(List())
	r := runs[slices.IndexFunc(runs, func(r *Run) bool { return r.Key == "tls/port-6432" })]
	var doc map[string]any
	must(0, json.Unmarshal(must(os.ReadFile("testdata/tls-port-6432/tls.json")), &doc))
	doc["image"] = hub(testedTag)
	for _, field := range []string{"case", "default_closed", "listed_tls_login", "denial_from_second_computer"} {
		value := doc[field]
		delete(doc, field)
		if _, _, problems := r.read(must(json.Marshal(doc)), hub(testedTag), "", ""); len(problems) != 1 || !strings.Contains(problems[0], field) {
			t.Errorf("without %s, got %v", field, problems)
		}
		doc[field] = value
	}
}

// TestComplete does the complete list with stand-ins. No run is by hand.
func TestComplete(t *testing.T) {
	r := newRig(t)
	report := r.start(t.Context())
	r.want(report, passed, nil)
	calls := r.calls()
	open, witnesses := 0, 0
	for _, call := range calls {
		switch what, _, _ := strings.Cut(call, " "); what {
		case "start":
			open++
		case "end":
			open--
		case "deploy":
			witnesses++
		case "delete":
			witnesses--
		case "cleanup", "unknown", "wrong":
			t.Errorf("unexpected: %s", call)
		}
		if open > r.Config.Parallel {
			t.Errorf("%d runs at the same time", open)
		}
	}
	if n := len(slices.DeleteFunc(slices.Clone(calls), func(c string) bool { return c != "deploy witness" })); n != 3 || witnesses != 0 {
		t.Errorf("%d second computers for the TLS tests and certificate/production, and %d stay", n, witnesses)
	}
	for _, x := range [][2]string{{"end update-persistence", "start update-plain"}, {"end update-persistence-previous", "start update-backups"},
		{"end restore-size-2gb", "start restore-size-10gb"}, {"end restore-size-2gb", "start restore-size-80gb"},
		{"end certificate-staging", "start certificate-production"}, {"deploy witness", "delete witness"}} {
		if a, b := slices.Index(calls, x[0]), slices.Index(calls, x[1]); a < 0 || b < a {
			t.Errorf("%q must come before %q: %q", x[0], x[1], calls)
		}
	}
	// Evidence that no run uses can mean that a file of the list is gone.
	for _, e := range must(os.ReadDir("testdata")) {
		if _, err := os.Stat(filepath.Join(r.home, "used", e.Name())); err != nil {
			t.Errorf("no run of the list gives testdata/%s", e.Name())
		}
	}
	report = r.start(t.Context())
	r.want(report, passed, nil)
	if calls := r.calls(); calls[0] != "" {
		t.Errorf("a passed test ran again: %q", calls)
	}
	// The list now wants a proof that an old pass does not have.
	old := must(filepath.Glob(filepath.Join(r.Root, "restore-interrupted", "*", "runs", "interrupted", "*", "evidence", "restore.json")))[0]
	evidence := must(os.ReadFile(old))
	must(0, os.WriteFile(old, []byte(strings.ReplaceAll(string(evidence), `"encrypted"`, `"other"`)), 0o600))
	r.want(must(r.Table(must(List()))), "open", map[string]string{"restore/interrupted": "missing", "restore/lost": passed})
	must(0, os.Remove(old))
	r.want(must(r.Table(must(List()))), "open", map[string]string{"restore/interrupted": "missing", "restore/lost": passed})
	must(0, os.WriteFile(old, evidence, 0o600))
	old = must(filepath.Glob(filepath.Join(r.Root, "basic-unclear-place", "*", "runs", "unclear", "*", "evidence", "restore.json")))[0]
	evidence = must(os.ReadFile(old))
	must(0, os.WriteFile(old, []byte(strings.Replace(string(evidence), `"files_unchanged"`, `"other"`, 1)), 0o600))
	r.want(must(r.Table(must(List()))), "open", map[string]string{"basic/unclear-place": "missing", "basic/native-guard": passed})
	must(0, os.WriteFile(old, evidence, 0o600))
	old = must(filepath.Glob(filepath.Join(r.Root, "certificate-production", "*", "runs", "*", "evidence", "acme.json")))[0]
	evidence = must(os.ReadFile(old))
	must(0, os.WriteFile(old, []byte(strings.Replace(string(evidence), `"default_access":"proven"`, `"default_access":"not-proven"`, 1)), 0o600))
	r.want(must(r.Table(must(List()))), "open", map[string]string{"certificate/production": "missing", "certificate/staging": passed})
	must(0, os.WriteFile(old, evidence, 0o600))
	text := string(must(os.ReadFile(filepath.Join(r.Root, "table-"+digest(r.Image)[7:19]+".md"))))
	for _, want := range []string{"Verdict: **pass**", "lost_window_s 4.945", "archive_delay_s 14.2", "| yes, evidence |"} {
		if !strings.Contains(text, want) {
			t.Errorf("the table does not have %q:\n%s", want, text)
		}
	}
	if spec, _ := filepath.Glob(filepath.Join(r.Root, "*", "*", "spec.json")); slices.ContainsFunc(spec, func(s string) bool {
		return strings.Contains(s, "/tls-") || strings.Contains(s, "/certificate-")
	}) {
		t.Error("the address of this computer is still in a file")
	}

	// The same folder with a different image: nothing counts.
	r.Image, r.Commit = hub("19.0-v2.rc2"), strings.Repeat("2", 40)
	report, err := r.Table(must(List()))
	if err != nil {
		t.Fatal(err)
	}
	r.want(report, "open", map[string]string{"basic/sidecar": "missing", "load/load-and-replay": "missing"})
}

func TestFailedTest(t *testing.T) {
	r := newRig(t)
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

// TestOtherCLI has the evidence of the persistence run already, so no tool compares the
// version before the second computer.
func TestOtherCLI(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"update/persistence"}
	r.start(t.Context())
	r.Only = []string{"tls/outside"}
	for _, version := range []string{"0.22.0", "0.25.10", platform.HelpVersion + " broken"} {
		r.calls()
		r.mode("cli", version)
		r.want(r.start(t.Context()), failed, map[string]string{"update/persistence": passed, "tls/outside": failed})
		if calls := r.calls(); slices.Contains(calls, "deploy witness") || slices.Contains(calls, "start tls-outside") {
			t.Errorf("%s: something started: %q", version, calls)
		}
	}
	r.mode("cli", "")
	r.want(r.start(t.Context()), "open", map[string]string{"tls/outside": passed})
}

// TestMissingTest leaves out one test each time.
func TestMissingTest(t *testing.T) {
	r := newRig(t)
	all := Report{}
	for _, run := range must(List()) {
		all.Rows = append(all.Rows, Row{Run: run, Last: &Attempt{Result: passed}})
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

// TestCheck has wrong options. Nothing starts with them.
func TestCheck(t *testing.T) {
	good := newRig(t).Config
	for name, x := range map[string]struct {
		change func(*Config)
		want   string
	}{
		"all options":                      {func(c *Config) {}, ""},
		"no previous image":                {func(c *Config) { c.Previous = "" }, ""},
		"no registry":                      {func(c *Config) { c.Registry = "" }, "each registry a number"},
		"a different registry":             {func(c *Config) { c.Registry = "42" }, "needs the public registry"},
		"a different repository":           {func(c *Config) { c.Image = strings.Replace(c.Image, "bunnyway", "other", 1) }, "need the form"},
		"no tag":                           {func(c *Config) { c.Image = strings.Replace(c.Image, ":"+testedTag, "", 1) }, "need the form"},
		"a different host":                 {func(c *Config) { c.Image = "registry.example/" + c.Image }, "need the form"},
		"previous, a different host":       {func(c *Config) { c.Previous = "registry.example/" + c.Previous }, "need the form"},
		"previous, a different repository": {func(c *Config) { c.Previous = strings.Replace(c.Previous, "magic-postgres", "other", 1) }, "need the form"},
		"previous, no digest":              {func(c *Config) { c.Previous, _, _ = strings.Cut(c.Previous, "@") }, "need the form"},
		"previous is the image":            {func(c *Config) { c.Previous = c.Image }, "the same digest"},
		"80 GB without a reason":           {func(c *Config) { c.Restore80GB = &Answer{Yes: true, Reason: " "} }, "needs a reason"},
		"80 GB with two lines":             {func(c *Config) { c.Restore80GB = &Answer{Reason: "a\nb"} }, "needs a reason"},
	} {
		c := good
		x.change(&c)
		if err := c.Check(); x.want == "" && err != nil || x.want != "" && (err == nil || !strings.Contains(err.Error(), x.want)) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	// The retention tool leaves out the tag.
	if short := strings.Replace(good.Image, ":"+testedTag, "", 1); !same(short, good.Image) || same(short, good.Previous) {
		t.Errorf("%s is not only the same as its own image", short)
	}
}

// TestNoPrevious starts without the previous image. Only the runs with an update need it.
func TestNoPrevious(t *testing.T) {
	r := newRig(t)
	r.Previous, r.Only = "", []string{"quick-start", "update/persistence"}
	report := r.start(t.Context())
	r.want(report, "open", map[string]string{"quick-start/readme": passed, "update/persistence": passed, "update/plain": "missing"})
	if !strings.Contains(report.Text(), "-previous is not there") {
		t.Errorf("the table does not tell the reason:\n%s", report.Text())
	}
	r.calls()
	for _, only := range [][]string{nil, {"update/plain"}, {"long-outage"}, {"crash-restart"}} {
		r.Only = only
		_, start := r.Start(t.Context(), must(List()))
		_, plan := r.Plan(must(List()))
		for _, err := range []error{start, plan} {
			if err == nil || !strings.Contains(err.Error(), "needs the previous image") {
				t.Errorf("%q: got %v", only, err)
			}
		}
	}
	if calls := r.calls(); calls[0] != "" {
		t.Errorf("started %q", calls)
	}
}

// TestSizes does the restores with each answer about 80 GB. The list has only these runs, so they
// decide the verdict.
func TestSizes(t *testing.T) {
	r := newRig(t)
	yes, no := r.Restore80GB, &Answer{Reason: "The product did not change."}
	runs := slices.DeleteFunc(must(List()), func(o *Run) bool { return !strings.HasPrefix(o.Key, sizes) })
	start := func(answer *Answer, verdict, result string, calls ...string) Report {
		t.Helper()
		r.Restore80GB = answer
		report := must(r.Start(t.Context(), runs))
		r.want(report, verdict, map[string]string{"restore-size/2gb": passed, "restore-size/10gb": passed, large: result})
		if got := r.calls(); !slices.Equal(got, append([]string{}, calls...)) && !(len(calls) == 0 && got[0] == "") {
			t.Errorf("got %q, and not %q", got, calls)
		}
		return report
	}

	// Only a selection that includes 80 GB needs an answer.
	r.Restore80GB = nil
	for _, only := range [][]string{nil, {"restore-size"}, {large}} {
		r.Only = only
		_, started := r.Start(t.Context(), must(List()))
		_, planned := r.Plan(must(List()))
		for _, err := range []error{started, planned} {
			if err == nil || !strings.Contains(err.Error(), "Give it with -restore-80gb") {
				t.Errorf("%q: got %v", only, err)
			}
		}
	}
	r.Only = []string{"basic"}
	must(r.Plan(must(List())))
	r.Restore80GB, r.Only = no, []string{large}
	if _, err := r.Start(t.Context(), runs); err == nil || !strings.Contains(err.Error(), "is no") {
		t.Errorf("80 GB by its name with the answer no: got %v", err)
	}
	if calls := r.calls(); calls[0] != "" {
		t.Errorf("started %q", calls)
	}

	// The plan has only the selected sizes.
	r.Only = nil
	usd := map[string]float64{}
	for _, run := range runs {
		usd[run.Key] = run.USD
	}
	small := usd["restore-size/2gb"] + usd["restore-size/10gb"]
	for _, x := range []struct {
		answer *Answer
		usd    float64
		rows   []string
	}{
		{no, small, []string{"restore-size/2gb after ", "restore-size/10gb after restore-size/2gb"}},
		{yes, small + usd[large], []string{"restore-size/2gb after ", "restore-size/80gb after restore-size/2gb", "restore-size/10gb after restore-size/2gb"}},
	} {
		r.Restore80GB = x.answer
		text, rows := must(r.Plan(runs)), []string{}
		for line := range strings.Lines(text) {
			if cells := strings.Split(line, " | "); strings.HasPrefix(line, "| restore-size/") {
				rows = append(rows, strings.TrimPrefix(cells[0], "| ")+" after "+strings.TrimSpace(cells[4]))
			}
		}
		if !slices.Equal(rows, x.rows) || !strings.Contains(text, "Open: "+short(x.usd)+" USD.") || !strings.Contains(text, "Reason: "+x.answer.Reason) {
			t.Errorf("%+v: got %q\n%s", *x.answer, rows, text)
		}
	}

	text := start(no, passed, "not selected", "start restore-size-2gb", "end restore-size-2gb", "start restore-size-10gb", "end restore-size-10gb").Text()
	for _, want := range []string{"Restore of 80 GB: **no**. Reason: The product did not change.", "| restore-size/80gb | 4 | not selected |"} {
		if !strings.Contains(text, want) {
			t.Errorf("the table does not have %q:\n%s", want, text)
		}
	}
	for _, answer := range []*Answer{nil, yes} { // Only a "no" leaves out 80 GB.
		r.Restore80GB = answer
		r.want(must(r.Table(runs)), "open", map[string]string{large: "missing"})
	}

	// The answer changes to yes, and 80 GB fails. A new "no" hides nothing. It cleans up, but starts nothing.
	r.mode("restore-size-80gb", "left")
	start(yes, failed, failed, "start restore-size-80gb", "end restore-size-80gb", "cleanup restore-size-80gb")
	r.mode("restore-size-80gb", "")
	if report := start(no, failed, failed, "cleanup restore-size-80gb"); len(report.Left) > 0 {
		t.Errorf("left: %q", report.Left)
	}
	r.Profile = "other" // The result of a different account is not readable here, but it is still there.
	r.want(must(r.Table(runs)), "open", map[string]string{large: "missing"})
	r.Profile = "test"
	r.Only = []string{large}
	start(yes, passed, passed, "start restore-size-80gb", "end restore-size-80gb")
	r.Only = nil
	start(no, passed, passed)
	r.Image = hub("19.0-v2.rc2")
	r.want(must(r.Table(runs)), "open", map[string]string{large: "not selected"})
}

// TestAccess gives each wrong answer about the readers. No run starts, also not one whose own
// tool does not ask. The cleanup of an earlier attempt does not wait for a good answer.
func TestAccess(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"restore/interrupted", "update/plain"}
	for mode, want := range map[string]string{"registry with a login": "not the one of Docker Hub without a login",
		"private image " + testedTag: "does not get " + r.Image, "private image " + previousTag: "does not get " + r.Previous,
		"other digest " + testedTag: "different digest for " + r.Image, "other digest " + previousTag: "different digest for " + r.Previous} {
		r.out.Reset()
		r.mode("access", mode)
		r.want(r.start(t.Context()), "open", map[string]string{"restore/interrupted": "missing", "update/plain": "missing", "update/persistence-previous": "missing"})
		if calls := r.calls(); calls[0] != "" || !strings.Contains(r.out.String(), want) {
			t.Errorf("%s: started %q\n%s", mode, calls, r.out)
		}
	}
	r.Only = []string{"restore/interrupted"}
	r.mode("access", "")
	r.mode("restore-interrupted", "left")
	r.start(t.Context())
	r.calls()
	r.mode("access", "private image "+testedTag)
	r.mode("restore-interrupted", "")
	if report := r.start(t.Context()); len(report.Left) != 0 || !slices.Equal(r.calls(), []string{"cleanup restore-interrupted"}) {
		t.Errorf("left: %q\n%s", report.Left, r.out)
	}
}

// TestOtherPrevious changes the previous image, and then the account. Only the results with the
// old value stop counting.
func TestOtherPrevious(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"update/plain"}
	r.want(r.start(t.Context()), "open", map[string]string{"update/plain": passed})
	good := r.Config
	r.Previous = hub("19.0-v1.rc1")
	r.want(must(r.Table(must(List()))), "open", map[string]string{"update/plain": "missing", "update/persistence-previous": "missing", "update/persistence": passed})
	r.Config = good
	r.Registry, r.PublicRegistry = "8", "8"
	r.want(must(r.Table(must(List()))), "open", map[string]string{"update/persistence": "missing"})
	r.Config = good
	r.Profile = "other"
	r.want(must(r.Table(must(List()))), "open", map[string]string{"update/persistence": "missing"})
}

// TestChangedReadme changes the README, but not the image. Only the runs with its commands start again.
func TestChangedReadme(t *testing.T) {
	r := newRig(t)
	repo := filepath.Join(r.home, "repo")
	for _, name := range []string{"README.md", "docs/magic-containers.md"} {
		put(filepath.Join(repo, name), string(must(os.ReadFile(filepath.Join(r.Repo, name)))))
	}
	must(0, os.CopyFS(filepath.Join(repo, "templates"), os.DirFS(filepath.Join(r.Repo, "templates"))))
	const script = "test/platform/live/start.sh"
	must(0, os.MkdirAll(filepath.Join(repo, filepath.Dir(script)), 0o700))
	must(0, os.Symlink(filepath.Join(r.Repo, script), filepath.Join(repo, script)))
	r.Repo, r.Only = repo, []string{"quick-start", "retention/default-days", "crash/fast"}
	results := map[string]string{"quick-start/readme": passed, "quick-start/secret-name": passed, "retention/default-days": passed, "crash/fast": passed}
	r.want(r.start(t.Context()), "open", results)
	r.calls()
	r.start(t.Context())
	if calls := r.calls(); calls[0] != "" {
		t.Errorf("the same text started %q", calls)
	}
	for _, name := range []string{"README.md", "docs/magic-containers.md", "templates/check.sh", "templates/standalone/env.template"} {
		path := filepath.Join(repo, name)
		put(path, string(must(os.ReadFile(path)))+"\nnew\n")
		report := must(r.Table(must(List())))
		r.want(report, "open", map[string]string{"quick-start/readme": "missing", "quick-start/secret-name": "missing", "retention/default-days": "missing", "crash/fast": passed})
		if !strings.Contains(report.Text(), "a different text of the README") {
			t.Errorf("%s: the table does not tell the reason", name)
		}
		r.want(r.start(t.Context()), "open", results)
		calls := r.calls()
		slices.Sort(calls)
		if want := []string{"end quick-start-readme", "end quick-start-secret-name", "end retention-default-days", "start quick-start-readme", "start quick-start-secret-name", "start retention-default-days"}; !slices.Equal(calls, want) {
			t.Errorf("%s: started %q", name, calls)
		}
	}
	// The tool used a different text than the live command saw.
	put(filepath.Join(repo, "README.md"), "different")
	r.mode("quick-start-readme", "text")
	r.want(r.start(t.Context()), failed, map[string]string{"quick-start/readme": failed, "retention/default-days": passed})
	must(0, os.Remove(filepath.Join(repo, "README.md")))
	if report := must(r.Table(must(List()))); report.Verdict() != "open" || !strings.Contains(report.Text(), "Select the repository with -repo") {
		t.Errorf("without a README: got\n%s", report.Text())
	}
}

// TestInterruption stops the command, and then continues.
func TestInterruption(t *testing.T) {
	r := newRig(t)
	r.Only = []string{"basic/sidecar", "basic/guard", "tls/outside", "certificate/staging"}
	r.mode("basic-guard", "wait")
	r.mode("tls-outside", "wait")
	r.mode("certificate-staging", "wait")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for range 6000 { // Until three runs wait, and the other one is at its end.
			text, _ := os.ReadFile(filepath.Join(r.home, "calls"))
			if s := string(text); strings.Contains(s, "start basic-guard") && strings.Contains(s, "start tls-outside") && strings.Contains(s, "start certificate-staging") && strings.Contains(s, "end basic-sidecar") {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	report := r.start(ctx)
	r.want(report, "open", map[string]string{"basic/sidecar": passed, "basic/guard": interrupted, "tls/outside": interrupted, "certificate/staging": interrupted})
	calls := r.calls()
	for _, want := range []string{"stopped basic-guard", "cleanup basic-guard", "stopped tls-outside", "cleanup tls-outside", "delete witness", "stopped certificate-staging", "cleanup certificate-staging"} {
		if !slices.Contains(calls, want) {
			t.Errorf("%q is missing in %q", want, calls)
		}
	}
	if len(report.Left) > 0 {
		t.Errorf("left: %q", report.Left)
	}

	r.mode("basic-guard", "")
	r.mode("tls-outside", "")
	r.mode("certificate-staging", "")
	r.want(r.start(t.Context()), "open", map[string]string{"basic/sidecar": passed, "basic/guard": passed, "tls/outside": passed, "certificate/staging": passed})
	if calls := r.calls(); slices.Contains(calls, "start basic-sidecar") || slices.Contains(calls, "start update-persistence") {
		t.Errorf("a passed test ran again: %q", calls)
	}
}

// process starts the command in its own process group, and waits for a line of its tool.
func (r *rig) process(line string) (cmd *exec.Cmd, rest string) {
	r.Helper()
	path := filepath.Join(r.home, "path", "live-process")
	must(0, os.Symlink(must(os.Executable()), path))
	cmd = exec.Command(path, string(must(json.Marshal(r.Config))), string(must(json.Marshal(platform.Regions))))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	must(0, cmd.Start())
	r.Cleanup(func() { cmd.Process.Kill() })
	return cmd, r.wait(line)
}

// wait returns the rest of the first call that begins with this text.
func (r *rig) wait(line string) string {
	r.Helper()
	for range 3000 { // A slow host needs many seconds before the first tool starts.
		text, _ := os.ReadFile(filepath.Join(r.home, "calls"))
		for call := range strings.Lines(string(text)) {
			if rest, ok := strings.CutPrefix(call, line); ok && strings.HasSuffix(rest, "\n") {
				return strings.TrimSpace(rest)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.Fatalf("no call %q", line)
	return ""
}

// TestKill kills the command. Its tool goes on, and the next start waits for it. This is also so
// for a run that could continue.
func TestKill(t *testing.T) {
	for key, name := range map[string]string{"basic/sidecar": "basic-sidecar", "restore-size/2gb": "restore-size-2gb"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.Only = []string{key}
			r.mode(name, "slow")
			cmd, _ := r.process("start ")
			must(0, cmd.Process.Kill())
			cmd.Wait()
			r.want(r.start(t.Context()), "open", map[string]string{key: passed})
			if got := strings.Join(r.calls(), ", "); got != "start "+name+", end "+name+", cleanup "+name {
				t.Errorf("got %s", got)
			}
		})
	}
}

const (
	small     = sizes + "2gb"
	smallName = "restore-size-2gb"
)

// TestContinue stops the command during the load of a restore, and starts it again. The load
// starts one time, and the attempt and its cost count one time.
func TestContinue(t *testing.T) {
	const term, kill = syscall.SIGTERM, syscall.SIGKILL
	for name, x := range map[string]struct {
		mode       string
		list, tool []syscall.Signal
		stopped    []string
	}{
		"killed":                   {"load", []syscall.Signal{kill}, []syscall.Signal{kill}, nil},
		"shutdown":                 {"long load", []syscall.Signal{term, kill}, []syscall.Signal{term, kill}, []string{"stopped " + smallName}},
		"SIGTERM to the command":   {"load", []syscall.Signal{term}, nil, []string{"stopped " + smallName, "end " + smallName}},
		"hangup":                   {"load", []syscall.Signal{syscall.SIGHUP}, nil, []string{"stopped " + smallName, "end " + smallName}},
		"SIGTERM only to the tool": {"load", nil, []syscall.Signal{term}, []string{"stopped " + smallName, "end " + smallName}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.Only = []string{small}
			r.mode(smallName, x.mode)
			cmd, text := r.process("load ")
			tool := must(strconv.Atoi(text))
			handle := must(os.FindProcess(tool)) // Unlike the number, it never means a different process.
			t.Cleanup(func() { handle.Kill() })
			for i := range max(len(x.list), len(x.tool)) {
				if i > 0 {
					r.wait("stopped ")
				}
				if i < len(x.list) { // First the command: it must not see the end of the tool.
					must(0, syscall.Kill(-cmd.Process.Pid, x.list[i]))
				}
				if i < len(x.tool) {
					must(0, syscall.Kill(-tool, x.tool[i]))
				}
			}
			cmd.Wait()
			if killed := cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() == kill; killed != slices.Contains(x.list, kill) {
				t.Fatalf("the command ended with %s", cmd.ProcessState)
			}
			report := must(r.Table(must(List())))
			r.want(report, "open", map[string]string{small: running})
			if text := report.Text(); len(report.Left) != 1 || !strings.Contains(text, "The same command continues it") {
				t.Errorf("the table does not show the resources:\n%s", text)
			}

			r.mode(smallName, "")
			runs := must(List())
			run := runs[slices.IndexFunc(runs, func(o *Run) bool { return o.Key == small })]
			usd := run.USD
			run.USD = platform.RoundLimit // Its cost is already in the round, so a second one does not fit.
			report = must(r.Start(t.Context(), runs))
			r.want(report, "open", map[string]string{small: passed})
			want := append([]string{"start " + smallName, "load " + text}, x.stopped...)
			if got := r.calls(); !slices.Equal(got, append(want, "continue "+smallName, "end "+smallName)) {
				t.Errorf("got %q", got)
			}
			if list := must(r.attempts(small)); len(list) != 1 || list[0].Gone != "evidence" || report.USD != usd || len(report.Left) > 0 {
				t.Errorf("%d attempts, %.2f USD, left %q", len(list), report.USD, report.Left)
			}
			if text := report.Text(); !strings.Contains(text, "| restore-size/2gb | 4 | pass (continued: 1) |") {
				t.Errorf("the table does not show the continue:\n%s", text)
			}
		})
	}
}

// TestContinueCtrlC stops the command by hand. Then the resources do not stay.
func TestContinueCtrlC(t *testing.T) {
	r := newRig(t)
	r.Only = []string{small}
	r.mode(smallName, "load")
	cmd, text := r.process("load ")
	must(0, cmd.Process.Signal(os.Interrupt))
	cmd.Wait()
	report := must(r.Table(must(List())))
	r.want(report, "open", map[string]string{small: interrupted})
	want := []string{"start " + smallName, "load " + text, "stopped " + smallName, "end " + smallName, "cleanup " + smallName}
	if got := r.calls(); !slices.Equal(got, want) || len(report.Left) > 0 {
		t.Errorf("got %q, left %q", got, report.Left)
	}
}

// dead adds an attempt whose command and tool died.
func (r *rig) dead(key string) {
	a := &Attempt{Key: key, Image: r.Image, Commit: r.Commit, Profile: r.Profile, Registry: r.Registry, Began: time.Now(), USD: 5, Result: running}
	must(0, os.MkdirAll(r.Root, 0o700))
	must(0, r.add(must(List()), a))
	put(filepath.Join(a.dir, "runs", "run", "ledger.json"), `{"image": "`+r.Image+`", "size": "2GB", "registry": "7"}`)
}

func TestContinueRefused(t *testing.T) {
	r := newRig(t)
	r.Only = []string{small}
	r.dead(small)
	r.mode(smallName, "refuse")
	report := r.start(t.Context())
	r.want(report, "open", map[string]string{small: interrupted})
	if got := r.calls(); !slices.Equal(got, []string{"continue " + smallName, "end " + smallName, "cleanup " + smallName}) || len(report.Left) > 0 {
		t.Errorf("got %q, left %q", got, report.Left)
	}
	first := must(r.attempts(small))[0]
	if log := string(must(os.ReadFile(first.log()))); !strings.Contains(log, "a different digest") || first.Continued != 0 ||
		!strings.Contains(r.out.String(), first.log()) || !strings.Contains(report.Text(), "did not continue the run") {
		t.Errorf("%+v\n%s\n%s\n%s", first, log, r.out, report.Text())
	}
	r.mode(smallName, "")
	report = r.start(t.Context())
	r.want(report, "open", map[string]string{small: passed})
	if got := r.calls(); !slices.Equal(got, []string{"start " + smallName, "end " + smallName}) || !strings.Contains(report.Text(), "| pass (attempt 2) |") {
		t.Errorf("got %q\n%s", got, report.Text())
	}
}

// TestNoContinue changes one thing after the interruption. Then only the cleanup works on the old attempt.
func TestNoContinue(t *testing.T) {
	for name, x := range map[string]struct {
		key    string
		change func(*rig)
	}{
		"nothing":            {small, func(r *rig) {}},
		"image":              {small, func(r *rig) { r.Image = hub("19.0-v2.rc2") }},
		"commit":             {small, func(r *rig) { r.Commit = strings.Repeat("2", 40) }},
		"registry":           {small, func(r *rig) { r.Registry, r.PublicRegistry = "8", "8" }},
		"profile":            {small, func(r *rig) { r.Profile = "other" }},
		"no longer selected": {large, func(r *rig) { r.Restore80GB = &Answer{Reason: "The product did not change."} }},
		"a different test":   {"basic/sidecar", func(r *rig) {}},
		"no ledger":          {small, func(r *rig) { must(0, os.Remove(filepath.Join(r.Root, smallName, "1", "runs", "run", "ledger.json"))) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.dead(x.key)
			file := strings.ReplaceAll(x.key, "/", "-")
			if r.Only = []string{x.key}; x.key == large { // -only does not permit its name with a "no".
				r.Only = []string{"restore-size"}
			}
			x.change(r)
			r.start(t.Context())
			calls, first := r.calls(), must(r.attempts(x.key))[0]
			if name == "nothing" {
				if first.Result != passed || first.Continued != 1 {
					t.Errorf("%+v %q", first, calls)
				}
				return
			}
			if slices.Contains(calls, "continue "+file) || slices.Contains(calls, "cleanup "+file) == (name == "no ledger") || first.Result != interrupted || first.Continued != 0 || first.Gone != "cleanup" {
				t.Errorf("%+v %q", first, calls)
			}
		})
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

// TestLiteralRoot has a root folder with the name of a pattern. It must not read or clean up the
// runs of the folder that fits it.
func TestLiteralRoot(t *testing.T) {
	r := newRig(t)
	r.Root, r.Only = filepath.Join(r.home, "release[1]"), []string{"crash/slow", "crash/fast"}
	for _, run := range []string{"crash-slow", "crash-fast"} {
		for _, dir := range []string{"run", "other"} {
			put(filepath.Join(r.home, "release1", run, "1", "runs", dir, "ledger.json"), "{}")
			put(filepath.Join(r.home, "release1", run, "1", "runs", dir, "evidence", "summary.json"), "{}")
		}
	}
	r.mode("crash-fast", "fail")
	r.want(r.start(t.Context()), failed, map[string]string{"crash/slow": passed, "crash/fast": failed})
	calls := slices.DeleteFunc(r.calls(), func(s string) bool { return !strings.HasPrefix(s, "cleanup ") })
	if !slices.Equal(calls, []string{"cleanup crash-fast"}) { // One for its own ledger.
		t.Errorf("got %q", calls)
	}
}

// TestCost shows that only this round counts, and that it starts below its limit.
func TestCost(t *testing.T) {
	r := newRig(t)
	runs := must(List())
	earlier := Attempt{Key: "crash/fast", Image: hub("19.0-v1.rc1"), PreviousRegistry: "42", Commit: strings.Repeat("3", 40), Result: failed, Gone: "evidence", USD: 5000}
	put(filepath.Join(r.Root, "crash-fast", "1", attemptFile), string(must(json.Marshal(earlier))))
	open := must(r.Table(runs)).open(runs)
	sidecar := runs[slices.IndexFunc(runs, func(o *Run) bool { return o.Key == "basic/sidecar" })]
	usual := sidecar.USD

	// A complete round of 1000 USD and one cent does not start, and not one of its runs.
	sidecar.USD = platform.RoundLimit - (open - usual) + 0.01
	if _, err := r.Start(t.Context(), runs); err == nil || !strings.Contains(err.Error(), "nothing started") {
		t.Errorf("a round above the limit: got %v", err)
	}
	if calls := r.calls(); calls[0] != "" {
		t.Errorf("started: %q", calls)
	}

	// A round of exactly 1000 USD starts. The 5000 USD of an earlier one do not count.
	sidecar.USD -= 0.01
	report, err := r.Start(t.Context(), runs)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range report.Rows {
		if row.Run.Command != "" && row.result() != passed {
			t.Errorf("%s is %s", row.Run.Key, row.result())
		}
	}

	// A failed attempt of this round counts, also directly before a start.
	a := &Attempt{Key: "crash/slow", Image: r.Image, Commit: r.Commit, Result: running, USD: platform.RoundLimit - report.USD + 0.01}
	if err := r.add(runs, a); err == nil || !strings.Contains(err.Error(), "not started") {
		t.Errorf("an attempt above the limit: got %v", err)
	}
	a.USD -= 0.02
	must(0, r.add(runs, a))
}

func TestRecord(t *testing.T) {
	r := newRig(t)
	const run = "hand/one" // The list has no run by hand now.
	limit := 60.0
	runs := append(must(List()), &Run{Key: run, Gate: 3, Name: "one", Minutes: 1, ByHand: []string{"step"}, Missing: "a tool", Values: []Value{{Name: "a", Max: &limit}, {Name: "b", Max: &limit}}})
	proof := filepath.Join(r.home, "proof")
	put(proof, "proof")
	if text := must(r.Table(runs)).Text(); !strings.Contains(text, "**"+run+": missing.**") || !strings.Contains(text, "Missing for a command: a tool") {
		t.Errorf("the table does not name the run by hand:\n%s", text)
	}
	values := []Measured{{"a", 60}, {"b", 0}}
	for problem, err := range map[string]error{
		"not a run by hand": r.Record(runs, "basic/sidecar", passed, nil, proof, proof),
		"is missing":        r.Record(runs, run, passed, values[:1], proof, proof),
		"absolute paths":    r.Record(runs, run, passed, values, proof, ""),
		"no value":          r.Record(runs, run, passed, []Measured{{"x", 1}}, proof, proof),
	} {
		if err == nil || !strings.Contains(err.Error(), problem) {
			t.Errorf("%s: got %v", problem, err)
		}
	}
	must(0, r.Record(runs, run, passed, values, proof, proof))
	r.want(must(r.Table(runs)), "open", map[string]string{run: passed})
	values[0].Value = 61
	must(0, r.Record(runs, run, passed, values, proof, proof))
	r.want(must(r.Table(runs)), failed, map[string]string{run: failed})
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
	text := change("internal/part/README.md")
	if got, err := source(t.Context(), repo, image); err != nil || got != text {
		t.Errorf("a different text: got %q, %v", got, err)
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

func TestReleaseDuration(t *testing.T) {
	short := &Run{Key: "small", Minutes: 120}
	long := &Run{Key: "large", Minutes: 121, Needs: []string{"small"}}
	runs := []*Run{short, long}
	var c Config
	if got, err := c.Round(runs); err != nil || !slices.Equal(got, runs[:1]) {
		t.Fatalf("release: %v, %v", got, err)
	}
	c.Only = []string{long.Key}
	if got, err := c.Round(runs); err != nil || !slices.Equal(got, runs) {
		t.Fatalf("long run: %v, %v", got, err)
	}
}

func TestReleaseEvidence(t *testing.T) {
	r := newRig(t)
	runs := slices.DeleteFunc(must(List()), func(run *Run) bool {
		return run.Key != "basic/sidecar" && run.Key != "basic/guard"
	})
	roots := []string{r.Root, t.TempDir()}
	for i, root := range roots {
		r.Root = root
		r.want(must(r.Start(t.Context(), runs[i:i+1])), passed, nil)
	}
	want := "run\tcommit\tdigest\tresult\tgone\n"
	for _, run := range runs {
		want += run.Key + "\t" + r.Commit + "\t" + digest(r.Image) + "\tpass\tevidence\n"
	}
	if got := must(r.Evidence(runs, roots)); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	refuse := func(reason string, folders []string) {
		t.Helper()
		if got, err := r.Evidence(runs, folders); err == nil || got != "" {
			t.Errorf("%s: got %q, %v", reason, got, err)
		}
	}
	refuse("missing run", roots[:1])
	// With one root for each run, a run that others need has results in several roots.
	again := t.TempDir()
	r.Root = again
	r.want(must(r.Start(t.Context(), runs[:1])), passed, nil)
	twice := append(slices.Clone(roots), again)
	if got := must(r.Evidence(runs, twice)); got != want {
		t.Fatalf("with a second pass, got %q, want %q", got, want)
	}
	b := r.last(runs[0].Key)
	b.Result = failed
	must(0, b.save())
	refuse("a failure in a later root", twice)
	refuse("a failure in an earlier root", []string{again, roots[0], roots[1]})
	r.Root = roots[1]
	a := r.last(runs[1].Key)
	a.Gone = ""
	must(0, a.save())
	refuse("no cleanup", roots)
	a.Gone, a.Commit = "evidence", strings.Repeat("2", 40)
	must(0, a.save())
	refuse("other commit", roots)
	a.Commit = r.Commit
	must(0, a.save())
	text := string(must(os.ReadFile(a.Evidence)))
	put(a.Evidence, strings.ReplaceAll(text, digest(a.Image), digest(r.Previous)))
	refuse("other digest in tool evidence", roots)
}

// The case legacy has a fixed initial image. The last release does not count for it, and 19.0-v2 does.
func TestLegacyEvidence(t *testing.T) {
	r := newRig(t)
	runs := slices.DeleteFunc(must(List()), func(run *Run) bool {
		return run.Key != "update/legacy" && run.Key != "update/persistence" && run.Key != "update/persistence-previous"
	})
	r.want(must(r.Start(t.Context(), runs)), passed, nil)
	if got, err := r.Evidence(runs, []string{r.Root}); err == nil || got != "" {
		t.Errorf("legacy from the last release: got %q, %v", got, err)
	}
	from := func(key string) { // The stand-in of Docker Hub does not have this image.
		a := r.last(key)
		put(a.Evidence, strings.ReplaceAll(string(must(os.ReadFile(a.Evidence))), a.Previous, legacyImage))
		a.Previous = legacyImage
		must(0, a.save())
	}
	from("update/legacy")
	if got := must(r.Evidence(runs, []string{r.Root})); strings.Count(got, "\tpass\t") != len(runs) {
		t.Errorf("legacy from 19.0-v2: got %q", got)
	}

	// The folder of legacy also has a persistence run of 19.0-v2. Its pass does not count for the
	// last release, and its failure refuses the record.
	first, second := r.Root, t.TempDir()
	r.Root = second
	r.want(must(r.Start(t.Context(), runs)), passed, nil)
	from("update/legacy")
	from("update/persistence-previous")
	if got, err := r.Evidence(runs, []string{second}); err == nil || got != "" {
		t.Errorf("only the persistence of 19.0-v2: got %q, %v", got, err)
	}
	both := [][]string{{first, second}, {second, first}}
	for _, roots := range both {
		if got := must(r.Evidence(runs, roots)); strings.Count(got, "\tpass\t") != len(runs) {
			t.Errorf("two folders: got %q", got)
		}
	}
	a := r.last("update/persistence-previous")
	a.Result = failed
	must(0, a.save())
	for _, roots := range both {
		if got, err := r.Evidence(runs, roots); err == nil || got != "" {
			t.Errorf("a failed persistence of 19.0-v2: got %q, %v", got, err)
		}
	}
}

// TestLegacyGuide checks the commands of the guides. The default one must not start legacy from the
// last release: that image makes backups without encryption.
func TestLegacyGuide(t *testing.T) {
	guide := string(must(os.ReadFile("../README.md")))
	// The guide reads the image from this line. Its text cannot have a digest.
	if line := "\nconst legacyImage = \"" + legacyImage + "\"\n"; !strings.Contains(string(must(os.ReadFile("table.go"))), line) {
		t.Error("the guide cannot read the image of legacy from table.go")
	}
	for _, want := range []string{`-previous "$(sed -n 's/^const legacyImage = "\(.*\)"$/\1/p' test/platform/live/table.go)"`, `select(. != "update/legacy")`, `run "${options[@]}" -only "$rest"`, `run "${legacy[@]}"`} {
		if !strings.Contains(guide, want) {
			t.Errorf("the guide of the live tests does not have %s", want)
		}
	}
	for _, path := range []string{"../README.md", "../update/README.md"} {
		for line := range strings.Lines(string(must(os.ReadFile(path)))) {
			if _, only, ok := strings.Cut(line, `/tmp/live run "${options[@]}"`); ok && (!strings.Contains(only, "-only") || strings.Contains(only, "-only update,")) {
				t.Errorf("%s starts legacy from the last release: %s", path, line)
			}
		}
	}
}

// TestReplicaEvidence checks the limits and the region of each app in the list.
func TestReplicaEvidence(t *testing.T) {
	three(t)
	for _, r := range must(List()) {
		if !strings.HasPrefix(r.Key, "replica/") {
			continue
		}
		path := "testdata/replica-" + r.Name + "/replica.json"
		var doc map[string]any
		must(0, json.Unmarshal(must(os.ReadFile(path)), &doc))
		doc["image"] = hub(testedTag)
		doc["region"], doc["replica_region"], doc["zone_region"] = "PL", "PL", "DE"
		bad := map[string]any{"region": "ES", "replica_region": "ES", "zone_region": "PL", "image": hub(previousTag), "cleanup": "incomplete"}
		if r.Name != "faults" {
			bad["text_sha256"] = "other"
		}
		switch r.Name {
		case "setup":
			doc["first_query_s"] = 300
			bad["case"], bad["first_query_s"], bad["backup_while_streaming"] = "address", 300.001, false
		case "faults":
			doc["new_copy_region"], doc["primary_used_percent"] = "PL", 75
			bad["case"], bad["new_copy_region"], bad["new_copy"], bad["primary_used_percent"] = "setup", "ES", false, 75.001
		default:
			doc["other_region"] = "ES"
			bad["case"], bad["other_region"], bad["refusals"] = "setup", "PL", 1
		}
		accepted := func() bool {
			data := must(json.Marshal(doc))
			_, _, problems := r.read(data, hub(testedTag), "", "README_SUM")
			return len(problems) == 0 && len(r.placed(data, "PL")) == 0
		}
		if !accepted() {
			t.Fatal(r.Key, "refuses valid evidence")
		}
		for field, value := range bad {
			old := doc[field]
			doc[field] = value
			if accepted() {
				t.Error(r.Key, "accepts a wrong", field)
			}
			doc[field] = old
		}
	}
}
