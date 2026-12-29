package docs

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/settings"
)

// The limit of Docker Hub for the short text. It counts characters, and we count bytes, which
// are never fewer.
const shortLimit = 100

var (
	shortText = regexp.MustCompile(`org\.opencontainers\.image\.description="([^"]*)"`)
	// The tag of our image, also in a command. A digest or a placeholder is no tag.
	imageTag = regexp.MustCompile(`bunnyway/magic-postgres:(\w[\w.-]*)`)
	// The newest release is the first one in the changelog.
	newestRelease = regexp.MustCompile(`(?m)^## (.+)$`)
	// An address of this repository that shows a different text after the next change.
	movingLink = regexp.MustCompile(`BunnyWay/magic-postgres/(?:blob|tree|raw|main)\b[^)\s]*`)
	readmeLink = regexp.MustCompile(`\]\(https://github\.com/BunnyWay/magic-postgres/blob/[0-9a-f]{40}/README\.md\)`)
)

// TestReadmeForDockerHub checks the README, which is also the page on Docker Hub. The test of the
// release scripts makes this page, and checks its links and its length.
func TestReadmeForDockerHub(t *testing.T) {
	page := publicTexts(t, "../..")["README.md"]
	if updated, err := settings.UpdateTables(page); err != nil || updated != page {
		t.Errorf("the settings tables are old: run `make generate` (%v)", err)
	}
	status, _, _ := strings.Cut(strings.TrimPrefix(page, "# Magic Postgres\n\n"), "\n\n")
	for _, part := range []string{"We maintain Magic Postgres", "tested", "ready to use", "unofficial bunny.net project"} {
		if !strings.Contains(status, part) {
			t.Errorf("the page does not start with the status %q: %s", part, status)
		}
	}
	if !strings.Contains(page, "](https://github.com/BunnyWay/magic-postgres)") {
		t.Error("the page has no link to the repository")
	}
	if found := movingLink.FindAllString(page, -1); found != nil {
		t.Errorf("use the path of the file, so that the release can fix its commit: %q", found)
	}
}

// TestReleaseTag finds a text for customers that starts a different image than the newest release
// of the changelog. The README, the guides and the templates of one commit are for one release.
func TestReleaseTag(t *testing.T) {
	texts := publicTexts(t, "../..")
	newest := newestRelease.FindStringSubmatch(texts["CHANGELOG.md"])
	if newest == nil {
		t.Fatal("the changelog has no release")
	}
	for _, name := range []string{"README.md", "docs/magic-containers.md", "templates/sidecar/app.template.jsonc", "templates/standalone/app.template.jsonc", "templates/standalone/external.template.jsonc"} {
		if !imageTag.MatchString(texts[name]) {
			t.Errorf("%s names no image", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		if name != "README.md" && !strings.HasPrefix(name, "docs/") && !strings.HasSuffix(name, ".jsonc") {
			continue
		}
		for _, m := range imageTag.FindAllStringSubmatch(texts[name], -1) {
			if m[1] != newest[1] {
				t.Errorf("%s uses the image %s, and the changelog starts with %s", name, m[1], newest[1])
			}
		}
	}
}

// TestReleaseLinks finds a release without the link to its README at its commit. Only the newest
// entry can miss it, because a commit cannot contain its own name.
func TestReleaseLinks(t *testing.T) {
	text, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	for i, entry := range strings.Split(string(text), "\n## ")[1:] {
		release, _, _ := strings.Cut(entry, "\n")
		if i > 0 && !readmeLink.MatchString(entry) {
			t.Errorf("the entry of %s has no link to its README at a commit", release)
		}
	}
}

// TestPinnedCopy finds a guide with a copy of the newest files. The guide of a release stays, but
// the templates of main can already name the next image. The release does the same for the README.
func TestPinnedCopy(t *testing.T) {
	const pinned = "git clone https://github.com/BunnyWay/magic-postgres && git -C magic-postgres checkout REVISION"
	guides, err := filepath.Glob("../../docs/*.md")
	if err != nil || len(guides) == 0 {
		t.Fatal("no guides", err)
	}
	for _, name := range guides {
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ReplaceAll(string(text), pinned, ""), " clone ") {
			t.Errorf("%s has a copy of the repository without a revision: use %q", name, pinned)
		}
	}
}

// TestDockerHubShortText checks the description of the image, which is also the short text.
func TestDockerHubShortText(t *testing.T) {
	dockerfile, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	found := shortText.FindAllStringSubmatch(string(dockerfile), -1)
	if len(found) != 1 {
		t.Fatalf("the Dockerfile has %d descriptions", len(found))
	}
	short := found[0][1]
	if len(short) > shortLimit || !strings.HasPrefix(short, "Tested ") || !strings.Contains(short, "ready to use. Unofficial bunny.net project. Issues welcome.") || forbidden(short) != nil {
		t.Errorf("the short text is too long, has no status, or has a forbidden text: %s", short)
	}
}
