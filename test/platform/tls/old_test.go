package tls

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

// TestOldRuns reads folders that an earlier form of the tool wrote. A run for the renewal needs
// some days, so a later form must continue it, and must also end it. Never write them again.
func TestOldRuns(t *testing.T) {
	const run = "5b965fd6"
	for _, name := range []string{"open", "closed"} {
		t.Run(name, func(t *testing.T) {
			parent := root(t)
			dir := filepath.Join(parent, run)
			if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "old", name))); err != nil {
				t.Fatal(err)
			}
			for _, part := range []string{base.PrivateDir, "evidence"} {
				if err := os.Mkdir(filepath.Join(dir, part), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			kept := kept{Password: "SIMULATED-password", Allow: first}
			if err := base.WriteJSON(filepath.Join(dir, keptFile), kept); err != nil {
				t.Fatal(err)
			}
			if name == "closed" { // Without its evidence, a run is not complete.
				if err := base.WriteJSON(filepath.Join(dir, ACMEResultFile), Summary{}); err != nil {
					t.Fatal(err)
				}
			}
			s := spec(t)
			s.Region = "" // That form had no region.
			f := newFake()
			d := driver(f)
			d.Case = Long
			unlock, found, err := d.resume(parent, &s)
			if err != nil || found != (name == "open") {
				t.Fatalf("found: %v, %v", found, err)
			}
			if found {
				if unlock(); d.kept != kept || d.state.Long.Over != "" {
					t.Errorf("not the same run: %+v", d.state.Long)
				}
				f.add(&fakeApp{App: &standin.App{ID: d.Book.App.ID, Name: d.Book.App.Name, Volumes: []standin.Volume{{ID: d.Book.App.Volume, Name: volumeName}},
					Containers: map[string]standin.Container{database: {}}, Endpoints: []object{{"id": d.state.Endpoint.ID}}}})
			}
			end := driver(f)
			if err := end.Cleanup(t.Context(), dir); err != nil {
				t.Fatal(err)
			}
			clean(t, f, end)
		})
	}
}
