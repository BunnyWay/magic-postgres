package platform

import (
	"strings"
	"testing"
)

func testSpec() Spec {
	return Spec{
		Profile: "magic-test", Region: "DE", StorageRegion: "DE", StorageTier: "ssd",
		Image: PublicRepository + ":19.0-v2.rc1@sha256:" + strings.Repeat("0123456789abcdef", 4),
	}
}

func TestRoundLimit(t *testing.T) {
	if RoundLimit != 1000 {
		t.Errorf("one round can cost %d USD. Only the owner of the budget can change it", RoundLimit)
	}
}

// TestShown has names that Magic Containers showed after a deploy with the name before them.
func TestShown(t *testing.T) {
	const digest = "@sha256:0123"
	for image, want := range map[string]string{
		PublicRepository + ":19.0-v1.rc1": "bunnyway/magic-postgres",
		"registry.example/team/app:v1":    "team/app",
		"pgvector/pgvector:pg19-trixie":   "pgvector/pgvector",
		"postgres:19-trixie":              "library/postgres",
	} {
		if got := Shown(image + digest); got != want+digest {
			t.Errorf("%s: got %s", image, got)
		}
	}
}
