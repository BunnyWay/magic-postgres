package recoveryguard

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

// TestOldRuns ends the runs in testdata/old with the command nativestart cleanup. An earlier form of
// the tools wrote these ledgers, and a person can still have such a run. Never write them again. The
// live list uses this command also for the tools reliability and update.
func TestOldRuns(t *testing.T) {
	for tool, folder := range map[string]string{"recoveryguard": ".", "reliability": "../reliability", "update": "../update"} {
		t.Run(tool, func(t *testing.T) {
			top, account := root(t), standin.New()
			paths, texts := map[string]string{}, map[string][]byte{}
			for _, name := range []string{"open", "closed"} {
				text, err := os.ReadFile(filepath.Join(folder, "testdata", "old", name, base.LedgerFile))
				if err != nil {
					t.Fatal(err)
				}
				var l base.Ledger[Record]
				if err := json.Unmarshal(text, &l); err != nil {
					t.Fatal(err)
				}
				dir := filepath.Join(top, groupLost, l.Run)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				paths[name], texts[name] = filepath.Join(dir, base.LedgerFile), text
				if err := os.WriteFile(paths[name], text, 0o600); err != nil {
					t.Fatal(err)
				}
				if l.Closed != (name == "closed") {
					t.Fatalf("%s: closed is %t", name, l.Closed)
				} else if l.Closed {
					continue
				}
				for _, r := range l.All() {
					if r.Kind == platform.Zone {
						account.Zones[r.ID] = r.Name
					} else if r.Volume == "" {
						account.Apps = append(account.Apps, &standin.App{ID: r.ID, Name: r.Name})
					} else {
						account.Apps = append(account.Apps, &standin.App{ID: r.ID, Name: r.Name, Volumes: []standin.Volume{{ID: r.Volume, Name: volumeName}}})
					}
				}
			}
			before, _ := account.Left()
			d := driver(newFake())
			d.CLI, d.Time.Gone = account, short
			if err := d.CleanupAll(t.Context(), top); err != nil {
				t.Fatal(err)
			}
			if left, gone := account.Left(); len(before) == 0 || len(left) > 0 || len(gone) > 0 {
				t.Errorf("the run had %q, and still has %q. Foreign resources that are gone: %q", before, left, gone)
			}
			if l, err := base.Load[Record](filepath.Dir(paths["open"])); err != nil || !l.Closed {
				t.Errorf("the open run: %v", err)
			}
			if again, _ := os.ReadFile(paths["closed"]); !bytes.Equal(again, texts["closed"]) {
				t.Errorf("the closed run changed: %s", again)
			}
			// The ledger keeps its form: the same configuration comes back.
			for name, text := range texts {
				var old struct {
					Config map[string]any `json:"config"`
				}
				var c Record
				if err := json.Unmarshal(text, &old); err != nil {
					t.Fatal(err)
				}
				want, _ := json.Marshal(old.Config, json.Deterministic(true))
				if err := json.Unmarshal(want, &c, json.RejectUnknownMembers(true)); err != nil {
					t.Fatal(err)
				}
				var back map[string]any
				got, _ := json.Marshal(c)
				json.Unmarshal(got, &back)
				if got, _ = json.Marshal(back, json.Deterministic(true)); !bytes.Equal(got, want) {
					t.Errorf("%s: the configuration was %s, and is %s", name, want, got)
				}
			}
		})
	}
}

// TestTracks compares the plan of each track with the recorded ledgers of the tool reliability. A
// new track there needs a line here, or nativestart cleanup refuses its runs.
func TestTracks(t *testing.T) {
	text, err := os.ReadFile("../reliability/testdata/fields.json")
	if err != nil {
		t.Fatal(err)
	}
	var live map[string]map[string]string
	if err := json.Unmarshal(text, &live); err != nil || len(live) != len(tracks) {
		t.Fatalf("%d tracks here, and %d there: %v", len(tracks), len(live), err)
	}
	for track, entries := range live {
		if _, ok := tracks[track]; !ok {
			t.Errorf("%s is not known", track)
		}
		names, p := strings.Fields(entries[""]), Record{Track: track}.Parts()
		for part, planned := range map[string]bool{"app": true, "zone": p.Zone, "hook": p.Hook, "bare": p.Bare} {
			if slices.Contains(names, "ledger."+part+".name") != planned {
				t.Errorf("%s: the plan for %s is %t", track, part, planned)
			}
		}
		if slices.Contains(names, "ledger.app.other_volume") != (p.Other != "") {
			t.Errorf("%s: the second volume is %q", track, p.Other)
		}
	}
}
