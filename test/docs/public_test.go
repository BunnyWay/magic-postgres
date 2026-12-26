package docs

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// exceptions are the files that still have a forbidden text, with its kinds. All
// other rules apply to these files too. Remove a kind together with its last text.
var exceptions = map[string][]string{
	"README.md":                                    {"commit", "date of a run", "link for maintainers", "old test image", "private image", "promise of support"},
	"docs/backup-identity.md":                      {"commit", "date of a run", "old test image", "private image"},
	"docs/backups.md":                              {"commit", "link for maintainers", "private image"},
	"docs/magic-containers.md":                     {"commit", "link for maintainers", "old test image", "private image"},
	"docs/messages.md":                             {"commit", "old test image"},
	"docs/outside.md":                              {"private image"},
	"docs/restore.md":                              {"commit", "date of a run", "private image"},
	"docs/sort-order.md":                           {"promise of support"},
	"docs/support.md":                              {"commit", "date of a run", "link for maintainers", "old test image", "private image", "promise of support"},
	"internal/tuning/README.md":                    {"budget", "commit", "date of a run"},
	"templates/sidecar/app.template.jsonc":         {"private image"},
	"templates/standalone/app.template.jsonc":      {"private image"},
	"templates/standalone/external.template.jsonc": {"private image"},
	"test/manualrestore/host/README.md":            {"budget", "commit", "date of a run", "digest", "internal ID", "private image"},
	"test/platform/README.md":                      {"budget", "old test image", "private image"},
	"test/platform/recoveryguard/NATIVE.md":        {"commit", "internal ID", "private image"},
	"test/platform/recoveryguard/README.md":        {"commit", "digest", "internal ID", "private image"},
	"test/platform/reliability/README.md":          {"commit", "date of a run", "digest", "internal ID", "private image"},
	"test/platform/rpo/README.md":                  {"budget", "commit", "date of a run", "digest", "internal ID", "private image"},
	"test/platform/testdata/answers/README.md":     {"date of a run", "old test image"},
	"test/platform/tls/README.md":                  {"commit", "date of a run", "digest", "private image"},
	"test/platform/update/README.md":               {"commit", "date of a run", "digest", "internal ID", "old test image", "private image"},
	"test/scale/README.md":                         {"budget", "commit"},
	"test/tuning/README.md":                        {"commit", "date of a run", "digest", "private image"},
}

const (
	maintainers = "docs/maintainers"
	// Only CONTRIBUTING.md and the folder itself lead to the texts for maintainers.
	linkKind = "link for maintainers"
)

// rule is one kind of text that a public text does not have.
type rule struct {
	name  string
	found *regexp.Regexp
	// allowed is a part of a match that makes it correct.
	allowed *regexp.Regexp
	// negated tells that the match is correct with a "not" in it, or before it in the
	// same sentence.
	negated bool
}

const months = `(?:January|February|March|April|May|June|July|August|September|October|November|December|Jan|Feb|Mar|Apr|Jun|Jul|Aug|Sept?|Oct|Nov|Dec)`

// gap is the space between two words of a command, also on two lines.
const gap = `(?:[ \t]|\\\n)+`

