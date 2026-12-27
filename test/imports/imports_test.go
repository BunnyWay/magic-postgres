// Package imports checks which parts of the product, and which live test tools, can use each other.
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

const project = "github.com/BunnyWay/magic-postgres/"

// permitted has each package of the product, with all packages of the project
// that it can import. A new import needs a reason in the commit message.
//
// The tests of a package can import more, but nothing from the folder test.
var permitted = map[string][]string{
	"cmd/magic-postgres": {"internal/backup", "internal/control", "internal/message", "internal/server", "internal/supervisor"},

	"internal/access":     {"internal/tlsconfig"},
	"internal/acmecert":   {"internal/tlsconfig"},
	"internal/alerts":     {"internal/message"},
	"internal/backup":     {"internal/message", "internal/restore", "internal/server", "internal/settings", "internal/start"},
	"internal/collation":  nil,
	"internal/control":    nil,
	"internal/message":    nil,
	"internal/operations": {"internal/alerts", "internal/backup", "internal/control"},
	"internal/restore":    nil,
	"internal/server":     {"internal/access"},
	"internal/settings":   {"internal/acmecert", "internal/alerts", "internal/restore", "internal/tlsconfig"},
	"internal/start":      {"internal/access", "internal/message", "internal/restore", "internal/server"},
	"internal/supervisor": {
		"internal/access", "internal/acmecert", "internal/alerts", "internal/backup", "internal/collation",
		"internal/control", "internal/message", "internal/operations", "internal/restore", "internal/server",
		"internal/settings", "internal/start", "internal/tlsconfig", "internal/tuning",
	},
	"internal/tlsconfig":         nil,
	"internal/tuning":            nil,
	"internal/tuning/capture":    {"internal/tuning"},
	"internal/tuning/cmd/tuning": {"internal/tuning", "internal/tuning/capture"},
}

// TestImports ignores build constraints, so a file for a different system
// counts too.
func TestImports(t *testing.T) {
	found := map[string]map[string]bool{}
	root := os.DirFS(filepath.Join("..", ".."))
	for _, top := range []string{"cmd", "internal"} {
		err := fs.WalkDir(root, top, func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(name, ".go") {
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
			dir := path.Dir(name)
			if found[dir] == nil {
				found[dir] = map[string]bool{}
				if _, ok := permitted[dir]; !ok {
					t.Errorf("%s is a new package: add it to the list in test/imports", dir)
				}
			}
			for _, i := range f.Imports {
				to, ours := strings.CutPrefix(strings.Trim(i.Path.Value, "\"`"), project)
				switch {
				case !ours:
				case strings.HasPrefix(to, "test/"):
					t.Errorf("%s imports %s: the product must not import from the folder test", name, to)
				case strings.HasSuffix(name, "_test.go"):
				default:
					found[dir][to] = true
					if !slices.Contains(permitted[dir], to) {
						t.Errorf("%s has the new import %s: avoid it, or add it to the list in test/imports, "+
							"and give the reason in the commit message", name, to)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// An old permission must not stay.
	for _, dir := range slices.Sorted(maps.Keys(permitted)) {
		if found[dir] == nil {
			t.Errorf("%s does not exist: remove it from the list in test/imports", dir)
			continue
		}
		for _, to := range permitted[dir] {
			if !found[dir][to] {
				t.Errorf("%s does not import %s: remove it from the list in test/imports", dir, to)
			}
		}
	}
}
