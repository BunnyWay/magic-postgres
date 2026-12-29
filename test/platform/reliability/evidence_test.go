package reliability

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

// names has the names of the fields of each entry, without the values. Each entry of a list has
// its own key: its name, or its number.
type names map[string][]string

func (all names) read(entry, field string, doc any) {
	switch d := doc.(type) {
	case map[string]any:
		for name, value := range d {
			all.read(entry, strings.TrimPrefix(field+"."+name, "."), value)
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
				all.read(strings.TrimPrefix(entry+"."+field+"."+name, "."), "", value)
			}
		}
	}
	all.add(entry, field)
}

func (all names) add(entry string, fields ...string) {
	for _, field := range fields {
		if !slices.Contains(all[entry], field) {
			all[entry] = append(all[entry], field)
		}
	}
}

// absent reports each field of all that got does not have.
func (all names) absent(t *testing.T, problem string, got names) {
	t.Helper()
	for entry, fields := range all {
		for _, field := range fields {
			if !slices.Contains(got[entry], field) {
				t.Errorf("%s: %q in %q", problem, field, entry)
			}
		}
	}
}

func parse(t *testing.T, text []byte) (doc any) {
	t.Helper()
	if err := json.Unmarshal(text, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func content(t *testing.T, path string) []byte {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// evidence reads the summary and the files with one object in each line. Each line must have the
// fields of the other lines of its file. In the log, this is so for each word.
func evidence(t *testing.T, dir string) names {
	t.Helper()
	all := names{}
	summary := parse(t, content(t, filepath.Join(dir, "summary.json"))).(map[string]any)
	all.read("", "", summary)
	// The cleanup reads this file.
	if !reflect.DeepEqual(parse(t, content(t, filepath.Join(dir, "..", ledgerFile))), summary["ledger"]) {
		t.Errorf("%s is not the ledger of the summary", ledgerFile)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	for _, path := range files {
		for line := range strings.Lines(string(content(t, path))) {
			doc := parse(t, []byte(line)).(map[string]any)
			if doc["body"] != nil {
				doc["body"] = nil // The image writes it, and not the tool.
			}
			entry := filepath.Base(path)
			if word, ok := doc["word"].(string); ok {
				entry += " " + word
			}
			one := names{}
			one.read(entry, "", doc)
			if all[entry] == nil {
				all[entry] = one[entry]
			}
			one.absent(t, "only in some lines", all)
			names{entry: all[entry]}.absent(t, "not in each line", one)
		}
	}
	return all
}

// TestEvidence compares the fields of the good case of each track with a live run. The live list
// reads its stand-in for this evidence, but that has only some fields. testdata/fields.json has
// all names of a live run, without the values.
//
// testdata/cases.json is the same for each case. fields.json has only tracks, because the test of
// recoveryguard reads it too.
//
// A new track has no live run. Its test fails, and shows the names of the run with the stand-in.
// Compare them with the code, and add them to testdata/fields.json. After the first live run,
// correct them with the evidence of that run.
func TestEvidence(t *testing.T) {
	var live map[string]map[string]string
	if err := json.Unmarshal(content(t, "testdata/fields.json"), &live); err != nil {
		t.Fatal(err)
	}
	var more map[string]map[string]string
	if err := json.Unmarshal(content(t, "testdata/cases.json"), &more); err != nil {
		t.Fatal(err)
	}
	const recorded = "../live/testdata/reliability-"
	tracks := map[string]bool{}
	for _, track := range Tracks {
		tracks[string(track)] = true
	}
	for track := range live {
		if !tracks[track] {
			t.Errorf("testdata/fields.json has %q, but Tracks does not have it", track)
		}
	}
	for name, track := range cases {
		run := string(track) + " " + string(name)
		live[run], tracks[run] = more[string(name)], true
	}
	folders, _ := filepath.Glob(recorded + "*")
	if len(folders) == 0 {
		t.Error("the live list has no recorded run")
	}
	for _, folder := range folders {
		if track := strings.TrimPrefix(folder, recorded); !tracks[track] && cases[Case(track)] == "" {
			t.Errorf("%s has no case: add a track with the name %q to Tracks, and its fields to testdata/fields.json", folder, track)
		}
	}
	for track := range tracks {
		t.Run(track, func(t *testing.T) {
			t.Parallel()
			d := driver(newFake())
			if _, err := d.Run(t.Context(), root(t), config(Track(track))); err != nil {
				t.Fatal(err)
			}
			got := evidence(t, filepath.Join(d.dir, evidenceDir))
			if live[track] == nil {
				list := map[string]string{}
				for entry, fields := range got {
					slices.Sort(fields)
					list[entry] = strings.Join(fields, " ")
				}
				text, _ := json.Marshal(list, json.Deterministic(true))
				t.Fatalf("testdata has no %q. Read the comment of this test, and add the fields: %s", track, text)
			}
			want := names{}
			for entry, fields := range live[track] {
				want.add(entry, strings.Fields(fields)...)
			}
			if text, err := os.ReadFile(recorded + track[strings.Index(track, " ")+1:] + "/summary.json"); err == nil {
				want.read("", "", parse(t, text))
				delete(want, "passed_steps.marker") // An invented step. No run has it.
			} else if !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if Track(track) == Soak {
				// The live run was short. Only a load of 24 hours has the growth, and its
				// recorded samples show it.
				s := recordedSoak(t)
				long, err := s.judge()
				if err != nil {
					t.Fatal(err)
				}
				s.full = false
				short, _ := s.judge()
				for name := range long {
					if _, ok := short[name]; !ok { // All others must be in the saved summary.
						got.add("passed_steps.Judge the log, the samples, and the webhook", "facts."+name)
					}
				}
			}
			want.add("", "ledger.config.region") // Most recorded runs did not select a region.
			if slices.Contains(want[""], "ledger.zone.id") {
				want.add("", "ledger.zone.region")
			}
			want.absent(t, "missing", got)
			got.absent(t, "extra", want)
		})
	}
}