// rules find the common forms of a forbidden text, and not each possible sentence.
// So a green test does not replace the review of a text. If a review finds a
// different form, add it here and to TestForbiddenTexts.
var rules = []rule{
	// After a word like "commit", each hash counts. Alone, a hash has a digit and a
	// letter, or starts with a zero. Other numbers and words are no hash. The names of
	// change files start with many zeros.
	{name: "commit", found: regexp.MustCompile(`(?i:\b(?:commits?|revisions?|sha|hash|HEAD)\b[\s:=/#"'\x60(]*(?:(?:is|was|from|of|on|at)\s+)?["'\x60(]*[0-9a-f]{7,40}\b)|\b[0-9a-f]{7,40}\b`),
		allowed: regexp.MustCompile(`^(?:[1-9][0-9]*|0000[0-9]*|0123456789|[a-f]+|ed25519)$`)},
	{name: "digest", found: regexp.MustCompile(`sha256:[0-9a-f]{6,}`), allowed: regexp.MustCompile(`:0+$`)},
	// Each example uses a day from before the project, so it cannot be the day of a
	// run. The CLI needs the version of its file format, and Go writes a format as 2006-01-02.
	{name: "date of a run", found: regexp.MustCompile(`\b[0-9]{1,2}\.? ` + months + `\b|\b` + months + `\.? [0-9]{1,4}\b|(?:"version": ")?\b20[0-9]{2}-[0-9]{2}-[0-9]{2}|\b20[0-9]{6}[-T][0-9]{4,6}`),
		allowed: regexp.MustCompile(`^"version"|^2025-01-31$|^2006-?01-?02`)},
	{name: "private image", found: regexp.MustCompile(`(?i)\bghcr\.io/bunnyway/[\w./-]+|\bmagic-postgres-candidate\b|\bprivate\s+(?:test|candidate)|\bcandidate\s+image|\bthe\s+candidate\b`)},
	{name: "old test image", found: regexp.MustCompile(`(?i)\bold(?:er)?\s+test\s+image|\bcanary\b`)},
	// The test tools have options and fields with these names.
	{name: "budget", found: regexp.MustCompile(`(?i)[-"]?\b(?:budgets?|allowances?)\b(?:-usd|")?|\b[0-9]+ USD\b`), allowed: regexp.MustCompile(`^-allowance-usd$|^"(?:budget|allowance)"$`)},
	{name: "internal ID", found: regexp.MustCompile(`(?i)\bregistry(?:\s+ID)?["'\x60:=\s]+[0-9]+\b|\bt_[0-9a-f]{8}\b|\bfactory\b|/home/[a-z]`)},
	// The prefix of a tool, or its invented name, is no real resource.
	{name: "internal ID", found: regexp.MustCompile(`\b(?:mpg|magic-pg)-[a-z0-9-]*[a-z0-9]`), allowed: regexp.MustCompile(`^mpg-[a-z]{3}$|-abcdefghijkl$`)},
	// The ID of an app, alone or in a command or an address. A placeholder is in capital letters.
	{name: "internal ID", found: regexp.MustCompile(`\bapp_[\w-]*[0-9][\w-]*`)},
	{name: "internal ID", found: regexp.MustCompile(`(?:\bbunny apps link(?:` + gap + `(?:-f|--force))*` + gap +
		`|\bbunny apps (?:[^\n\x60]|\\\n)*?--id(?:=|` + gap + `)|/mc/apps/)["']?\w[\w-]*`),
		allowed: regexp.MustCompile(`[\s=/"'][A-Z][A-Z0-9_]*$`)},
	// The value of a setting is a placeholder in capital letters. The guide creates one
	// zone with an invented name. The rule above checks the prefix of a tool.
	{name: "name of a storage zone", found: regexp.MustCompile(`S3_BUCKET["'\x60]?\s*[:=]\s*["'\x60]?[\w.-]+|(?i:\bzones\s+(?:create|credentials|delete)\s+|\bzone\s+(?:name\s+)?["'\x60])[\w.-]+`),
		allowed: regexp.MustCompile(`[:=\s"'\x60][A-Z][A-Z0-9_]*$|\smy-db-backups$|\x60mpg-`)},
	{name: "promise of support", negated: true, found: regexp.MustCompile(
		`(?i)\b(?:supported|maintained|guaranteed?|production[- ]ready|support\s+(?:period|team)|response\s+time|SLA|LTS)\b` +
			// "We fully support", "bunny.net will provide free support"
			`|\b(?:we|bunny\.net|BunnyWay|(?:the|our)\s+(?:team|maintainers))(?:['’]ll)?\s+(?:(?:will|can|do|also|always|[a-z]+ly)\s+)*` +
			`(?:supports?|maintains?|fix(?:es)?|answers?|(?:provides?|offers?|gives?|includes?|promises?|commits?\s+to)\s+(?:[a-z0-9/-]+\s+){0,3}(?:support|maintenance|help|fixes|updates|answers?))\b` +
			// "Support is available", "with free support", "support for this template"
			`|\bsupport\s+(?:is|will\s+be)\s+(?:[a-z]+ly\s+)?(?:available|included|provided|offered|free)\b` +
			`|\b(?:with|includes?|get|contact|free|full|commercial|paid|24/7)\s+(?:our\s+|free\s+|full\s+|bunny\.net\s+)*support\b` +
			`|\bsupport\s+for\s+(?:this|the|our)\s+(?:template|image|project|repository|database)\b`)},
	// "Official Postgres image" is the name of a different image.
	{name: "promise of support", negated: true, found: regexp.MustCompile(`(?i)\bofficial(?:ly)?\b(?:[\s-]+(?:(?:docker|postgres|postgresql)\s+)*images?\b)?`),
		allowed: regexp.MustCompile(`(?i)image`)},
}

var (
	negation    = regexp.MustCompile(`(?i)\b(?:not|no|never|nobody|without|cannot|nor)\b`)
	sentenceEnd = regexp.MustCompile(`[.!?:]\s|[|\n]`)
)

