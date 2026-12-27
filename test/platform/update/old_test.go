package update

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

// TestOldRuns reads ledgers that the tool wrote before it used the base. A person can still have
// such a run. Never write them again.
func TestOldRuns(t *testing.T) {
	for _, name := range []string{"open", "closed"} {
		t.Run(name, func(t *testing.T) {
			text, err := os.ReadFile(filepath.Join("testdata", "old", name, ledgerFile))
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), ledgerFile)
			if err := os.WriteFile(path, text, 0o600); err != nil {
				t.Fatal(err)
			}
			f := newFake()
			d := driver(f)
			d.open(filepath.Dir(path), nil)
			l, err := base.Load[Config](d.dir)
			if err != nil || l.Closed != (name == "closed") {
				t.Fatalf("%+v %v", l, err)
			}
			if name == "open" {
				f.Apps = append(f.Apps, &standin.App{ID: l.App.ID, Name: l.App.Name, Volumes: []standin.Volume{{ID: l.App.Volume, Name: volumeName}}})
				f.Zones[l.Zone.ID] = l.Zone.Name
			}
			if err := d.Cleanup(t.Context()); err != nil {
				t.Fatal(err)
			}
			clean(t, f, d)
			if name == "open" {
				return
			}
			if again, _ := os.ReadFile(path); !bytes.Equal(again, text) {
				t.Errorf("the form changed: %s", again)
			}
			if !slices.Equal(f.Calls, []string{"--version"}) {
				t.Errorf("commands for a closed run: %q", f.Calls)
			}
		})
	}
}

// TestPersistenceForm reads a result with all fields that the tool reliability can write for a
// persistence run. An unknown field would stop each live run before its start.
func TestPersistenceForm(t *testing.T) {
	var all map[string]map[string]string
	parse(t, "../reliability/testdata/fields.json", &all)
	names := strings.Fields(all[persistence][""])
	if len(names) < 20 {
		t.Fatalf("%d fields", len(names))
	}
	result := map[string]any{}
	for _, name := range append(names, "problems", "failed_step", "ledger.config.outside_usd", "ledger.config.region") {
		in, words := result, strings.Split(name, ".")
		for _, word := range words[:len(words)-1] {
			if in[word] == nil {
				in[word] = map[string]any{}
			}
			in = in[word].(map[string]any)
		}
		in[words[len(words)-1]] = nil
	}
	text, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var run persistenceRun
	if err := json.Unmarshal(text, &run, json.RejectUnknownMembers(true)); err != nil {
		t.Error(err)
	}
}
