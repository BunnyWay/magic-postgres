package retention

import (
	"bytes"
	"encoding/json/v2"
	"encoding/xml"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/s3"
)

const (
	testZone = "mpg-ret-abcdefghijkl"
	testKey  = "zone-key"
)

var now = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

// example is a small fixture with the schedule of the real one.
func example() (Fixture, map[string][]byte) {
	f := Fixture{ID: "abcdefghijkl", Name: "retention-abcdefghijkl", Image: "sha256:1", SystemID: "7", SegmentSize: 1 << 20, Days: keepDays, Journal: []byte("{}")}
	content := map[string][]byte{}
	add := func(key string) {
		content[key] = []byte("content of " + key)
		f.Objects = append(f.Objects, object(key, content[key]))
	}
	for _, key := range []string{"backup/main/backup.info", "backup/main/backup.info.copy", "archive/main/archive.info", "archive/main/archive.info.copy"} {
		add(key)
	}
	full := ""
	for i, offset := range offsets {
		at := now.Add(time.Duration(offset)*day - time.Minute)
		label := at.Format("20060102-150405")
		if slices.Contains([]int{-26, -18, -10, -2}, offset) {
			full = label + "F"
			label = full
		} else {
			label = full + "_" + label + "I"
		}
		first := fmt.Sprintf("0000000100000000%08X", 2*i+2)
		f.Backups = append(f.Backups, Backup{Label: label, First: first, Start: at, Stop: at.Add(10 * time.Second)})
		add("backup/main/" + label + "/backup.manifest")
		add("backup/main/" + label + "/bundle/1")
		add("backup/main/backup.history/2026/" + label + ".manifest.gz")
		add("archive/main/19-1/0000000100000000/" + first + "-" + strings.Repeat("a", 40) + ".gz")
		add("archive/main/19-1/0000000100000000/" + first + ".00000028.backup")
	}
	f.Moments = []Moment{
		{"oldest", now.Add(-10 * day).Format(time.RFC3339), "-26 -22 -18 -14 -10"},
		{"newest", "", "-26 -22 -18 -14 -10 -8 -6 -4 -2 0 1"},
	}
	return f, content
}

func selected(t *testing.T, f Fixture) Selection {
	t.Helper()
	s, err := f.Select(now)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSelection(t *testing.T) {
	f, _ := example()
	if err := f.Check(now); err != nil {
		t.Fatal(err)
	}
	s := selected(t, f)
	if s.Base != f.Backups[4] || len(s.Old) != 4 || len(s.Delete) != 4*4 || len(s.Info) != 2 || len(s.Delete)+len(s.Keep)+2 != len(f.Objects) {
		t.Fatalf("%+v", s)
	}
	for _, o := range s.Delete {
		if strings.Contains(o.Key, "history") || strings.Contains(o.Key, ".info") || strings.Contains(o.Key, s.Base.Label) {
			t.Errorf("%s must stay", o.Key)
		}
	}
}

func TestUnusableFixture(t *testing.T) {
	for name, change := range map[string]func(*Fixture){
		"no name":             func(f *Fixture) { f.Name = "shop" },
		"unknown file":        func(f *Fixture) { f.Objects = append(f.Objects, object("backup/main/other", nil)) },
		"file outside":        func(f *Fixture) { f.Objects = append(f.Objects, object("../other", nil)) },
		"file two times":      func(f *Fixture) { f.Objects = append(f.Objects, f.Objects[0]) },
		"other timeline name": func(f *Fixture) { f.Objects = append(f.Objects, object("archive/main/19-2/x", nil)) },
		"only one old full":   func(f *Fixture) { f.Backups = f.Backups[2:] },
		"wrong order":         func(f *Fixture) { slices.Reverse(f.Backups) },
		"from the future":     func(f *Fixture) { f.Backups[9].Stop = now.Add(time.Second) },
		"too old":             func(f *Fixture) { f.Backups = f.Backups[:9] },
		"long pause":          func(f *Fixture) { f.Backups = slices.Delete(f.Backups, 5, 7) },
		"no newest moment":    func(f *Fixture) { f.Moments = f.Moments[:1] },
		"same rows":           func(f *Fixture) { f.Moments[1].Rows = f.Moments[0].Rows },
		"moment in the middle": func(f *Fixture) {
			f.Moments[0].Target = now.Add(-5 * day).Format(time.RFC3339)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := example()
			if change(&f); f.Check(now) == nil {
				t.Error("the fixture counts as usable")
			}
		})
	}
	f, _ := example()
	if f.Check(now.Add(22*time.Hour)) != nil || f.Check(now.Add(23*time.Hour)) == nil {
		t.Error("the end of the usable time is wrong")
	}
}