// forbidden returns each forbidden text, with the kind of its rule.
func forbidden(text string) (found []string) {
	for _, r := range rules {
		for _, at := range r.found.FindAllStringIndex(text, -1) {
			match := text[at[0]:at[1]]
			if r.allowed != nil && r.allowed.MatchString(match) {
				continue
			}
			before := text[:at[0]]
			if ends := sentenceEnd.FindAllStringIndex(before, -1); ends != nil {
				before = before[ends[len(ends)-1][1]:]
			}
			if r.negated && negation.MatchString(before+match) {
				continue
			}
			found = append(found, r.name+": "+match)
		}
	}
	return found
}

// publicTexts returns all READMEs and guides, the templates, and the messages.
func publicTexts(t *testing.T, root string) map[string]string {
	t.Helper()
	texts := map[string]string{}
	err := fs.WalkDir(os.DirFS(root), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name == ".git" || name == "plans" || name == maintainers {
				return fs.SkipDir
			}
			return nil
		}
		guide := path.Ext(name) == ".md"
		code := path.Ext(name) == ".go" && !strings.HasSuffix(name, "_test.go") &&
			(strings.HasPrefix(name, "internal/") || strings.HasPrefix(name, "cmd/"))
		if !guide && !code && !strings.HasPrefix(name, "templates/") {
			return nil
		}
		text, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return err
		}
		texts[name] = string(text)
		if code {
			texts[name], err = literals(text)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return texts
}

// literals returns the texts of a Go file, one on each line. Only they can reach a customer.
func literals(source []byte) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "", source, 0)
	if err != nil {
		return "", err
	}
	var all strings.Builder
	ast.Inspect(file, func(n ast.Node) bool {
		if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
			text, _ := strconv.Unquote(l.Value) // The parser accepted it.
			all.WriteString(text + "\n")
		}
		return true
	})
	return all.String(), nil
}

// TestPublicTexts refuses texts that a stranger cannot use, and promises that
// nobody made. It finds common forms, and not every possible sentence.
func TestPublicTexts(t *testing.T) {
	texts := publicTexts(t, "../..")
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		found := forbidden(texts[name])
		if slices.ContainsFunc(links(name, texts[name]), forMaintainers) && name != "CONTRIBUTING.md" {
			found = append(found, linkKind+": "+maintainers)
		}
		kinds := map[string]bool{}
		for _, f := range found {
			kind, _, _ := strings.Cut(f, ": ")
			kinds[kind] = true
			if !slices.Contains(exceptions[name], kind) {
				t.Errorf("%s has a forbidden text: %s", name, f)
			}
		}
		for _, kind := range exceptions[name] {
			if !kinds[kind] {
				t.Errorf("%s has no %q now. Remove it from the exceptions.", name, kind)
			}
		}
	}
	for name := range exceptions {
		if _, ok := texts[name]; !ok {
			t.Errorf("%s does not exist. Remove its exception.", name)
		}
	}
}

