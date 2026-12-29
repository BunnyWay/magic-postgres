package supervisor

import (
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/settings"
)

// TestMissingSecret names only the secret of our templates. Every other value can
// be a real passphrase, for example of an older database.
func TestMissingSecret(t *testing.T) {
	if text := missingSecret("SECRET_BACKUP_PASSPHRASE"); !strings.Contains(text, "did not have SECRET_BACKUP_PASSPHRASE when") {
		t.Error(text)
	}
	if text := missingSecret("SECRET_HUNTER2"); !strings.HasPrefix(text, settings.BackupPassphrase+" ") || !strings.Contains(text, "did not have the secret that bunny.jsonc names for this setting.") || strings.Contains(text, "HUNTER2") {
		t.Error(text)
	}
}
