package docs

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const agents, contributing = "AGENTS.md", "CONTRIBUTING.md"

var (
	inlineCode = regexp.MustCompile("`([^`\n]+)`")
	makeCall   = regexp.MustCompile(`\bmake ([a-z][\w-]*)`)
	// mapRow is the first cell of a row in a table.
	mapRow = regexp.MustCompile(`(?m)^\| ([^|]+) \|`)
	// rootFile is a file such as Makefile, which has no ending.
	rootFile = regexp.MustCompile(`^[A-Z]\w*file$`)
)

// guideFaults compares the guide for agents with the files below root.
func guideFaults(root string) (faults []string, err error) {
	texts := map[string]string{}
	for _, name := range []string{agents, contributing, "Makefile"} {
		text, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return nil, err
		}
		texts[name] = string(text)
	}
	// A path has a slash, or is a file in the root. TestLinks checks the links.
	for _, code := range inlineCode.FindAllStringSubmatch(texts[agents], -1) {
		for _, word := range strings.Fields(code[1]) {
			word = strings.TrimSuffix(word, "/...")
			if !strings.Contains(word, "/") && !slices.Contains([]string{".md", ".go", ".sh"}, path.Ext(word)) && !rootFile.MatchString(word) {
				continue
			}
			if _, err := os.Stat(filepath.Join(root, word)); err != nil {
				faults = append(faults, agents+" names a missing path: "+word)
			}
		}
		for _, call := range makeCall.FindAllStringSubmatch(code[1], -1) {
			if !strings.Contains("\n"+texts["Makefile"], "\n"+call[1]+":") {
				faults = append(faults, agents+" names a missing command: make "+call[1])
			}
		}
	}
	// Only a row of the two maps counts, and not a sentence or a different table. A map
	// is the table with the column Folder in its section, up to the next empty line.
	mapped := map[string]bool{}
	for name, title := range map[string]string{agents: "Test tools", contributing: "Structure"} {
		_, section, _ := strings.Cut(texts[name], "\n## "+title+"\n")
		section, _, _ = strings.Cut(section, "\n## ")
		_, table, _ := strings.Cut(section, "\n| Folder |")
		table, _, _ = strings.Cut(table, "\n\n")
		for _, row := range mapRow.FindAllStringSubmatch(table, -1) {
			for _, folder := range inlineCode.FindAllStringSubmatch(row[1], -1) {
				mapped[folder[1]] = true
			}
		}
	}
	for _, top := range []string{"internal", "test", "tools"} {
		err := fs.WalkDir(os.DirFS(root), top, func(name string, _ fs.DirEntry, err error) error {
			if parts := strings.SplitN(name, "/", 3); err == nil && path.Ext(name) == ".go" && len(parts) == 3 {
				if folder := parts[0] + "/" + parts[1]; !mapped[folder] {
					mapped[folder] = true // One error for each folder.
					faults = append(faults, folder+" is in neither map: add it to "+agents+" for a test tool, or to "+contributing)
				}
			}
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return faults, nil
}

// TestAgentGuide finds a map that the files left behind.
func TestAgentGuide(t *testing.T) {
	faults, err := guideFaults("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range faults {
		t.Error(f)
	}
	if text, err := os.ReadFile("../../CLAUDE.md"); err != nil || string(text) != "@AGENTS.md\n" {
		t.Errorf("CLAUDE.md must have only the line @AGENTS.md: %q %v", text, err)
	}
}

// TestAgentGuideFaults plants one fault of each kind.
func TestAgentGuideFaults(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		agents: "Run `make test` and `make gone`, and read the `Makefile` and the `Dockefile`.\nRead `test/a/a.go`, `test/a/gone.go`, and `go test ./test/gone/...`.\n" +
			"The folder `tools/sentence` is in no table.\n\n## Test tools\n\n| Folder | |\n|---|---|\n| `test/a` | |\n\n| Part | |\n|---|---|\n| `test/shared` | |\n\n## Which tests to run\n\n| `internal/planted` | |\n",
		contributing:             "\n## Structure\n\n| Folder | |\n|---|---|\n| `internal/a`, `internal/b` | |\n",
		"Makefile":               "test:\n",
		"internal/a/a.go":        "",
		"internal/b/deep/b.go":   "",
		"internal/planted/p.go":  "",
		"test/a/a.go":            "",
		"test/shared/s.go":       "",
		"test/text/README.md":    "",
		"tools/sentence/main.go": "",
	} {
		name = filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	faults, err := guideFaults(root)
	want := []string{"make gone", "Dockefile", "test/a/gone.go", "./test/gone", "internal/planted ", "test/shared ", "tools/sentence "}
	if err != nil || len(faults) != len(want) {
		t.Fatalf("got %q, %v", faults, err)
	}
	for i, w := range want {
		if !strings.Contains(faults[i]+" ", w) {
			t.Errorf("want a fault for %s, got %q", w, faults[i])
		}
	}
}