// TestForbiddenTexts puts each kind of forbidden text into a file.
func TestForbiddenTexts(t *testing.T) {
	for _, c := range []struct{ file, kind, text string }{
		{"README.md", "commit", "From commit `1a2b3c4`."},
		{"docs/a.md", "commit", "The image 0123456789ab can do less."},
		{"docs/a.md", "commit", "Tested on commit 0920654."},
		{"docs/a.md", "commit", "Tested on commit `1234567`."},
		{"docs/a.md", "commit", "See https://example.com/commit/1234567."},
		{"docs/a.md", "commit", "The revision is abcdefa."},
		{"docs/a.md", "commit", "It passed with 0920654."},
		{"docs/a.md", "digest", "Use `name:tag@sha256:12345678…`."},
		{"docs/a.md", "date of a run", "Measured on 5 March 2031."},
		{"docs/a.md", "date of a run", "Measured on March 5, 2031."},
		{"docs/a.md", "date of a run", "Measured on 2031-03-05 in DE."},
		{"templates/a/env.template", "private image", "# For a private\ttest"},
		{"README.md", "private image", "This is for the Private candidate."},
		{"docs/a.md", "private image", "It passed with the candidate image."},
		{"docs/a.md", "private image", "docker pull ghcr.io/bunnyway/magic-postgres-candidate:19.0-v1.rc1"},
		{"docs/a.md", "private image", "Use the package `magic-postgres-candidate`."},
		{"templates/a/app.template.jsonc", "private image", `"image": "ghcr.io/bunnyway/magic-postgres-candidate:REPLACE_TAG",`},
		{"docs/a.md", "old test image", "The old test image cannot restore."},
		{"docs/a.md", "old test image", "Use the tag canary."},
		{"docs/a.md", "date of a run", "Test passed at 2026-12-25T10:00:00Z."},
		{"docs/a.md", "date of a run", "Set it, for example `2026-12-24T10:00:00Z`."},
		{"docs/a.md", "date of a run", "Use the tag 19.0-20310305T1114Z."},
		{"docs/a.md", "budget", "The budget is small."},
		{"docs/a.md", "budget", "It can cost 5 USD."},
		{"templates/a/app.template.jsonc", "internal ID", `"registry": "77"`},
		{"templates/a/app.template.jsonc", "name of a storage zone", `"S3_BUCKET": "release-backups",`},
		{"templates/a/env.template", "name of a storage zone", "S3_BUCKET=release-backups"},
		{"docs/a.md", "name of a storage zone", "    S3_BUCKET: 'Release1'"},
		{"test/a/README.md", "name of a storage zone", "export DRILL_S3_BUCKET=release-backups A=b"},
		{"docs/a.md", "name of a storage zone", "bunny storage zones create release-backups --s3"},
		{"docs/a.md", "name of a storage zone", "The storage zone `release-backups` has them."},
		{"docs/a.md", "internal ID", "The registry ID `77` has the token."},
		{"docs/a.md", "internal ID", "The app mpg-rel-1 stays."},
		{"docs/a.md", "internal ID", "The app app_abc123 stays."},
		{"docs/a.md", "internal ID", "bunny apps link abc123"},
		{"docs/a.md", "internal ID", "bunny apps link --force abc123"},
		{"docs/a.md", "internal ID", "bunny apps show --id abc123"},
		{"docs/a.md", "internal ID", "bunny apps env set A B \\\n  --id=\"Abc123\""},
		{"docs/a.md", "internal ID", "bunny api GET /mc/apps/abc123/logs"},
		{"test/a/README.md", "internal ID", "drill plan -profile default -registry 77 \\"},
		{"test/a/b/README.md", "commit", "Passed in run `1a2b3c4d`."},
		{"test/a/README.md", "date of a run", "It passed on 2031-03-05."},
		{"internal/a/README.md", "date of a run", "### Local result, 5 March 2031"},
		{"test/a/README.md", "budget", "All runs cost 5 USD at most."},
		{"test/a/README.md", "private image", "This is a private test."},
		{"internal/a/README.md", "old test image", "The old test image cannot do this."},
		{"test/a/README.md", "budget", "The budget is small."},
		{"test/a/README.md", "internal ID", "The app mpg-rel-1 stays."},
		{"README.md", "promise of support", "## What is supported"},
		{"README.md", "promise of support", "It is not a cluster. It is maintained by a team."},
		{"README.md", "promise of support", "bunny.net supports this image."},
		{"README.md", "promise of support", "The official template"},
		{"README.md", "promise of support", "We provide support for this template."},
		{"README.md", "promise of support", "bunny.net will offer free technical support."},
		{"README.md", "promise of support", "We'll fully support it."},
		{"README.md", "promise of support", "The team actively maintains it."},
		{"README.md", "promise of support", "Support is available."},
		{"README.md", "promise of support", "You get support for this image."},
		{"README.md", "promise of support", "It comes with support."},
		{"README.md", "promise of support", "We promise quick answers."},
		{"CONTRIBUTING.md", "promise of support", "The response time is one day."},
		{"internal/message/a.go", "commit", "package message\n\nvar a = `See 1a2b3c4.`"},
		{"cmd/a/main.go", "private image", "package main\n\nvar a = \"This is a private test.\""},
	} {
		root := t.TempDir()
		name := filepath.Join(root, c.file)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(c.text), 0o644); err != nil {
			t.Fatal(err)
		}
		if found := forbidden(publicTexts(t, root)[c.file]); len(found) != 1 || !strings.HasPrefix(found[0], c.kind+": ") {
			t.Errorf("%s with %q: want one %s, got %q", c.file, c.text, c.kind, found)
		}
	}
	for _, text := range []string{
		"The tag `19.0-v1`, with `sha256:REPLACE_DIGEST`.",
		"Set `RESTORE_TO`, for example `2025-01-31T10:00:00Z`.",
		`"version": "2026-05-11"`,
		"The file 000000010000000000000012 is faded, with 12582912 bytes.",
		"It is not supported or maintained by bunny.net, and nobody promises a response time.",
		"bunny.net does not support it.",
		"We provide no support for this template.",
		"The commit message has the decision.",
		"See [Official Postgres image](official-image.md).",
		"Start the old volume with its old image.",
		"Use `-registry REGISTRY_ID -allowance-usd 2`, or the field \"budget\".",
		"It creates one zone `mpg-ret-*`, for example `mpg-ret-abcdefghijkl`.",
		`"registry": "REPLACE_GHCR_REGISTRY_ID"`,
		`"S3_BUCKET": "REPLACE_STORAGE_ZONE",`,
		"docker pull bunnyway/magic-postgres:19",
		"export DRILL_S3_BUCKET=TEST_ZONE DRILL_BACKUP_NAME=drill",
		"bunny storage zones create my-db-backups --s3",
		"bunny apps link APP_ID",
		"Use `bunny apps link` in the folder of the app.",
		"bunny apps undeploy --id OLD_ID",
		"bunny apps env set RESTORE_APPROVAL APP/NAME/ID --id ID --container db",
		"bunny api GET \"/mc/apps/ID/logs\", or /mc/apps/$APP",
		"The field app_id has the ID.",
	} {
		if found := forbidden(text); found != nil {
			t.Errorf("%q is correct, got %q", text, found)
		}
	}
}

