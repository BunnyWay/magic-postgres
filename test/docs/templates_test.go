package docs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// TestTemplateChecks fills the templates, and runs the two scripts that a
// customer runs before a deploy.
func TestTemplateChecks(t *testing.T) {
	if out, err := exec.Command("sh", "../../templates/check-backup-name_test.sh").CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// TestCLIVersion finds the version of the live tests in the guides, and its name for the
// console. So a customer uses the CLI that the tests proved.
func TestCLIVersion(t *testing.T) {
	const version = platform.HelpVersion
	guides, err := filepath.Glob("../../docs/*.md")
	if err != nil || len(guides) == 0 {
		t.Fatal(guides, err)
	}
	for _, name := range append(guides, "../../README.md") {
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(text), "bunny apps exec") {
			t.Errorf("%s has a command that the CLI %s does not have", name, version)
		}
		if base := filepath.Base(name); base != "README.md" && base != "magic-containers.md" {
			continue
		}
		if !strings.Contains(string(text), "Bunny CLI "+version) || !strings.Contains(string(text), "`npm install -g @bunny.net/cli@"+version+"`") {
			t.Errorf("%s does not name the CLI %s", name, version)
		}
	}
}
