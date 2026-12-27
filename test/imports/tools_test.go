package imports

import (
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	tree   = "test/platform"
	pgx    = "github.com/jackc/pgx/v5"
	pebble = "github.com/letsencrypt/pebble/v2"
)

// liveFiles has all files below test/platform with live imports, and exactly
// these imports.
var liveFiles = map[string][]string{
	tree + "/base/process.go":          {"os/exec"},
	tree + "/checks/files/files.go":    {"net", "net/http", "net/url"},
	tree + "/checks/gotest/gotest.go":  {"os/exec"},
	tree + "/live/cmd/live/main.go":    {"os/exec"},
	tree + "/live/run.go":              {"os/exec"},
	tree + "/quickstart/console.go":    {"os/exec", "unsafe"},
	tree + "/quickstart/driver.go":     {"net", "os/exec"},
	tree + "/recoveryguard/zone.go":    {"net/http", "net/url"},
	tree + "/retention/gate.go":        {"net", "net/http"},
	tree + "/retention/inside/main.go": {"os/exec"},
	tree + "/retention/short.go":       {"net/http"},
	tree + "/retention/zone.go":        {"net/http"},
	tree + "/tls/acme.go":              {pgx + "/pgproto3", "net"},
	tree + "/tls/client.go":            {pgx, "net", "net/netip"},
	tree + "/tls/driver.go":            {"net/netip"},
	tree + "/tls/endpoint.go":          {"net/netip"},
	tree + "/tls/long.go":              {"net/netip"},
	tree + "/tls/renewal.go":           {"net"},
	tree + "/tls/spec.go":              {"net/netip"},
	tree + "/tls/store.go":             {"net/netip"},
	tree + "/tls/witness/client.go":    {pgx, pgx + "/pgconn", pgx + "/pgproto3", "net", "net/netip"},
	tree + "/tls/witness/witness.go":   {"net/netip"},

	tree + "/retention/cmd/retention/run.go": {"os/exec"},
	// A test authority, which runs in its own app.
	tree + "/tls/authority/main.go": {pebble + "/acme", pebble + "/ca", pebble + "/db", pebble + "/va", pebble + "/wfe", "net", "net/http", "net/netip"},
}

// live tells if an import can use the network, start a program, or avoid the
// checks of the compiler. All code from outside of the project counts.
func live(name string) bool {
	first, _, _ := strings.Cut(name, "/")
	return name == "os/exec" || first == "net" || name == "plugin" || name == "unsafe" || name == "C" ||
		strings.Contains(first, ".") && !strings.HasPrefix(name, project)
}