var (
	codeBlock = regexp.MustCompile("(?ms)^[ \t]*```.*?^[ \t]*```")
	link      = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	// A definition such as [name]: path. A name with ^ is a footnote.
	reference = regexp.MustCompile(`(?m)^[ \t>]*\[[^\]^][^\]]*\]:[ \t]*<?([^\s>]+)`)
	heading   = regexp.MustCompile(`(?m)^#{1,6} (.+)$`)
	linkText  = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	noAnchor  = regexp.MustCompile(`[^\p{L}\p{N}_ -]`)
)

// links returns the links of a guide to this repository, as paths from its root.
func links(name, text string) (found []string) {
	text = codeBlock.ReplaceAllString(text, "")
	for _, m := range append(link.FindAllStringSubmatch(text, -1), reference.FindAllStringSubmatch(text, -1)...) {
		if strings.Contains(m[1], "://") || strings.HasPrefix(m[1], "mailto:") {
			continue
		}
		file, anchor, _ := strings.Cut(m[1], "#")
		target := name
		if file != "" {
			target = path.Join(path.Dir(name), file)
		}
		found = append(found, target+"#"+anchor)
	}
	return found
}

func forMaintainers(link string) bool { return strings.HasPrefix(link, maintainers) }

// anchors returns the anchors that GitHub makes from the headings.
func anchors(text string) map[string]bool {
	found, count := map[string]bool{}, map[string]int{}
	for _, m := range heading.FindAllStringSubmatch(codeBlock.ReplaceAllString(text, ""), -1) {
		title := strings.ToLower(strings.TrimSpace(linkText.ReplaceAllString(m[1], "$1")))
		a := strings.ReplaceAll(noAnchor.ReplaceAllString(title, ""), " ", "-")
		if n := count[a]; n > 0 {
			found[a+"-"+strconv.Itoa(n)] = true
		} else {
			found[a] = true
		}
		count[a]++
	}
	return found
}

// broken returns the links of a guide that lead to no file or no heading.
func broken(root, name, text string) (found []string) {
	for _, l := range links(name, text) {
		file, anchor, _ := strings.Cut(l, "#")
		_, err := os.Stat(filepath.Join(root, file))
		target, _ := os.ReadFile(filepath.Join(root, file)) // A folder has no anchors.
		if err != nil || anchor != "" && !anchors(string(target))[anchor] {
			found = append(found, l)
		}
	}
	return found
}

// TestLinkForms finds a broken link, and a link for maintainers, in both forms.
func TestLinkForms(t *testing.T) {
	for _, form := range []string{"See [a](%s).", "See [a][b].\n\n[b]: %s"} {
		text := func(target string) string { return strings.ReplaceAll(form, "%s", target) }
		if got := broken("../..", "docs/a.md", text("missing.md")); !slices.Equal(got, []string{"docs/missing.md#"}) {
			t.Errorf("%q: the broken link is not found, got %q", form, got)
		}
		if got := broken("../..", "docs/a.md", text("restore.md")); got != nil {
			t.Errorf("%q: the link is correct, got %q", form, got)
		}
		if !slices.ContainsFunc(links("docs/a.md", text("maintainers/versioning.md")), forMaintainers) {
			t.Errorf("%q: the link for maintainers is not found", form)
		}
	}
}

// TestLinks follows each link of a Markdown file to a file and a heading.
func TestLinks(t *testing.T) {
	const root = "../.."
	err := fs.WalkDir(os.DirFS(root), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && (name == ".git" || name == "plans") {
			return fs.SkipDir
		}
		if path.Ext(name) != ".md" {
			return nil
		}
		text, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return err
		}
		for _, l := range broken(root, name, string(text)) {
			t.Errorf("%s has a broken link to %s", name, l)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
