package docs

import (
	"os/exec"
	"testing"
)

// TestTemplateChecks fills the templates, and runs the two scripts that a
// customer runs before a deploy.
func TestTemplateChecks(t *testing.T) {
	if out, err := exec.Command("sh", "../../templates/check-backup-name_test.sh").CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}
