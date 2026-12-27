package docs

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// sharedParts are the parts that two user pages can both have, with the reason. An exception
// names the two pages, and all that the two parts have in common. So it does not cover one more
// equal line. A row of a table has only its first cell here, if the other cells are different.
var sharedParts = map[[3]string]string{
	{"docs/backups.md", "docs/magic-containers.md", "bunny apps console --container db -- magic-postgres status"}:                                                        "One command, and each page reads different lines of the answer.",
	{"docs/extensions.md", "docs/magic-containers.md", "create role app login;\n\\password app"}:                                                                         "The sidecar steps are for a first deploy, with the password from its files. The other page is for each database, also with local Docker.",
	{"README.md", "docs/docker-hub.md", "magic postgres is not an official bunny.net project at the moment so nobody commits to support maintenance or a response time"}: "Docker Hub shows its page alone, so it needs the status.",
	{"README.md", "docs/docker-hub.md", "if you have a problem or a question open an issue"}:                                                                             "As the status.",
	{"docs/magic-containers.md", "docs/what-works.md", "magic postgres is not an official bunny.net project at the moment"}:                                              "The two pages that a new reader opens first have the short status.",
	{"README.md", "docs/docker-hub.md", "one postgresql 19 database for bunny.net magic containers beside your app or alone"}:                                            "Docker Hub shows its page alone, so it must tell what the image is.",
}

var tableLine = regexp.MustCompile(`(?m)^[ \t]*\|(.*)\|[ \t]*$`)

// parts returns the lines of each code block, and the rows of each table without its head.
func parts(text string) (blocks, tables [][]string) {
	for _, block := range codeBlock.FindAllString(text, -1) {
		var lines []string
		for line := range strings.Lines(block) {
			line = strings.TrimSpace(line)
			// A line with only a bracket or the end of a file says nothing.
			if line != "END" && !strings.HasPrefix(line, "```") && !strings.HasPrefix(line, "#") && strings.Trim(line, "{}[], ") != "" {
				lines = append(lines, line)
			}
		}
		blocks = append(blocks, lines)
	}
	rows := 0
	for line := range strings.Lines(codeBlock.ReplaceAllString(text, "")) {
		m := tableLine.FindStringSubmatch(line)
		if m == nil {
			rows = 0
			continue
		}
		if rows++; rows == 1 {
			tables = append(tables, nil)
		} else if rows > 2 {
			tables[len(tables)-1] = append(tables[len(tables)-1], strings.TrimSpace(m[1]))
		}
	}
	return blocks, tables
}

// firstCell names a row of a table. A copy often has a new text in the other cells.
func firstCell(row string) string {
	cell, _, _ := strings.Cut(row, " | ")
	return strings.TrimSpace(cell)
}

func command(line string) string { return line }

// common returns what two parts have in common, if they are the same. They are the same if all
// names are equal, or if two names and half of the smaller part are equal: a copy is often a
// little different. A line that is completely equal is there with its full text.
func common(a, b []string, name func(string) string) (text string, same bool) {
	var shared []string
	for _, line := range a {
		if slices.Contains(b, line) {
			shared = append(shared, line)
		} else if slices.ContainsFunc(b, func(other string) bool { return name(other) == name(line) }) {
			shared = append(shared, name(line))
		}
	}
	n := len(shared)
	return strings.Join(shared, "\n"), n > 0 && (n == len(a) && n == len(b) || n > 1 && 2*n >= min(len(a), len(b)))
}

var (
	sentenceStop = regexp.MustCompile(`[.:!?](?:\s|$)|[|\n]`)
	notWord      = regexp.MustCompile("[^a-z0-9/_.-]+")
)

// sentences returns the long sentences of a text and of its tables, without their format. A
// short one, for example "Read the log.", is no copy of an explanation.
func sentences(text string) (found []string) {
	// Bold text can end after its point.
	text = strings.NewReplacer("*", "", "`", "").Replace(linkText.ReplaceAllString(codeBlock.ReplaceAllString(text, ""), "$1"))
	for _, s := range sentenceStop.Split(strings.ToLower(text), -1) {
		if s = strings.TrimSpace(notWord.ReplaceAllString(s, " ")); len(strings.Fields(s)) >= 9 {
			found = append(found, s)
		}
	}
	return found
}