// sources has the imports of each Go file below test. It ignores build constraints, so
// a file for a different system counts too.
func sources(t *testing.T, tests bool) map[string][]string {
	t.Helper()
	files := map[string][]string{}
	root := os.DirFS(filepath.Join("..", ".."))
	err := fs.WalkDir(root, "test", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".go") || !tests && strings.HasSuffix(name, "_test.go") {
			return err
		}
		text, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, text, parser.ImportsOnly)
		if err != nil {
			return err
		}
		files[name] = []string{}
		for _, i := range f.Imports {
			files[name] = append(files[name], strings.Trim(i.Path.Value, "\"`"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// treeProblems checks all tools below test/platform, also the separate ones.
func treeProblems(files map[string][]string) (problems []string) {
	found := map[string][]string{}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasPrefix(file, tree+"/") {
			continue
		}
		for _, name := range files[file] {
			if live(name) {
				found[file] = append(found[file], name)
			}
			to := strings.TrimPrefix(name, project)
			// The package witness is only for the tool tls and its second computer.
			own := file == tree+"/tls/cmd/tls/main.go" || to == tree+"/tls/witness" && strings.HasPrefix(file, tree+"/tls/")
			if (to == tree+"/tls" || strings.HasPrefix(to, tree+"/tls/")) && !own {
				problems = append(problems, file+" imports the live TLS canary")
			}
		}
		slices.Sort(found[file])
		if !slices.Equal(found[file], liveFiles[file]) {
			problems = append(problems, file+" has the live imports "+strings.Join(found[file], ", ")+
				", and not "+strings.Join(liveFiles[file], ", "))
		}
	}
	for _, file := range slices.Sorted(maps.Keys(liveFiles)) {
		if files[file] == nil {
			problems = append(problems, file+" does not exist")
		}
	}
	return problems
}

// TestLiveImports shows each file that can use the network or start a program.
func TestLiveImports(t *testing.T) {
	for _, p := range treeProblems(sources(t, false)) {
		t.Error(p)
	}
}

// TestLiveImportsRefuses adds one wrong import to the real imports.
func TestLiveImportsRefuses(t *testing.T) {
	real := sources(t, false)
	for _, c := range []struct {
		file, name, want string
	}{
		{tree + "/rpo/check.go", "net", tree + "/rpo/check.go has the live imports net"},
		{tree + "/retention/gate.go", "os/exec", tree + "/retention/gate.go has the live imports net, net/http, os/exec"},
		{tree + "/retention/new.go", "net/http", tree + "/retention/new.go has the live imports net/http"},
		{tree + "/rpo/check.go", project + tree + "/tls", "imports the live TLS canary"},
		{tree + "/rpo/check.go", project + tree + "/tls/witness", "imports the live TLS canary"},
		{tree + "/tls/cmd/witness/main.go", project + tree + "/tls", "imports the live TLS canary"},
	} {
		files := maps.Clone(real)
		files[c.file] = append(slices.Clone(files[c.file]), c.name)
		if got := treeProblems(files); len(got) != 1 || !strings.Contains(got[0], c.want) {
			t.Errorf("%s with %s: want one problem with %q, got %q", c.file, c.name, c.want, got)
		}
	}
}

const (
	drill    = "test/manualrestore/host"
	liveList = tree + "/live"
	base     = tree + "/base"
	// checks has the shared checks, one package for each subject.
	checks = tree + "/checks"
	// account is the test account. Only tests can import it, so no live tool can take its answers
	// for the ones of the platform.
	account = base + "/standin"
)

// tools has all folders of each live test tool. The crash test is a command of the drill.
var tools = map[string][]string{
	"drill":         {drill, tree + "/rpo"},
	"quickstart":    {tree + "/quickstart"},
	"recoveryguard": {tree + "/recoveryguard"},
	"reliability":   {tree + "/reliability"},
	"retention":     {tree + "/retention"},
	"tls":           {tree + "/tls"},
	"update":        {tree + "/update"},
}

// noTools has all other folders below test/platform.
var noTools = []string{liveList, base, checks}

// oldImports has the imports of a tool that must go away. The list only gets shorter:
// move what two tools need to the base or to the shared checks.
var oldImports = map[string][]string{
	tree + "/recoveryguard": {drill, tree + "/reliability", tree + "/retention", tree + "/update"},
	tree + "/reliability":   {drill},
	tree + "/tls":           {drill, tree + "/reliability"},
}

// in returns the one of these folders that has the package or file, or an empty text.
func in(name string, folders ...string) string {
	for _, f := range folders {
		if name == f || strings.HasPrefix(name, f+"/") {
			return f
		}
	}
	return ""
}

// toolOf returns the tool that has the package or file, and its folder.
func toolOf(name string) (tool, folder string) {
	for tool, folders := range tools {
		if f := in(name, folders...); f != "" {
			return tool, f
		}
	}
	return "", ""
}

// brings returns the first of these folders that a package needs, also through other
// packages of the project. The package itself counts too.
func brings(files map[string][]string, from string, folders ...string) string {
	seen := map[string]bool{from: true}
	for next := []string{from}; len(next) > 0; next = next[1:] {
		if f := in(next[0], folders...); f != "" {
			return f
		}
		for _, file := range slices.Sorted(maps.Keys(files)) {
			if path.Dir(file) != next[0] || strings.HasSuffix(file, "_test.go") {
				continue
			}
			for _, name := range files[file] {
				if to, ours := strings.CutPrefix(name, project); ours && !seen[to] {
					seen[to] = true
					next = append(next, to)
				}
			}
		}
	}
	return ""
}

// toolProblems keeps each tool alone, so a change of one tool cannot break a different one.
// The files are with their tests.
func toolProblems(files, old map[string][]string) (problems []string) {
	used, unknown := map[string]bool{}, map[string]bool{}
	notForChecks := []string{liveList}
	for _, folders := range tools {
		notForChecks = append(notForChecks, folders...)
	}
	notForBase := append(slices.Clone(notForChecks), checks, "test/scale")
	notForForm := append(slices.Clone(notForBase), base)
	for _, file := range slices.Sorted(maps.Keys(files)) {
		tool, from := toolOf(file)
		if from == "" {
			from = in(file, noTools...)
		}
		if dir := path.Dir(file); from == "" && dir != tree && in(dir, tree) != "" && !unknown[dir] {
			unknown[dir] = true
			problems = append(problems, dir+" is new: add it to the list of the tools, or to the other folders")
		}
		for _, name := range files[file] {
			to, ours := strings.CutPrefix(name, project)
			if !ours {
				continue
			}
			other, folder := toolOf(to)
			switch {
			case other != "" && other != tool && (tool != "" || from == liveList) && slices.Contains(old[from], folder):
				used[from+" "+folder] = true
			case tool != "" && other != "" && other != tool:
				problems = append(problems, file+" imports the tool "+other)
			case from == liveList && other != "":
				problems = append(problems, file+" imports the tool "+other+", but the list only starts it")
			case path.Dir(file) == tree:
				if f := brings(files, to, notForForm...); f != "" {
					problems = append(problems, file+" imports "+to+": the form of the CLI must not need "+f)
				}
			case in(to, account) != "" && path.Dir(file) != account && !strings.HasSuffix(file, "_test.go"):
				problems = append(problems, file+" imports the test account, but it is no test")
			case from == base && to != tree && to != base && to != account: // Each has its own report.
				if f := brings(files, to, notForBase...); f != "" {
					problems = append(problems, file+" imports "+to+": the base must not need "+f)
				}
			case from == checks && to != base && to != tree: // Both have a stricter rule of their own.
				if f := brings(files, to, notForChecks...); f != "" {
					problems = append(problems, file+" imports "+to+": a shared check must not need "+f)
				}
			}
		}
	}
	for _, from := range slices.Sorted(maps.Keys(old)) {
		for _, folder := range old[from] {
			if !used[from+" "+folder] {
				problems = append(problems, from+" does not import "+folder+" any more: remove the exception")
			}
		}
	}
	return problems
}

func TestToolsAreSeparate(t *testing.T) {
	for _, p := range toolProblems(sources(t, true), oldImports) {
		t.Error(p)
	}
}

// TestToolsAreSeparateRefuses adds one wrong import to the real imports.
func TestToolsAreSeparateRefuses(t *testing.T) {
	real := sources(t, true)
	real["test/between/between.go"] = []string{project + "test/scale"}
	for _, c := range []struct{ file, name, want string }{
		{tree + "/quickstart/driver.go", drill, "imports the tool drill"},
		{tree + "/quickstart/new_test.go", tree + "/rpo", "imports the tool drill"},
		{tree + "/tls/cmd/tls/main.go", tree + "/update", "imports the tool update"},
		{tree + "/rpo/check.go", tree + "/tls/authority", "imports the tool tls"},
		{drill + "/gate.go", tree + "/retention", "imports the tool retention"},
		{base + "/runner.go", drill, "the base must not need " + drill},
		{base + "/runner.go", liveList, "the base must not need " + liveList},
		{base + "/runner.go", checks + "/facts", "the base must not need " + checks},
		{base + "/runner_test.go", "test/scale", "the base must not need test/scale"},
		{base + "/runner.go", "test/between", "imports test/between: the base must not need test/scale"},
		{base + "/runner.go", account, "it is no test"},
		{checks + "/facts/facts.go", account, "it is no test"},
		{tree + "/live/run.go", account, "it is no test"},
		{"test/scale/new.go", account, "it is no test"},
		{account + "/new/new.go", account, "it is no test"},
		{account + "/account.go", tree + "/update", "the base must not need " + tree + "/update"},
		{checks + "/facts/facts.go", tree + "/update", "a shared check must not need " + tree + "/update"},
		{liveList + "/run.go", tree + "/tls", "the list only starts it"},
		{liveList + "/run.go", tree + "/quickstart", "the list only starts it"},
		{tree + "/spec.go", "test/scale", "the form of the CLI must not need test/scale"},
		{tree + "/spec.go", "test/between", "imports test/between: the form of the CLI must not need test/scale"},
		{tree + "/tls/driver.go", account, "it is no test"},
		{tree + "/new/new.go", tree, tree + "/new is new"},
	} {
		files := maps.Clone(real)
		files[c.file] = append(slices.Clone(files[c.file]), project+c.name)
		if got := toolProblems(files, oldImports); len(got) != 1 || !strings.Contains(got[0], c.want) {
			t.Errorf("%s with %s: want one problem with %q, got %q", c.file, c.name, c.want, got)
		}
	}
	for file, name := range map[string]string{
		tree + "/tls/driver.go":      base,
		tree + "/tls/driver_test.go": account,
		checks + "/facts/facts.go":   "test/scale",
		checks + "/load/load.go":     base,
	} {
		files := maps.Clone(real)
		files[file] = append(slices.Clone(files[file]), project+name)
		if got := toolProblems(files, oldImports); len(got) > 0 {
			t.Errorf("%s with %s is permitted, got %q", file, name, got)
		}
	}
	old := maps.Clone(oldImports)
	old[tree+"/quickstart"] = []string{drill}
	if got := toolProblems(real, old); len(got) != 1 || !strings.Contains(got[0], "remove the exception") {
		t.Errorf("an exception that nothing uses: %q", got)
	}
}
