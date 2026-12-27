package docs

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/settings"
)

const (
	hubPage = "docs/docker-hub.md"
	// The limits of Docker Hub for the text of the page and the short text. They count
	// characters, and we count bytes, which are never fewer.
	pageLimit, shortLimit = 25000, 100
	// The address of a file of this repository.
	repository = "https://github.com/BunnyWay/magic-postgres/blob/main/"
)

var (
	// Each target of a link or an image, also with a title, and in HTML.
	hubLink   = regexp.MustCompile(`\]\(\s*<?([^\s>)]*)|(?i:\b(?:href|src)\s*=\s*["']?)([^\s"'>]*)`)
	shortText = regexp.MustCompile(`org\.opencontainers\.image\.description="([^"]*)"`)
)

// hubLinks returns the targets of all links on the page.
func hubLinks(text string) (found []string) {
	text = codeBlock.ReplaceAllString(text, "")
	for _, m := range append(hubLink.FindAllStringSubmatch(text, -1), reference.FindAllStringSubmatch(text, -1)...) {
		found = append(found, strings.Join(m[1:], ""))
	}
	return found
}

func absolute(link string) bool { return strings.HasPrefix(link, "https://") }

// TestDockerHubPage checks the text that the release puts on Docker Hub. The test for
// public texts also reads it, without an exception.
func TestDockerHubPage(t *testing.T) {
	page, ok := publicTexts(t, "../..")[hubPage]
	if !ok || exceptions[hubPage] != nil {
		t.Fatal("the test for public texts does not read the page, or has an exception for it")
	}
	if updated, err := settings.UpdateTables(page); err != nil || updated != page {
		t.Errorf("the settings tables are old: run `make generate` (%v)", err)
	}
	// The README leads to the tables, and has no copy of them.
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(links("README.md", string(readme)), hubPage+"#settings") {
		t.Errorf("the README has no link to the settings in %s", hubPage)
	}
	if strings.Contains(string(readme), "<!-- settings:") || strings.Contains(string(readme), "| Setting | Default |") {
		t.Error("the README has a copy of the settings tables")
	}
	if len(page) > pageLimit {
		t.Errorf("the page has %d bytes, and the limit is %d", len(page), pageLimit)
	}
	status, _, _ := strings.Cut(strings.TrimPrefix(page, "# Magic Postgres\n\n"), "\n\n")
	for _, part := range []string{"not an official bunny.net project at the moment", "tested", "you can use it", "issue", "nobody commits to support, maintenance, or a response time"} {
		if !strings.Contains(status, part) {
			t.Errorf("the page does not start with the status %q: %s", part, status)
		}
	}

	links := hubLinks(page)
	if !slices.Contains(links, strings.TrimSuffix(repository, "/blob/main/")) {
		t.Error("the page has no link to the repository")
	}
	for _, l := range links {
		if !absolute(l) {
			t.Errorf("the link %s is not absolute", l)
		}
		if file, ok := strings.CutPrefix(l, repository); ok && (forMaintainers(file) || broken("../..", "README.md", "[a]("+file+")") != nil) {
			t.Errorf("the link %s leads to no file or heading, or to a text for maintainers", l)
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
	if len(short) > shortLimit || !strings.Contains(short, "tested. Not an official bunny.net project now. Issues welcome.") || forbidden(short) != nil {
		t.Errorf("the short text is too long, has no status, or has a forbidden text: %s", short)
	}
}

// TestRelativeLinks finds a link that does not work on Docker Hub, in each form.
func TestRelativeLinks(t *testing.T) {
	for _, text := range []string{"[a](docs/a.md)", "[a](#b)", "[a](/b)", `[a](b.md "Title")`, "[a](<b.md>)", "![a](b.png)",
		"[a][b]\n\n[b]: b.md", `<a href="b.md">a</a>`, "<img src=b.png>", "[a](http://example.com)"} {
		if !slices.ContainsFunc(hubLinks(text), func(l string) bool { return !absolute(l) }) {
			t.Errorf("%q: the relative link is not found", text)
		}
	}
}
