package recoveryguard

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fields adds the names of all fields of doc to all, without the values. Each entry of a list has
// its own key: its name, or its number.
func fields(all map[string][]string, entry, field string, doc any) {
	switch d := doc.(type) {
	case map[string]any:
		for name, value := range d {
			fields(all, entry, strings.TrimPrefix(field+"."+name, "."), value)
		}
		if len(d) > 0 {
			return
		}
	case []any:
		for i, value := range d {
			if object, ok := value.(map[string]any); ok {
				name, ok := object["name"].(string)
				if !ok {
					name = strconv.Itoa(i)
				}
				fields(all, strings.TrimPrefix(entry+"."+field+"."+name, "."), "", value)
			}
		}
	}
	all[entry] = append(all[entry], field)
}

func fieldsOf(t *testing.T, path string) map[string][]string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(text, &doc); err != nil {
		t.Fatal(err)
	}
	all := map[string][]string{}
	fields(all, "", "", doc)
	return all
}

// absent reports each field of want that got does not have.
func absent(t *testing.T, problem string, want, got map[string][]string) {
	t.Helper()
	for entry, names := range want {
		for _, name := range names {
			if !slices.Contains(got[entry], name) {
				t.Errorf("%s: %q in %q", problem, name, entry)
			}
		}
	}
}

// TestEvidence compares the fields of each good result with a live run. The live list reads its
// stand-in for this evidence, but that has only some fields. testdata/fields.json has all names.
func TestEvidence(t *testing.T) {
	text, err := os.ReadFile("testdata/fields.json")
	if err != nil {
		t.Fatal(err)
	}
	var live map[string]map[string]string
	if err := json.Unmarshal(text, &live); err != nil {
		t.Fatal(err)
	}
	// Nobody ran this group live yet, so only the live list compares its fields.
	const unrecorded = "nativestart-unclear"
	c := config()
	group := func(name string) func(*testing.T) (*Driver, error) {
		return func(t *testing.T) (*Driver, error) {
			r := restore(newRestoreFake(""), name)
			_, err := r.Run(t.Context(), root(t), c)
			return r.Driver, err
		}
	}
	for folder, x := range map[string]struct {
		file string
		run  func(*testing.T) (*Driver, error)
	}{
		"recoveryguard": {ResultFile, func(t *testing.T) (*Driver, error) {
			d := driver(newFake())
			_, err := d.Run(t.Context(), root(t), c)
			return d, err
		}},
		"nativestart-run": {NativeResultFile, func(t *testing.T) (*Driver, error) {
			n := native(newNativeFake(""))
			_, err := n.Run(t.Context(), root(t), c)
			return n.Driver, err
		}},
		"nativestart-lost":        {RestoreResultFile, group(groupLost)},
		"nativestart-copy":        {RestoreResultFile, group(groupCopy)},
		"nativestart-interrupted": {RestoreResultFile, group(groupInterrupted)},
		"nativestart-load":        {RestoreResultFile, group(groupLoad)},
		"nativestart-deletion": {RestoreResultFile, func(t *testing.T) (*Driver, error) {
			_, r := deletionRun(t, "")
			_, err := r.Run(t.Context(), root(t), c)
			return r.Driver, err
		}},
		unrecorded: {RestoreResultFile, func(t *testing.T) (*Driver, error) {
			_, r := unclearRun(t, "")
			_, err := r.Run(t.Context(), root(t), c)
			return r.Driver, err
		}},
	} {
		t.Run(folder, func(t *testing.T) {
			t.Parallel()
			d, err := x.run(t)
			if err != nil {
				t.Fatal(err)
			}
			got, want := fieldsOf(t, filepath.Join(d.source.dir, x.file)), map[string][]string{}
			for entry, names := range live[folder] {
				want[entry] = strings.Fields(names)
				for _, name := range want[entry] { // The recorded runs did not select a region.
					if of, ok := strings.CutSuffix(name, "config.registry"); ok {
						want[entry] = append(want[entry], of+"config.region")
					} else if of, ok := strings.CutSuffix(name, "zone.id"); ok {
						want[entry] = append(want[entry], of+"zone.region")
					}
				}
			}
			if folder != unrecorded {
				absent(t, "missing", want, got)
				absent(t, "extra", got, want)
			} else if live[folder] != nil {
				t.Error("the group has a live run now: compare it like the others")
			}
			absent(t, "missing for the live list", fieldsOf(t, filepath.Join("../live/testdata", folder, filepath.Base(x.file))), got)
		})
	}
}
