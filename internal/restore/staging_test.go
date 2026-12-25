package restore

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// disk is an empty volume in a temporary folder.
func disk(t *testing.T) Volume {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return Volume{Root: root, Data: filepath.Join(root, "19", "docker"), Own: func(string) error { return nil }}
}

// put writes files. A name with a slash at the end is a folder.
func put(t *testing.T, folder string, names ...string) {
	t.Helper()
	for _, name := range names {
		path := filepath.Join(folder, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// tree lists everything on the volume.
func tree(t *testing.T, root string) (names []string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if path != root {
			names = append(names, strings.TrimPrefix(path, root+"/"))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func TestStagingLife(t *testing.T) {
	v := disk(t)
	// The new folder must belong to the user of Postgres.
	var owned []string
	v.Own = func(path string) error { owned = append(owned, path); return nil }
	if found, err := v.inspect(); found || err != nil {
		t.Fatalf("%v %v", found, err)
	}
	folder, err := v.create(idA)
	if err != nil || folder != v.Data+".restoring/data" || !slices.Equal(owned, []string{folder}) {
		t.Fatalf("%s %v, owned %v", folder, err, owned)
	}
	if info, err := os.Stat(folder); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("%v %v", info, err)
	}
	put(t, folder, "PG_VERSION", "base/1/2")

	// The next start finds the rest, and begins again from zero.
	if found, err := v.inspect(); !found || err != nil {
		t.Fatalf("%v %v", found, err)
	}
	if err := v.clear(); err != nil || !slices.Equal(tree(t, v.Root), []string{"19"}) {
		t.Fatalf("%v %v", tree(t, v.Root), err)
	}
	if folder, err = v.create(idB); err != nil {
		t.Fatal(err)
	}
	put(t, folder, "PG_VERSION")
	// An empty folder with the name of the database is not a database.
	put(t, v.Data, "./")
	if err := v.publish(); err != nil {
		t.Fatal(err)
	}
	if got := tree(t, v.Root); !slices.Equal(got, []string{"19", "19/docker", "19/docker/PG_VERSION"}) {
		t.Errorf("%v", got)
	}
}

// TestStagingInterrupted stops at each step of create and clear. The next
// start must know that the folder is ours.
func TestStagingInterrupted(t *testing.T) {
	for name, files := range map[string][]string{
		"before the marker":      {"19/docker.restoring/"},
		"inside the marker":      {"19/docker.restoring/marker.tmp"},
		"nothing":                nil,
		"with an empty database": {"19/docker/", "19/docker.restoring/"},
	} {
		v := disk(t)
		put(t, v.Root, files...)
		if _, err := v.inspect(); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err := v.clear(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := v.create(idA); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestStagingRefuses shows that the restore never touches a file that it did
// not write.
func TestStagingRefuses(t *testing.T) {
	marked := func(t *testing.T, v Volume) {
		if _, err := v.create(idA); err != nil {
			t.Fatal(err)
		}
	}
	rewrite := func(old, new string) func(*testing.T, Volume) {
		return func(t *testing.T, v Volume) {
			marked(t, v)
			path := v.staging("marker.json")
			content, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(content), old) {
				t.Fatalf("%s %v", content, err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(content), old, new, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	link := func(t *testing.T, target, path string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	for name, prepare := range map[string]func(*testing.T, Volume){
		"database exists":    func(t *testing.T, v Volume) { put(t, v.Data, "PG_VERSION") },
		"unknown file":       func(t *testing.T, v Volume) { put(t, v.Data, "note") },
		"database is a file": func(t *testing.T, v Volume) { put(t, v.Root, "19/docker") },
		"database is a link": func(t *testing.T, v Volume) { link(t, t.TempDir(), v.Data) },
		"parent is a link":   func(t *testing.T, v Volume) { link(t, t.TempDir(), filepath.Dir(v.Data)) },
		"no marker":          func(t *testing.T, v Volume) { put(t, v.staging("data"), "PG_VERSION") },
		"other content":      func(t *testing.T, v Volume) { marked(t, v); put(t, v.staging(""), "note") },
		"a file":             func(t *testing.T, v Volume) { put(t, v.Root, "19/docker.restoring") },
		"a link":             func(t *testing.T, v Volume) { link(t, t.TempDir(), v.staging("")) },
		"data is a link": func(t *testing.T, v Volume) {
			marked(t, v)
			if err := os.Remove(v.staging("data")); err != nil {
				t.Fatal(err)
			}
			link(t, t.TempDir(), v.staging("data"))
		},
		"marker is a link": func(t *testing.T, v Volume) {
			marked(t, v)
			if err := os.Rename(v.staging("marker.json"), v.Root+"/real"); err != nil {
				t.Fatal(err)
			}
			link(t, v.Root+"/real", v.staging("marker.json"))
		},
		"newer marker":     rewrite(`"version": 1`, `"version": 2`),
		"other database":   rewrite("19/docker", "18/docker"),
		"damaged marker":   rewrite("{", ""),
		"marker, no id":    rewrite(idA, ""),
		"root is missing":  func(t *testing.T, v Volume) { os.Remove(v.Root) },
		"marker is folder": func(t *testing.T, v Volume) { put(t, v.staging("marker.json"), "./") },
	} {
		v := disk(t)
		prepare(t, v)
		var before []string
		if name != "root is missing" {
			before = tree(t, v.Root)
		}
		if _, err := v.inspect(); reasonOf(err) != ReasonVolume {
			t.Errorf("%s: inspect gives %v", name, err)
		}
		// Next to a database, clear only deletes what is ours. Here, this is
		// nothing.
		if err := v.clear(); reasonOf(err) != ReasonVolume && !(err == nil && slices.Contains([]string{
			"database exists", "unknown file", "database is a file", "database is a link"}, name)) {
			t.Errorf("%s: clear gives %v", name, err)
		}
		if before != nil && !slices.Equal(before, tree(t, v.Root)) {
			t.Errorf("%s: the volume changed: %v", name, tree(t, v.Root))
		}
	}
	for name, v := range map[string]Volume{
		"nothing":  {},
		"no owner": {Root: "/v", Data: "/v/a"},
		"outside":  {Root: "/v", Data: "/w/a", Own: os.Remove},
		"similar":  {Root: "/v", Data: "/vv/a", Own: os.Remove},
		"root":     {Root: "/v", Data: "/v", Own: os.Remove},
		"dots":     {Root: "/v", Data: "/v/../w", Own: os.Remove},
		"relative": {Root: "v", Data: "v/a", Own: os.Remove},
		"reserved": {Root: "/v", Data: "/v/a.restoring/data", Own: os.Remove},
	} {
		if _, err := v.inspect(); reasonOf(err) != ReasonVolume {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestPublishNeverReplaces shows that a database that appears during the
// restore stays.
func TestPublishNeverReplaces(t *testing.T) {
	v := disk(t)
	folder, err := v.create(idA)
	if err != nil {
		t.Fatal(err)
	}
	put(t, folder, "new")
	put(t, v.Data, "old")
	if err := v.publish(); reasonOf(err) != ReasonVolume {
		t.Errorf("%v", err)
	}
	if got := tree(t, v.Data); !slices.Equal(got, []string{"old"}) {
		t.Errorf("%v", got)
	}
	// The same for a file.
	if err := os.RemoveAll(v.Data); err != nil {
		t.Fatal(err)
	}
	put(t, v.Root, "19/docker")
	if err := v.publish(); reasonOf(err) != ReasonVolume {
		t.Errorf("%v", err)
	}
	if info, err := os.Lstat(v.Data); err != nil || !info.Mode().IsRegular() {
		t.Errorf("the file is gone: %v", err)
	}
}

func TestReserved(t *testing.T) {
	for path, want := range map[string]bool{
		"/v/19/docker": false, "/v/restoring": false, "/v/a.restoring.old": false,
		"/v/19/docker.restoring": true, "/v/a.restoring/data": true,
	} {
		if got := Reserved(path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}

func TestRecord(t *testing.T) {
	folder := t.TempDir()
	if r, err := readRecord(folder); r != nil || err != nil {
		t.Errorf("no record: %+v %v", r, err)
	}
	want := Record{Version: 1, ID: idA, Kind: Copy, Request: Request{Source: &stage}.digest(shop), Place: shop.String(),
		SystemID: 7, Timeline: 2, Backup: "20261224-122000F", Copy: idA}
	own := func(string) error { return nil }
	// A new record replaces the old one in one step.
	for range 2 {
		if err := writeRecord(folder, want, own); err != nil {
			t.Fatal(err)
		}
	}
	if r, err := readRecord(folder); err != nil || *r != want {
		t.Errorf("%+v %v", r, err)
	}
	if got := tree(t, folder); !slices.Equal(got, []string{recordFile}) {
		t.Errorf("%v", got)
	}
	path := filepath.Join(folder, recordFile)
	for name, prepare := range map[string]func() error{
		"damaged": func() error { return os.WriteFile(path, []byte("{"), 0o600) },
		"newer":   func() error { return os.WriteFile(path, []byte(`{"version": 2}`), 0o600) },
		"newer, and good": func() error {
			next := want
			next.Version = 2
			return os.WriteFile(path, encode(next), 0o600)
		},
		"no id": func() error { return os.WriteFile(path, []byte(`{"version": 1}`), 0o600) },
		// The target is a good record, but a link can lead anywhere.
		"link": func() error {
			return errors.Join(os.WriteFile(folder+"/real", encode(want), 0o600), os.Symlink(folder+"/real", path))
		},
		"folder": func() error { return os.Mkdir(path, 0o700) },
	} {
		if err := errors.Join(os.RemoveAll(path), prepare()); err != nil {
			t.Fatal(err)
		}
		if r, err := readRecord(folder); reasonOf(err) != ReasonReceipt {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
}
