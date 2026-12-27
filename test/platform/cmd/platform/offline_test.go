package main

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	project = "github.com/BunnyWay/magic-postgres/"
	tree    = "test/platform"
	planner = tree + "/cmd/platform"
	plans   = tree + "/plan"
	pgx     = "github.com/jackc/pgx/v5"
	pebble  = "github.com/letsencrypt/pebble/v2"
)

// planned has all packages of the project in the planning command, with their
// live imports. A new package fails, also if it has no live import itself.
//
// The command uses the budget and the report of the package scale. The same
// package has the load test, which connects. TestNothingLiveIsLinked shows that
// this part does not get into the command.
var planned = map[string][]string{
	planner:        nil,
	plans:          nil,
	tree:           nil,
	tree + "/fake": nil,
	"test/scale":   {pgx, pgx + "/pgconn", "net"},
	"test/writer":  {pgx},
}

// liveFiles has all files below test/platform with live imports, and exactly
// these imports. None of them can be in the planning command.
var liveFiles = map[string][]string{
	tree + "/base/process.go":          {"os/exec"},
	tree + "/bunny/bunny.go":           {"os/exec"},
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
	root := os.DirFS(filepath.Join("..", "..", "..", ".."))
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

// graphProblems follows the imports of the planning command through the project.
func graphProblems(files map[string][]string) (problems []string) {
	found := map[string]map[string]bool{planner: {}}
	for next := []string{planner}; len(next) > 0; next = next[1:] {
		dir := next[0]
		for _, file := range slices.Sorted(maps.Keys(files)) {
			if path.Dir(file) != dir {
				continue
			}
			for _, name := range files[file] {
				if live(name) {
					found[dir][name] = true
					if !slices.Contains(planned[dir], name) {
						problems = append(problems, file+" imports "+name)
					}
				}
				to, ours := strings.CutPrefix(name, project)
				if !ours || found[to] != nil {
					continue
				}
				if _, ok := planned[to]; !ok {
					problems = append(problems, file+" brings "+to+" into the planning command")
					continue
				}
				found[to] = map[string]bool{}
				next = append(next, to)
			}
		}
	}
	// An old exception must not stay.
	for _, dir := range slices.Sorted(maps.Keys(planned)) {
		if found[dir] == nil {
			problems = append(problems, "the planning command does not use "+dir)
		}
		for _, name := range planned[dir] {
			if !found[dir][name] {
				problems = append(problems, dir+" does not import "+name)
			}
		}
	}
	return problems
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
			if to == tree+"/bunny" {
				problems = append(problems, file+" uses the real CLI")
			}
			if file == tree+"/bunny/bunny.go" && strings.HasPrefix(to, tree+"/fake") {
				problems = append(problems, file+" uses the stand-in")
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

// TestNoWayOut keeps the planning command offline, and the live tools apart.
func TestNoWayOut(t *testing.T) {
	files := sources(t, false)
	for _, p := range append(graphProblems(files), treeProblems(files)...) {
		t.Error(p)
	}
}

// TestNoWayOutRefuses adds one wrong import to the real imports.
func TestNoWayOutRefuses(t *testing.T) {
	const command, writer, bunny = planner + "/main.go", "test/writer/writer.go", tree + "/bunny/bunny.go"
	real := sources(t, false)
	for _, c := range []struct {
		check            func(map[string][]string) []string
		file, name, want string
	}{
		{graphProblems, command, "os/exec", command + " imports os/exec"},
		{graphProblems, command, "net/http", command + " imports net/http"},
		{graphProblems, command, "unsafe", command + " imports unsafe"},
		{graphProblems, command, "golang.org/x/sys/unix", command + " imports golang.org/x/sys/unix"},
		{graphProblems, planner + "/new_windows.go", "net", planner + "/new_windows.go imports net"},
		// The exception of one package is not for a different one.
		{graphProblems, tree + "/fake/fake.go", pgx, tree + "/fake/fake.go imports " + pgx},
		{graphProblems, writer, "os/exec", writer + " imports os/exec"},
		{graphProblems, writer, "net", writer + " imports net"},
		{graphProblems, command, project + base, "brings " + base + " into"},
		{graphProblems, command, project + tree + "/bunny", "brings " + tree + "/bunny into"},
		{graphProblems, command, project + tree + "/retention", "brings " + tree + "/retention into"},
		{graphProblems, command, project + tree + "/tls", "brings " + tree + "/tls into"},
		{graphProblems, command, project + tree + "/update", "brings " + tree + "/update into"},
		{graphProblems, writer, project + "internal/backup", "brings internal/backup into"},
		{treeProblems, tree + "/rpo/check.go", "net", tree + "/rpo/check.go has the live imports net"},
		{treeProblems, tree + "/retention/gate.go", "os/exec", tree + "/retention/gate.go has the live imports net, net/http, os/exec"},
		{treeProblems, tree + "/retention/new.go", "net/http", tree + "/retention/new.go has the live imports net/http"},
		{treeProblems, tree + "/rpo/check.go", project + tree + "/bunny", "uses the real CLI"},
		{treeProblems, tree + "/rpo/check.go", project + tree + "/tls", "imports the live TLS canary"},
		{treeProblems, tree + "/rpo/check.go", project + tree + "/tls/witness", "imports the live TLS canary"},
		{treeProblems, tree + "/tls/cmd/witness/main.go", project + tree + "/tls", "imports the live TLS canary"},
		{treeProblems, bunny, project + tree + "/fake", "uses the stand-in"},
	} {
		files := maps.Clone(real)
		files[c.file] = append(slices.Clone(files[c.file]), c.name)
		if got := c.check(files); len(got) != 1 || !strings.Contains(got[0], c.want) {
			t.Errorf("%s with %s: want one problem with %q, got %q", c.file, c.name, c.want, got)
		}
	}
}

const (
	drill    = "test/manualrestore/host"
	liveList = tree + "/live"
	base     = tree + "/base"
	// The next two are the planned places of the shared checks, one package for each
	// subject, and of the test account.
	checks  = tree + "/checks"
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
var noTools = []string{tree + "/bunny", planner, plans, tree + "/fake", liveList, base, checks}

// oldImports has the imports of a tool that must go away. The list only gets shorter:
// move what two tools need to the base or to the shared checks.
var oldImports = map[string][]string{
	tree + "/recoveryguard": {drill, tree + "/reliability", tree + "/retention", tree + "/update"},
	tree + "/reliability":   {drill},
	tree + "/tls":           {drill, tree + "/reliability"},
	tree + "/update":        {drill, tree + "/reliability", tree + "/rpo"},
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
	notForChecks := []string{planner, plans, tree + "/fake", liveList}
	for _, folders := range tools {
		notForChecks = append(notForChecks, folders...)
	}
	notForBase := append(slices.Clone(notForChecks), checks, "test/scale")
	notForForm := append(slices.Clone(notForBase), base, tree+"/bunny")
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
			case (tool != "" || from == liveList) && in(to, plans, tree+"/fake") != "":
				problems = append(problems, file+" imports the planning tool")
			case path.Dir(file) == tree:
				if f := brings(files, to, notForForm...); f != "" {
					problems = append(problems, file+" imports "+to+": the form of the CLI must not need "+f)
				}
			case in(to, account) != "" && in(file, account) == "" && !strings.HasSuffix(file, "_test.go"):
				problems = append(problems, file+" imports the test account, but it is no test")
			case from == base && to != tree: // The form has a stricter rule of its own.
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
		{base + "/runner.go", planner, "the base must not need " + planner},
		{base + "/runner.go", plans, "the base must not need " + plans},
		{base + "/runner.go", tree + "/fake", "the base must not need " + tree + "/fake"},
		{base + "/runner.go", liveList, "the base must not need " + liveList},
		{base + "/runner.go", checks + "/facts", "the base must not need " + checks},
		{base + "/runner_test.go", "test/scale", "the base must not need test/scale"},
		{base + "/runner.go", "test/between", "imports test/between: the base must not need test/scale"},
		{base + "/runner.go", account, "it is no test"},
		{checks + "/facts/facts.go", account, "it is no test"},
		{checks + "/facts/facts.go", tree + "/update", "a shared check must not need " + tree + "/update"},
		{checks + "/facts/facts.go", tree + "/fake", "a shared check must not need " + tree + "/fake"},
		{liveList + "/run.go", tree + "/tls", "the list only starts it"},
		{liveList + "/run.go", tree + "/quickstart", "the list only starts it"},
		{liveList + "/run.go", plans, "imports the planning tool"},
		{tree + "/tls/driver.go", plans, "imports the planning tool"},
		{tree + "/tls/driver_test.go", tree + "/fake", "imports the planning tool"},
		{tree + "/spec.go", "test/scale", "the form of the CLI must not need test/scale"},
		{tree + "/spec.go", "test/between", "imports test/between: the form of the CLI must not need test/scale"},
		{tree + "/spec.go", plans, "the form of the CLI must not need " + plans},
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

// liveCode finds functions that connect, listen, or start a program.
var liveCode = regexp.MustCompile(`(?m) [Tt] ((?:os/exec|plugin|net/http)\..*|os\.StartProcess.*|` +
	`syscall\.(?:StartProcess|forkExec|Exec|[sS]ocket|[cC]onnect|[bB]ind)(?:\..*)?|` +
	`net\.\(\*(?:Dialer|Resolver|ListenConfig|netFD)\)\..*|` + regexp.QuoteMeta(pgx) + `(?:/pgconn)?\.[cC]onnect.*)$`)

// linked builds the planning command, and returns its live functions. An extra
// file is only in the build, and not in the folder.
func linked(t *testing.T, extra string) []string {
	t.Helper()
	dir := t.TempDir()
	here, err := filepath.Abs("extra.go")
	if err != nil {
		t.Fatal(err)
	}
	overlay := map[string]map[string]string{"Replace": {}}
	if extra != "" {
		overlay["Replace"][here] = file(t, "extra.go", []byte(extra))
	}
	text, err := json.Marshal(overlay)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "platform")
	build := exec.CommandContext(t.Context(), "go", "build", "-overlay", file(t, "overlay.json", text), "-o", binary, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	symbols, err := exec.CommandContext(t.Context(), "go", "tool", "nm", binary).Output()
	if err != nil {
		t.Fatal(err)
	}
	// Without its symbols, the program always looks offline.
	if !strings.Contains(string(symbols), " T main.main\n") {
		t.Fatal("the program has no symbols")
	}
	var found []string
	for _, m := range liveCode.FindAllStringSubmatch(string(symbols), -1) {
		found = append(found, m[1])
	}
	return found
}

// TestNothingLiveIsLinked covers what imports cannot show: a call into the live
// part of the package scale, and a process from the package os.
func TestNothingLiveIsLinked(t *testing.T) {
	if found := linked(t, ""); len(found) > 0 {
		t.Errorf("the planning command can go online, or start a program: %q", found)
	}
	for _, c := range []struct{ name, imports, call, want string }{
		{"connect", `"context"; "` + project + `test/scale"`, `scale.Measure(context.Background(), "")`, "net.(*Dialer).DialContext"},
		{"process", `"os"`, `os.StartProcess("", nil, &os.ProcAttr{})`, "syscall.forkExec"},
		{"exec", `"syscall"`, `syscall.Exec("", nil, nil)`, "syscall.Exec"},
		// The compiler puts syscall.Socket into its caller.
		{"socket", `"syscall"`, `syscall.Socket(0, 0, 0)`, "syscall.socket"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// The build has the call. Nothing runs the program.
			found := linked(t, "package main\n\nimport ("+c.imports+")\n\nfunc init() { "+c.call+" }\n")
			if !slices.Contains(found, c.want) {
				t.Errorf("want %s, got %q", c.want, found)
			}
		})
	}
}
