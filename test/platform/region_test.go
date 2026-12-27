package platform

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// regionName finds a region of the platform, or the address of its zones.
var regionName = regexp.MustCompile(`\b(DE|PL|ES|IT|UK|SE|FR|NL|CZ|NY|LA|WA|BR|SG|SYD|HK|JP|JH)\b|\b[a-z]{2,3}-s3\.`)

// TestNoOtherRegion searches the tools, their scripts, the live list, and the examples. Only the
// setting names a region. Tests, their data, and the stand-ins can name one.
func TestNoOtherRegion(t *testing.T) {
	permitted := map[string]string{
		"region.go": "",
		// The tool replaces this region of the public text with the one of the run.
		"quickstart/text.go": `exampleRegion = `,
	}
	var seen []string
	for _, root := range []string{".", "../manualrestore/host", "../scale"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "fake" {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, "_test.go") || !slices.Contains([]string{".go", ".sh", ".json"}, filepath.Ext(path)) {
				return nil
			}
			seen = append(seen, path)
			text, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			mark, ok := permitted[path]
			for i, line := range strings.Split(string(text), "\n") {
				if regionName.MatchString(line) && !strings.HasPrefix(strings.TrimSpace(line), "//") && !(ok && strings.Contains(line, mark)) {
					t.Errorf("%s:%d names a region: %s", path, i+1, strings.TrimSpace(line))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"region.go", "live/start.sh", "live/tests/restore-size.json", "../manualrestore/host/scale.example.json"} {
		if !slices.Contains(seen, path) {
			t.Errorf("the search did not read %s", path)
		}
	}
}

// TestIncompleteSetting refuses an entry without the region of its zone. It has no default.
func TestIncompleteSetting(t *testing.T) {
	old := Regions
	t.Cleanup(func() { Regions = old })
	for _, e := range []Region{{Apps: "PL"}, {Apps: "PL", Zone: "de"}, {Zone: "DE"}, {Apps: "pl", Zone: "DE"}} {
		Regions = []Region{e}
		if zone, err := e.Apps.New(); err == nil || zone != "" {
			t.Errorf("%+v: got zone %q, %v", e, zone, err)
		}
	}
}