func TestSaveAndLoad(t *testing.T) {
	f, content := example()
	dir := filepath.Join(t.TempDir(), "fixture")
	if err := f.Save(dir, content); err != nil {
		t.Fatal(err)
	}
	got, files, err := Load(dir)
	if err != nil || got.ID != f.ID || len(files) != len(f.Objects) || got.Check(now) != nil {
		t.Fatal(err)
	}
	if f.Save(dir, content) == nil {
		t.Error("a second fixture replaces the first one")
	}
	if err := os.WriteFile(filepath.Join(dir, f.Objects[7].SHA256), []byte("damage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(dir); err == nil {
		t.Error("a damaged fixture loads")
	}
}

func deletion(keys ...string) []byte {
	type key struct{ Key string }
	var in struct {
		XMLName xml.Name `xml:"Delete"`
		Object  []key
	}
	for _, k := range keys {
		in.Object = append(in.Object, key{k})
	}
	text, _ := xml.Marshal(in)
	return text
}

func TestGate(t *testing.T) {
	f, _ := example()
	s := selected(t, f)
	const host = "de-s3.storage.bunnycdn.com"
	root, zone := f.Root(), "/"+testZone+"/"
	old, kept := root+s.Delete[0].Key, root+s.Keep[0].Key
	oldFolder := root + "backup/main/" + s.Old[0] + "/"
	list := "?list-type=2&prefix="
	for _, x := range []struct {
		name, method, path string
		body               []byte
		change             func(*http.Request)
		readOnly, refused  bool
	}{
		{name: "read", method: "GET", path: zone + kept},
		{name: "list", method: "GET", path: zone + list + root + "backup/"},
		{name: "look for the root", method: "HEAD", path: zone + strings.TrimSuffix(root, "/")},
		{name: "one old file", method: "DELETE", path: zone + old},
		{name: "old files", method: "POST", path: zone + "?delete=", body: deletion(old, oldFolder)},
		{name: "list of backups", method: "PUT", path: zone + root + "backup/main/backup.info"},

		{name: "one kept file", method: "DELETE", path: zone + kept, refused: true},
		{name: "old and kept files", method: "POST", path: zone + "?delete=", body: deletion(old, kept), refused: true},
		{name: "folder with kept files", method: "DELETE", path: zone + root + "archive/main/19-1/0000000100000000/", refused: true},
		{name: "unknown file", method: "DELETE", path: zone + oldFolder + "other", refused: true},
		{name: "old file of another repository", method: "DELETE", path: zone + "magic-postgres/shop/repo/" + s.Delete[0].Key, refused: true},
		{name: "no old file in the text", method: "POST", path: zone + "?delete=", body: []byte("text"), refused: true},
		{name: "deletion of the root", method: "DELETE", path: zone + strings.TrimSuffix(root, "/"), refused: true},
		{name: "list of the archive", method: "PUT", path: zone + root + "archive/main/archive.info", refused: true},
		{name: "new backup", method: "PUT", path: zone + root + "backup/main/20261225-120000F/bundle/1", refused: true},
		{name: "upload in parts", method: "POST", path: zone + root + "backup/main/backup.info?uploads=", refused: true},
		{name: "list of the zone", method: "GET", path: zone + list, refused: true},
		{name: "path with dots", method: "GET", path: zone + root + "../../shop/x", refused: true},
		{name: "other zone", method: "GET", path: "/drill/" + kept, refused: true},
		{name: "other host", method: "GET", path: zone + kept, change: func(r *http.Request) { r.Host = "ny-s3.storage.bunnycdn.com" }, refused: true},
		{name: "clock of the fixture", method: "GET", path: zone + kept, refused: true,
			change: func(r *http.Request) {
				r.Header.Set("x-amz-date", time.Now().UTC().Add(-day).Format("20060102T150405Z"))
			}},
		{name: "deletion without permission", method: "DELETE", path: zone + old, readOnly: true, refused: true},
		{name: "write without permission", method: "PUT", path: zone + root + "backup/main/backup.info", readOnly: true, refused: true},
	} {
		t.Run(x.name, func(t *testing.T) {
			passed := 0
			g := &Gate{Host: host, Zone: testZone, Fixture: f, Selection: s, Expire: !x.readOnly,
				Upstream: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { passed++ })}
			send := func(method, path string, body []byte, change func(*http.Request)) {
				r := httptest.NewRequest(method, "https://"+host+":4433"+path, bytes.NewReader(body))
				r.Header.Set("x-amz-date", time.Now().UTC().Format("20060102T150405Z"))
				if change != nil {
					change(r)
				}
				g.ServeHTTP(httptest.NewRecorder(), r)
			}
			send(x.method, x.path, x.body, x.change)
			if (g.Refused() != "") != x.refused || (passed == 0) != x.refused {
				t.Fatalf("refused: %q, passed: %d", g.Refused(), passed)
			}
			// A closed gate stays closed, also for a correct request.
			before := passed
			if send("GET", zone+kept, nil, nil); (passed == before) != x.refused {
				t.Error("the state of the gate is wrong")
			}
		})
	}
}

