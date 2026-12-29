package base

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// pinned is a configuration that checks its image like the ones of the tools.
type pinned struct {
	Image string `json:"image"`
}

func (c pinned) Check() error {
	return platform.Target{Profile: "SIMULATED", App: "check", Name: "check", Region: "DE",
		Containers: []platform.TargetContainer{{Name: platform.Container, Image: c.Image, Registry: "42"}},
		Volume:     platform.TargetVolume{Name: "data", GB: 1}}.Check()
}
func (pinned) Account() string { return "SIMULATED" }
func (pinned) Parts() Parts    { return Parts{App: "app", Volume: "data"} }

// TestOldImage cleans up closed runs. A refusal names its cause, and comes before the first command.
// No file of a run changes.
func TestOldImage(t *testing.T) {
	const (
		run    = "0123abcd"
		digest = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		cause  = "the image of the record is not from " + platform.PublicRepository + " on Docker Hub, so this tool refuses it: " + run
		broken = "the ledger is missing or damaged: " + run
	)
	for name, x := range map[string]struct{ image, app, want string }{
		"Docker Hub":                      {platform.PublicRepository + ":19.0-v1.rc1" + digest, "app", ""},
		"a different registry":            {"registry.example/team/app:v1" + digest, "app", cause},
		"no digest":                       {platform.PublicRepository + ":19.0-v1.rc1", "app", broken},
		"a different registry and damage": {"registry.example/team/app:v1" + digest, "app/strange", broken},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), run)
			if err := os.MkdirAll(filepath.Join(dir, EvidenceDir), 0o700); err != nil {
				t.Fatal(err)
			}
			l := NewLedger(pinned{x.image}, run, "simulated")
			l.App.State, l.App.ID, l.Closed = Gone, x.app, true
			for _, err := range []error{l.Save(dir), WriteFile(filepath.Join(dir, lockFile), nil),
				WriteFile(filepath.Join(dir, EvidenceDir, "summary.json"), []byte(`{"result": "pass"}`))} {
				if err != nil {
					t.Fatal(err)
				}
			}
			before := files(t, dir)
			var calls []string
			s := &Session[pinned]{Class: "simulated", Time: Normal, Shape: Recorded}
			s.Runner = Runner{Dir: dir, Log: func(string) {}, Permit: func(string, []string) error { return nil },
				CLI: program(func(_ context.Context, _ string, args []string) (Reply, error) {
					calls = append(calls, strings.Join(args, " "))
					return Reply{Out: []byte(platform.HelpVersion + " linux-x64\n")}, nil
				})}
			err := s.Cleanup(t.Context())
			if x.want == "" && (err != nil || !slices.Equal(calls, []string{"--version"})) {
				t.Errorf("%v, commands %q", err, calls)
			}
			if x.want != "" && (err == nil || err.Error() != x.want || len(calls) > 0) {
				t.Errorf("%v, commands %q", err, calls)
			}
			if after := files(t, dir); !maps.EqualFunc(before, after, bytes.Equal) {
				t.Errorf("the files changed: %q", after)
			}
		})
	}
}

// files returns all files of a folder.
func files(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	all := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			all[path], err = os.ReadFile(path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}
