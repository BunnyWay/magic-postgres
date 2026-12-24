package start

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func files(t *testing.T, root string, content map[string]string) {
	t.Helper()
	for name, text := range content {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInspect(t *testing.T) {
	for name, c := range map[string]struct {
		files  map[string]string
		state  Volume
		detail string
	}{
		"nothing":               {nil, Empty, ""},
		"new disk":              {map[string]string{"lost+found/": ""}, Empty, ""},
		"empty folder":          {map[string]string{"19/docker/": ""}, Empty, ""},
		"creation stopped":      {map[string]string{"19/docker.creating/PG_VERSION": "19\n"}, Empty, ""},
		"creation elsewhere":    {map[string]string{"shop/data.creating/PG_VERSION": "19\n", "shop/data.creating/global/pg_control": "x"}, Empty, ""},
		"old creation":          {map[string]string{"18/docker.creating/PG_VERSION": "18\n"}, Empty, ""},
		"creation and database": {map[string]string{"a.creating/PG_VERSION": "19\n", "b/PG_VERSION": "19\n"}, OtherFolder, "b"},
		"database":              {map[string]string{"19/docker/PG_VERSION": "19\n", "19/docker/global/pg_control": "x"}, HasData, ""},
		"after an upgrade":      {map[string]string{"19/docker/PG_VERSION": "19\n", "19/docker/global/pg_control": "x", "18/docker/PG_VERSION": "18\n"}, HasData, ""},
		"older version":         {map[string]string{"18/docker/PG_VERSION": "18\n"}, OtherVersion, "18"},
		"older, old place":      {map[string]string{"data/PG_VERSION": "17\n"}, OtherVersion, "17"},
		"older, volume root":    {map[string]string{"PG_VERSION": "9.6\n"}, OtherVersion, "9.6"},
		"volume root":           {map[string]string{"PG_VERSION": "19\n", "global/pg_control": "x"}, RootFolder, ""},
		"newer in our folder":   {map[string]string{"19/docker/PG_VERSION": "20\n", "19/docker/global/pg_control": "x"}, OtherVersion, "20"},
		"other folder":          {map[string]string{"data/pgdata/PG_VERSION": "19\n"}, OtherFolder, "data/pgdata"},
		"files, no version":     {map[string]string{"19/docker/base/1": "x"}, Damaged, ""},
		"no control file":       {map[string]string{"19/docker/PG_VERSION": "19\n"}, Damaged, ""},
		"empty version file":    {map[string]string{"19/docker/PG_VERSION": "", "19/docker/global/pg_control": "x"}, Damaged, ""},
		"version elsewhere bad": {map[string]string{"data/PG_VERSION": ""}, Damaged, ""},
	} {
		root := t.TempDir()
		files(t, root, c.files)
		state, detail, err := Inspect(root, filepath.Join(root, "19/docker"), "19")
		if err != nil || state != c.state || !strings.HasSuffix(detail, c.detail) {
			t.Errorf("%s: %v %q %v, want %v %q", name, state, detail, err, c.state, c.detail)
		}
	}
}

// TestRootFolderAdvice follows the advice of MP218: the volume moves to a
// folder below, and PGDATA names this folder.
func TestRootFolderAdvice(t *testing.T) {
	root := t.TempDir()
	files(t, root, map[string]string{"data/PG_VERSION": "19\n", "data/global/pg_control": "x"})
	if state, _, err := Inspect(root, filepath.Join(root, "data"), "19"); err != nil || state != HasData {
		t.Errorf("%v %v", state, err)
	}
}

// TestReserved shows that no database of the customer can have a name that
// Inspect skips and CreateDatabase deletes.
func TestReserved(t *testing.T) {
	for path, want := range map[string]bool{
		"/v/19/docker":           false,
		"/v/creating":            false,
		"/v/a.creating.old":      false,
		"/v/19/docker.creating":  true,
		"/v/a.creating/data":     true,
		"/v/a.creating.creating": true,
	} {
		if got := Reserved(path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}

func TestInspectFailure(t *testing.T) {
	root := t.TempDir()
	files(t, root, map[string]string{"19/docker": "a file, and not a folder"})
	if state, _, err := Inspect(root, filepath.Join(root, "19/docker"), "19"); err == nil {
		t.Errorf("no error, and the state is %v", state)
	}
}

func TestMounts(t *testing.T) {
	const (
		data      = "/var/lib/postgresql/19/docker"
		image     = "100 90 0:50 / / rw - overlay overlay rw\n"
		anonymous = "101 100 259:2 /var/lib/docker/volumes/3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b8550/_data /var/lib/postgresql rw - ext4 /dev/x rw\n"
	)
	mount := func(folder string) string {
		return "102 100 259:3 /volumes/shop " + folder + " rw,relatime shared:1 - ext4 /dev/y rw\n"
	}
	for name, c := range map[string]struct {
		mounts string
		folder string
		wrong  string
	}{
		"none":            {image, "", ""},
		"only temporary":  {image + anonymous, "", ""},
		"volume":          {image + mount("/var/lib/postgresql"), "/var/lib/postgresql", ""},
		"version folder":  {image + anonymous + mount("/var/lib/postgresql/19"), "/var/lib/postgresql/19", ""},
		"old place":       {image + anonymous + mount("/var/lib/postgresql/data"), "", "/var/lib/postgresql/data"},
		"database folder": {image + anonymous + mount(data), data, data},
		"two volumes":     {image + mount("/var/lib/postgresql") + mount("/var/lib/postgresql/19"), "/var/lib/postgresql/19", ""},
		"other folder":    {image + mount("/data"), "", ""},
		"similar name":    {image + mount("/var/lib/postgresql/1"), "", "/var/lib/postgresql/1"},
	} {
		folder, wrong := Mounts(c.mounts, "/var/lib/postgresql", data)
		if folder != c.folder || wrong != c.wrong {
			t.Errorf("%s: %q %q, want %q %q", name, folder, wrong, c.folder, c.wrong)
		}
	}
}