func sandbox(t *testing.T) (*s3.Server, *Zone) {
	t.Helper()
	server, err := s3.Start(testZone, testKey, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	z, err := Local(fmt.Sprintf("127.0.0.1:%d", server.Port), testZone, testKey, s3.Region, server.CA)
	if err != nil {
		t.Fatal(err)
	}
	return server, z
}

func TestOnlyLocal(t *testing.T) {
	server, _ := sandbox(t)
	for _, address := range []string{"de-s3.storage.bunnycdn.com:443", "localhost:443", "192.0.2.1:443", "0.0.0.0:443", "127.0.0.1"} {
		if _, err := Local(address, testZone, testKey, s3.Region, server.CA); err == nil {
			t.Errorf("%s counts as local", address)
		}
	}
	if _, err := Local("127.0.0.1:443", "drill80", testKey, s3.Region, server.CA); err == nil {
		t.Error("the zone of a different run is permitted")
	}
}

func TestZone(t *testing.T) {
	f, content := example()
	s := selected(t, f)
	kept, old, folder := f.Root()+s.Keep[3].Key, f.Root()+s.Delete[0].Key, f.Root()+"backup/main/"+s.Old[0]+"/"
	for _, x := range []struct {
		name   string
		change func(*s3.Server)
		// audit is the result before the end of the deletion, and remove the one of
		// the cleanup.
		audit, remove bool
	}{
		{"no change", func(*s3.Server) {}, true, true},
		{"one old file is gone", func(z *s3.Server) { z.Delete(old) }, true, true},
		{"old folder is gone", func(z *s3.Server) {
			for key := range z.Objects() {
				if strings.HasPrefix(key, folder) {
					z.Delete(key)
				}
			}
		}, true, true},
		{"new list of backups", func(z *s3.Server) { z.Write(f.Root()+"backup/main/backup.info", []byte("new")) }, true, true},
		{"kept file is gone", func(z *s3.Server) { z.Delete(kept) }, false, true},
		{"kept file is different", func(z *s3.Server) { z.Write(kept, bytes.Repeat([]byte("x"), int(s.Keep[3].Size))) }, false, true},
		{"old file is different", func(z *s3.Server) { z.Write(old, []byte("x")) }, false, true},
		{"list of backups is gone", func(z *s3.Server) { z.Delete(f.Root() + "backup/main/backup.info") }, false, true},
		{"unknown file inside", func(z *s3.Server) { z.Write(folder+"other", []byte("x")) }, false, false},
		{"unknown file outside", func(z *s3.Server) { z.Write("customer/file", []byte("x")) }, false, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			t.Parallel()
			server, z := sandbox(t)
			if err := z.Upload(t.Context(), f, content); err != nil {
				t.Fatal(err)
			}
			if z.Upload(t.Context(), f, content) == nil {
				t.Fatal("a zone with files gets a second upload")
			}
			x.change(server)
			if _, err := z.Audit(t.Context(), f, s, false); (err == nil) != x.audit {
				t.Errorf("audit: %v", err)
			}
			if _, err := z.Audit(t.Context(), f, s, true); err == nil {
				t.Error("the deletion counts as complete")
			}
			before := server.Objects()
			if err := z.Remove(t.Context(), f); (err == nil) != x.remove {
				t.Errorf("remove: %v", err)
			}
			if after := server.Objects(); x.remove && len(after) != 0 || !x.remove && !maps.Equal(before, after) {
				t.Errorf("the cleanup leaves %d of %d files", len(after), len(before))
			}
		})
	}
}