// copies returns each part that two pages have.
func copies(pages map[string]string) (found [][3]string) {
	names := slices.Sorted(maps.Keys(pages))
	for i, one := range names {
		for _, two := range names[i+1:] {
			blocks, tables := parts(pages[one])
			otherBlocks, otherTables := parts(pages[two])
			compare := func(some, others [][]string, name func(string) string) {
				for _, a := range some {
					for _, b := range others {
						if text, same := common(a, b, name); same {
							found = append(found, [3]string{one, two, text})
						}
					}
				}
			}
			compare(blocks, otherBlocks, command)
			compare(tables, otherTables, firstCell)
			others := sentences(pages[two])
			for _, s := range sentences(pages[one]) {
				if slices.Contains(others, s) {
					found = append(found, [3]string{one, two, s})
				}
			}
		}
	}
	return found
}

// userPages returns the README and the guides, without the texts for maintainers.
func userPages(t *testing.T) map[string]string {
	t.Helper()
	names, err := filepath.Glob("../../docs/*.md")
	if err != nil || names == nil {
		t.Fatal("no guides", err)
	}
	pages := map[string]string{}
	for _, name := range append(names, "../../README.md") {
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		pages[strings.TrimPrefix(filepath.ToSlash(name), "../../")] = string(text)
	}
	return pages
}

// TestOneCopy refuses the same table, commands, or long sentence in two user pages. Two copies become
// different after some time. Keep one, and link to it.
func TestOneCopy(t *testing.T) {
	used := map[[3]string]bool{}
	for _, c := range copies(userPages(t)) {
		used[c] = true
		if sharedParts[c] == "" {
			t.Errorf("%s and %s have the same part, with %q. Keep one, and link to it.", c[0], c[1], c[2])
		}
	}
	for c := range sharedParts {
		if !used[c] {
			t.Errorf("%q is not a copy now. Remove its exception.", c)
		}
	}
}

// TestCopies plants copies, also with small changes, and parts that are no copy.
func TestCopies(t *testing.T) {
	const table = "| Tag | Meaning |\n|---|---|\n| `1` | One |\n| `2` | Two |\n| `3` | Three |\n"
	const block = "```sh\none --a\ntwo\nthree\n```\n"
	for _, c := range []struct {
		name, a, b string
		want       int
	}{
		{"the same table", table, "Text.\n\n" + table, 1},
		{"a table with a new head, a new text, and one row less", table, "| Name | Use |\n|---|---|\n| `1` | First |\n| `2` | Second |\n", 1},
		{"a table in a list", table, "1. A step:\n\n   " + strings.ReplaceAll(table, "\n|", "\n   |"), 1},
		{"one common row", table, "| Tag | Meaning |\n|---|---|\n| `1` | One |\n| `8` | Eight |\n", 0},
		{"only the same head", table, "| Tag | Meaning |\n|---|---|\n| `8` | Eight |\n", 0},
		{"the same commands", block, block, 1},
		{"commands in a list, with a comment and one new option", block, "1. A step:\n\n   ```sh\n   # Two steps\n   one --b\n   two\n   three\n   ```\n", 1},
		{"the same single command", "```sh\none\n```\n", "```\none\n```\n", 1},
		{"one common command", block, "```sh\ntwo\nfour\n```\n", 0},
		{"the same sentence, with a different format", "**The image never deletes** the [old files](a.md) of a database.\n", "One. The image never deletes the old files of a database. Two.\n", 1},
		{"the same short sentence", "Read the log of the database first.\n", "Read the log of the database first.\n", 0},
		{"a table in a code block", table, "```\n" + table + "```\n", 0},
	} {
		if found := copies(map[string]string{"a.md": c.a, "b.md": c.b}); len(found) != c.want {
			t.Errorf("%s: want %d copies, got %q", c.name, c.want, found)
		}
	}
}

// TestExceptions makes a permitted part longer or more equal. Its exception must not cover this.
func TestExceptions(t *testing.T) {
	const sql = "```sql\none;\ntwo;\nthree a;\n```\n"
	const table = "| A | B |\n|---|---|\n| `1` | One |\n| `2` | Two |\n"
	for _, c := range []struct{ name, a, permitted, copy string }{
		{"commands", sql, strings.Replace(sql, "three a", "three b", 1), sql},
		{"a table", table, strings.NewReplacer("One", "First", "Two", "Second").Replace(table), table},
	} {
		permitted, copied := copies(map[string]string{"a.md": c.a, "b.md": c.permitted}), copies(map[string]string{"a.md": c.a, "b.md": c.copy})
		if len(permitted) != 1 || len(copied) != 1 || permitted[0] == copied[0] {
			t.Errorf("%s: the exception for %q also covers %q", c.name, permitted, copied)
		}
	}
}
