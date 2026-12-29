package base_test

import (
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

// setup is a configuration of a tool with one app.
type setup struct{}

func (setup) Check() error      { return nil }
func (setup) Account() string   { return "SIMULATED" }
func (setup) Parts() base.Parts { return base.Parts{App: "app", Volume: "data"} }

// TestStopApp has the common fault for StopApp.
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

// TestExact proves an app with a public address, which Live refuses.
func TestExact(t *testing.T) {
	image := platform.PublicRepository + ":simulated@sha256:" + strings.Repeat("ab", 32)
	for what, x := range map[string]struct {
		image, volume string
		live          bool
		want          string
	}{
		"good":             {image, "", false, ""},
		"different image":  {strings.Replace(image, "ab", "cd", 1), "", false, "with this digest"},
		"different volume": {image, "other", false, "a volume that is not planned"},
		"Live":             {image, "", true, "no proof that the app has no endpoint"},
	} {
		account := standin.New()
		s := &base.Session[setup]{Book: base.NewLedger(setup{}, "0123abcd", "simulated"), Class: "simulated", Time: base.Normal, Shape: base.Recorded}
		s.Runner = base.Runner{CLI: account, Dir: t.TempDir(), Log: func(string) {}, Permit: func(string, []string) error { return nil }}
		app := s.Book.App
		app.State, app.ID, app.Volume = base.Owned, "SIM1", x.volume
		account.Apps = append(account.Apps, &standin.App{ID: "SIM1", Name: app.Name, Region: "DE", Pods: 1, Volumes: []standin.Volume{{ID: "v", Name: "data", Size: 1, Region: "DE"}},
			Containers: map[string]standin.Container{"db": {Image: image, Registry: "42"}}, Endpoints: []standin.Object{{"id": "public"}}})
		want := func(a base.Resource) platform.Target {
			return platform.Target{Profile: "SIMULATED", App: a.ID, Name: a.Name, Region: "DE", Containers: []platform.TargetContainer{{Name: "db", Image: x.image, Registry: "42"}},
				Volume: platform.TargetVolume{ID: a.Volume, Name: "data", GB: 1}}
		}
		err := s.Exact(t.Context(), app, []byte("[]"), want, nil)
		if x.live {
			err = s.Live(t.Context(), app, want, nil)
		}
		if (err == nil) != (x.want == "") || err != nil && !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", what, err)
		}
		if err == nil && (app.Volume != "v" || app.Pod != account.Apps[1].Pod()) {
			t.Errorf("%s: %+v", what, app)
		}
	}
}