func TestPlan(t *testing.T) {
	f, content := example()
	dir := filepath.Join(t.TempDir(), "fixture")
	if err := f.Save(dir, content); err != nil {
		t.Fatal(err)
	}
	good := Spec{Fixture: dir, Zone: testZone, Inventory: Inventory{At: now.Add(-time.Minute), Zones: []string{"drill80"}}}
	plan := func(change func(*Spec)) (string, error) {
		s := good
		change(&s)
		text, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "spec.json")
		if err := os.WriteFile(file, text, 0o600); err != nil {
			t.Fatal(err)
		}
		return Plan(file, now)
	}
	text, err := plan(func(*Spec) {})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Dry run", testZone + "/" + f.Root(), "Delete: 16 files", f.Phrase(testZone), "BLOCKED", "- R9 "} {
		if !strings.Contains(text, want) {
			t.Errorf("the plan does not have %q:\n%s", want, text)
		}
	}
	for name, change := range map[string]func(*Spec){
		"zone of a different run": func(s *Spec) { s.Zone = "drill80" },
		"zone exists":             func(s *Spec) { s.Inventory.Zones = []string{strings.ToUpper(testZone)} },
		"old inventory":           func(s *Spec) { s.Inventory.At = now.Add(-time.Hour) },
		"inventory of tomorrow":   func(s *Spec) { s.Inventory.At = now.Add(time.Hour) },
		"no fixture":              func(s *Spec) { s.Fixture = t.TempDir() },
	} {
		if _, err := plan(change); err == nil {
			t.Errorf("%s: the plan is possible", name)
		}
	}
	for _, text := range []string{`{"zone":"` + testZone + `","run":true}`, `{"zone":"` + testZone + `"}`, ``} {
		file := filepath.Join(t.TempDir(), "spec.json")
		os.WriteFile(file, []byte(text), 0o600)
		if _, err := Plan(file, now); err == nil {
			t.Errorf("%s: the plan is possible", text)
		}
	}
}

// TestProductNeverDeletes looks at each use of the switch in the program of the image.
func TestProductNeverDeletes(t *testing.T) {
	files, uses := 0, 0
	for _, folder := range []string{"../../../internal", "../../../cmd"} {
		err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			files++
			set := token.NewFileSet()
			file, err := parser.ParseFile(set, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "DeleteOld" {
					uses++
					if at := set.Position(id.Pos()); !strings.HasSuffix(at.Filename, "internal/backup/runner.go") && !strings.HasSuffix(at.Filename, "internal/backup/expire.go") {
						t.Errorf("%s uses DeleteOld", at)
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// The declaration, and one condition.
	if files == 0 || uses != 2 {
		t.Errorf("%d uses of DeleteOld in %d files, want 2", uses, files)
	}
}

func TestReadmeHasAllNeeds(t *testing.T) {
	text, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range Missing {
		if !strings.Contains(string(text), "| "+n.ID+" | "+n.What+" |") {
			t.Errorf("the README does not have %s: %s", n.ID, n.What)
		}
	}
}
