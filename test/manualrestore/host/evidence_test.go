package host_test

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
)

// The folders of the recorded evidence of the live list.
const (
	largeFolder = "drill"
	crashFolder = "rpo"
)

// fields adds the names of all fields of doc, without the values. The entries of a list share
// their names.
func fields(all map[string]bool, name string, doc any) {
	if object, ok := doc.(map[string]any); ok && len(object) > 0 {
		for key, value := range object {
			fields(all, strings.TrimPrefix(name+"."+key, "."), value)
		}
		return
	}
	all[name] = true
	if list, ok := doc.([]any); ok {
		for _, value := range list {
			if object, ok := value.(map[string]any); ok {
				fields(all, name, object)
			}
		}
	}
}

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	text, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(text, into)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func fieldsOf(t *testing.T, path string) map[string]bool {
	t.Helper()
	var doc any
	readJSON(t, path, &doc)
	all := map[string]bool{}
	fields(all, "", doc)
	return all
}

// liveOptions sets the optional fields of the specification that the live run had.
func liveOptions(d *host.Driver) {
	if s := d.Config.Scale; s != nil {
		s.AllowLarge = true
	}
	if s := d.Config.Loss; s != nil {
		s.PauseMS = 200
	}
}

// sameFields compares the evidence of a run with a live run. The live list reads its stand-in for
// the summary, but that has only some fields. testdata/fields.json has all names.
//
// If you change a field on purpose, change the list too. The next live run must have the same names.
func sameFields(t *testing.T, d *host.Driver, folder string) {
	t.Helper()
	var live map[string]map[string]string
	readJSON(t, "testdata/fields.json", &live)
	if live[folder]["summary.json"] == "" {
		t.Fatalf("testdata/fields.json has no summary of %s", folder)
	}
	absent := func(problem, file string, want, got map[string]bool) {
		t.Helper()
		for name := range want {
			if !got[name] {
				t.Errorf("%s in %s: %q", problem, file, name)
			}
		}
	}
	for file, names := range live[folder] {
		want, got := map[string]bool{}, fieldsOf(t, filepath.Join(d.Dir, "evidence", file))
		for _, name := range strings.Fields(names) {
			want[name] = true
		}
		if file == "summary.json" { // The live runs did not select a region.
			want["ledger.zone.region"] = true
			if d.Config.Loss != nil {
				want["ledger.config.loss.region"] = true
			}
			if s := d.Config.Loss; s != nil && s.HoldS == 0 {
				delete(want, "ledger.config.loss.hold_seconds") // The slow live run does not have it.
			}
			absent("missing for the live list", file, fieldsOf(t, filepath.Join("../../platform/live/testdata", folder, file)), got)
		}
		absent("missing", file, want, got)
		absent("extra", file, got, want)
	}
}

// TestEvidence uses the stand-in. TestScaleRealImage and TestLossRealImage compare the same fields
// after a run with the real image, and there the crash has no hold.
func TestEvidence(t *testing.T) {
	host.SkipSlow(t)
	t.Parallel()
	t.Run(largeFolder, func(t *testing.T) {
		t.Parallel()
		_, d := startLarge(t, fake.Large())
		liveOptions(d)
		s, err := d.Run(t.Context())
		good(t, d, s, err)
		sameFields(t, d, largeFolder)
	})
	t.Run(crashFolder, func(t *testing.T) {
		t.Parallel()
		p, d := startLoss(t)
		liveOptions(d)
		d.Config.Loss.HoldS = 1
		// Only orders for more than a minute can pass. They have the pace of the image, so the test
		// waits, and needs no CPU.
		p.Set(func(p *fake.Platform) { p.Pace = d.Config.Loss.Pause() })
		d.Time.Write = 65 * time.Second
		s, err := d.Run(t.Context())
		if err != nil || s.Result != "pass" || s.Cleanup != "complete" || s.Loss == nil || s.Loss.Result != string(rpo.Simulated) {
			t.Fatalf("%+v\n%+v\n%v", s, s.Loss, err)
		}
		sameFields(t, d, crashFolder)
	})
}
