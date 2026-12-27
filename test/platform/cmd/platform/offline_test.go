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
	tree:           nil,
	tree + "/fake": nil,
	"test/scale":   {pgx, pgx + "/pgconn", "net"},
	"test/writer":  {pgx},
}

// liveFiles has all files below test/platform with live imports, and exactly
// these imports. None of them can be in the planning command.
var liveFiles = map[string][]string{
	tree + "/bunny/bunny.go":           {"os/exec"},
	tree + "/live/cmd/live/main.go":    {"os/exec"},
	tree + "/live/run.go":              {"os/exec"},
	tree + "/quickstart/console.go":    {"os/exec", "unsafe"},
	tree + "/quickstart/driver.go":     {"os/exec"},
	tree + "/recoveryguard/zone.go":    {"net/http", "net/url"},
	tree + "/retention/gate.go":        {"net", "net/http"},
	tree + "/retention/gotest.go":      {"os/exec"},
	tree + "/retention/inside/main.go": {"os/exec"},
	tree + "/retention/zone.go":        {"net", "net/http", "net/url"},
	tree + "/tls/acme.go":              {pgx + "/pgproto3", "net"},
	tree + "/tls/client.go":            {pgx, pgx + "/pgconn", "net", "net/netip"},
	tree + "/tls/driver.go":            {"net/netip"},
	tree + "/tls/endpoint.go":          {"net/netip"},
	tree + "/tls/long.go":              {"net/netip"},
	tree + "/tls/renewal.go":           {"net"},
	tree + "/tls/spec.go":              {"net/netip"},
	tree + "/tls/store.go":             {"net/netip"},
	tree + "/tls/witness/client.go":    {pgx + "/pgproto3", "net", "net/netip"},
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

// sources has the imports of each Go file below test, without tests. It ignores
// build constraints, so a file for a different system counts too.
func sources(t *testing.T) map[string][]string {
	t.Helper()
	files := map[string][]string{}
	root := os.DirFS(filepath.Join("..", "..", "..", ".."))
	err := fs.WalkDir(root, "test", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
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
	files := sources(t)
	for _, p := range append(graphProblems(files), treeProblems(files)...) {
		t.Error(p)
	}
}

// TestNoWayOutRefuses adds one wrong import to the real imports.
func TestNoWayOutRefuses(t *testing.T) {
	const command, writer, bunny = planner + "/main.go", "test/writer/writer.go", tree + "/bunny/bunny.go"
	real := sources(t)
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
