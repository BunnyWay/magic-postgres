package backup

import (
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/settings"
)

func TestArgs(t *testing.T) {
	got := strings.Join(Args("/run/magic-postgres/backup.conf", "info", "--output=json"), " ")
	if want := "--config=/run/magic-postgres/backup.conf --stanza=main info --output=json"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// TestEnvironment holds the rule that Stage 3B needs: an environment variable
// of the backup tool is stronger than its file, so none may reach it.
func TestEnvironment(t *testing.T) {
	got := settings.Strip([]string{"PATH=/bin", "PGBACKREST_REPO1_STORAGE_VERIFY_TLS=n", "PGBACKREST_CONFIG=/x", "PGHOST=a", "S3_SECRET_KEY=" + testKey})
	if !slices.Equal(got, []string{"PATH=/bin"}) {
		t.Errorf("%d variables stay, want only PATH", len(got))
	}
}

func TestRegion(t *testing.T) {
	for endpoint, want := range map[string]string{
		"de-s3.storage.bunnycdn.com":     "de",
		"DE-s3.storage.bunnycdn.com:443": "de",
		"s3.example.com":                 "",
		"-s3.storage.bunnycdn.com":       "",
		"de-s3.example.com":              "",
		"":                               "",
	} {
		if got := Region(endpoint); got != want {
			t.Errorf("%q: %q, want %q", endpoint, got, want)
		}
	}
}
