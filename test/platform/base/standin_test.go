package base_test

import (
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

// setup is a configuration of a tool with one app.
type setup struct{}

func (setup) Check() error      { return nil }
func (setup) Account() string   { return "SIMULATED" }
func (setup) Parts() base.Parts { return base.Parts{App: "app", Volume: "data"} }

// TestStopApp has the common fault for StopApp. The tools with the test account do not use it: they
// send the stop themselves, or have no proof of a stop.
func TestStopApp(t *testing.T) {
	for fault, want := range map[string]string{"": "", "volume stays attached": "still attached"} {
		account := standin.New()
		account.Fault = fault
		s := &base.Session[setup]{Book: base.NewLedger(setup{}, "0123abcd", "simulated"), Class: "simulated", Time: base.Normal, Shape: base.Recorded}
		s.Runner = base.Runner{CLI: account, Dir: t.TempDir(), Log: func(string) {}, Permit: func(string, []string) error { return nil }}
		s.Time.Poll, s.Time.Ready = time.Millisecond, time.Second
		s.Book.App.State, s.Book.App.ID = base.Owned, "SIM1"
		account.Apps = append(account.Apps, &standin.App{ID: "SIM1", Name: s.Book.App.Name, Volumes: []standin.Volume{{ID: "v", Name: "data"}}})
		if err := s.StopApp(t.Context()); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", fault, err)
		}
	}
}
