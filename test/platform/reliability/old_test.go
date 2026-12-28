package reliability

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

// oldRun copies a run from testdata/old. An earlier form of the tool wrote these ledgers, and a
// person can still have such a run. Never write them again. The command cleanup of this tool also
// reads the runs of the tool update, so its old runs count too.
func oldRun(t *testing.T, name string) (dir string, text []byte) {
	t.Helper()
	folder := filepath.Join("testdata", "old")
	if rest, ok := strings.CutPrefix(name, "update-"); ok {
		folder, name = filepath.Join("..", "update", folder), rest
	}
	text, err := os.ReadFile(filepath.Join(folder, name, ledgerFile))
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ledgerFile), text, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, text
}

func TestOldRuns(t *testing.T) {
	for _, name := range []string{"open", "closed", "update-open", "update-closed", "open in a region that the setting does not have"} {
		t.Run(name, func(t *testing.T) {
			name, region, _ := strings.Cut(name, " ")
			dir, text := oldRun(t, name)
			if region != "" {
				text = bytes.Replace(text, []byte(`"profile"`), []byte(`"region": "DE", "profile"`), 1)
				if err := os.WriteFile(filepath.Join(dir, ledgerFile), text, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			l, err := loadLedger(dir)
			if err != nil || l.Closed != strings.HasSuffix(name, "closed") {
				t.Fatalf("%+v %v", l, err)
			}
			f := newFake()
			for _, r := range []*Resource{l.App, l.Zone, l.Hook} {
				switch {
				case r == nil || r.State != Owned:
				case r.Kind == platform.Zone:
					f.Zones[r.ID] = r.Name
				default:
					app := &standin.App{ID: r.ID, Name: r.Name}
					if r.Volume != "" {
						app.Volumes = []standin.Volume{{ID: r.Volume, Name: volumeName}}
					}
					f.add(app)
				}
			}
			d := driver(f)
			if err := d.Cleanup(t.Context(), dir); err != nil {
				t.Fatal(err)
			}
			clean(t, f, d)
			if !l.Closed {
				return
			}
			if again, _ := os.ReadFile(filepath.Join(dir, ledgerFile)); !bytes.Equal(again, text) {
				t.Errorf("the form changed: %s", again)
			}
			if !slices.Equal(f.Calls, []string{"--version"}) {
				t.Errorf("commands for a closed run: %q", f.Calls)
			}
		})
	}
}

// refuses proves that the cleanup sends no command for this ledger.
func refuses(t *testing.T, dir string, ledger []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ledgerFile), ledger, 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFake()
	if err := driver(f).Cleanup(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "missing or damaged") || len(f.Calls) > 0 {
		t.Errorf("%v %q", err, f.Calls)
	}
}

// TestNotPlanned has ledgers with resources that the configuration does not have.
func TestNotPlanned(t *testing.T) {
	for name, change := range map[string]func(*Ledger){
		"no zone": func(l *Ledger) { l.Zone = nil },
		"no hook": func(l *Ledger) { l.Hook = nil },
		"more": func(l *Ledger) {
			l.Bare = &Resource{Kind: platform.App, Name: "mpg-rel-4cb69fba-bare", State: Owned, ID: "SIM4"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, _ := oldRun(t, "open")
			l, err := loadLedger(dir)
			if err != nil {
				t.Fatal(err)
			}
			change(l)
			text, err := json.Marshal(l)
			if err != nil {
				t.Fatal(err)
			}
			refuses(t, dir, text)
		})
	}
}

// TestDamagedLedger changes one value at a time.
func TestDamagedLedger(t *testing.T) {
	for name, x := range map[string]struct{ from, to string }{
		"run":               {`"run": "4cb69fba"`, `"run": "4cb69fbb"`},
		"form of the run":   {`4cb69fba`, `production`},
		"configuration":     {`"minutes": 5`, `"minutes": 0`},
		"unknown field":     {`"started": false`, `"started": false, "more": 1`},
		"name of the app":   {`"mpg-rel-4cb69fba-soak"`, `"production-app"`},
		"name of the zone":  {`"mpg-rel-4cb69fba-s3"`, `"production-zone"`},
		"kind":              {`"kind": "zone"`, `"kind": "app"`},
		"state":             {`"state": "owned"`, `"state": "unknown"`},
		"no ID":             {`"id": "SIM3",`, ``},
		"ID too early":      {`"state": "owned"`, `"state": "creating"`},
		"option as ID":      {`"id": "SIM3"`, `"id": "--force"`},
		"word as zone":      {`"id": "5001"`, `"id": "production-zone"`},
		"option as volume":  {`"volume-SIM3"`, `"--force"`},
		"option as pod":     {`"pod-SIM3-1"`, `"--force"`},
		"empty second app":  {`"started": false`, `"started": false, "extra": [null]`},
		"other volume":      {`"volume": "volume-SIM3"`, `"volume": "volume-SIM3", "other_volume": "--force"`},
		"foreign extra app": {`"started": false`, `"started": false, "extra": [{"kind": "app", "name": "production-app", "state": "owned", "id": "foreign1"}]`},
		"extra app too early": {`"start_asked": "2026-12-27T13:06:52.738739629Z",
  "started": false`, `"extra": [{"kind": "app", "name": "mpg-rel-4cb69fba-soak", "state": "owned", "id": "SIM4"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			dir, text := oldRun(t, "open")
			changed := strings.Replace(string(text), x.from, x.to, 1)
			if name == "form of the run" {
				changed = strings.ReplaceAll(string(text), x.from, x.to)
			}
			if changed == string(text) {
				t.Fatal("the case changes nothing")
			}
			refuses(t, dir, []byte(changed))
		})
	}
}
