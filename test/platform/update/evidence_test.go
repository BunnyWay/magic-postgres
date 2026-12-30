package update

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fields adds the names of all fields of doc to all, without the values. Each entry of a list has
// its own key: its number, and its name if it has one.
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
				key := field + "." + strconv.Itoa(i)
				if name, ok := object["name"].(string); ok {
					key += " " + name
				}
				fields(all, strings.TrimPrefix(entry+"."+key, "."), "", value)
			}
		}
	}
	all[entry] = append(all[entry], field)
}

func parse(t *testing.T, path string, into any) {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(text, into); err != nil {
		t.Fatal(err)
	}
}

func fieldsOf(doc any) map[string][]string {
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

// TestEvidence compares the fields of the good result of each case with a live run. The live list
// reads its stand-in for this evidence, but that has only some fields. testdata/fields.json has
// all names of a live run, without the values.
func TestEvidence(t *testing.T) {
	var live map[string]map[string]string
	parse(t, "testdata/fields.json", &live)
	for name := range live {
		if !slices.Contains(Cases, name) {
			t.Errorf("testdata/fields.json has %q, but Cases does not have it", name)
		}
	}
	folders, _ := filepath.Glob("../live/testdata/update*")
	recorded := map[string]any{}
	for _, folder := range folders {
		name := strings.TrimPrefix(strings.TrimPrefix(filepath.Base(folder), "update"), "-")
		if name == "" {
			name = Plain
		}
		if !slices.Contains(Cases, name) {
			t.Errorf("%s has no case: add %q to Cases, and its fields to testdata/fields.json", folder, name)
			continue
		}
		var doc any
		parse(t, filepath.Join(folder, filepath.Base(ResultFile)), &doc)
		recorded[name] = doc
	}
	cases(t, func(t *testing.T, c Spec) {
		t.Parallel()
		if recorded[c.Case] == nil {
			t.Error("the live list has no recorded run of this case")
		}
		d := driver(newFake())
		if _, err := d.Run(t.Context(), root(t), c); err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		var ledger any
		parse(t, filepath.Join(d.dir, ResultFile), &result)
		parse(t, filepath.Join(d.dir, ledgerFile), &ledger)
		if !reflect.DeepEqual(ledger, result["ledger"]) { // The cleanup reads this file.
			t.Errorf("%s is not the ledger of the result", ledgerFile)
		}
		got, want := fieldsOf(result), map[string][]string{}
		absent(t, "missing for the live list", fieldsOf(recorded[c.Case]), got)
		if (c.interrupt() || c.Case == Legacy) && live[c.Case] == nil {
			return // No recorded platform runs yet.
		}
		if c.Case == Backups {
			want[""] = []string{"client_tls.initial", "client_tls.update", "client_tls.rollback"}
		}
		for entry, names := range live[c.Case] {
			want[entry] = append(want[entry], strings.Fields(names)...)
		}
		want[""] = append(want[""], "ledger.config.region") // The recorded runs did not select a region.
		if c.backups() {
			want[""] = append(want[""], "ledger.zone.region")
		}
		absent(t, "missing", want, got)
		absent(t, "extra", got, want)
	})
}
