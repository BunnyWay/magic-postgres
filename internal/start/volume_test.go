package start

import (
	"errors"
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
	// The size decides nothing without the form of gVisor.
	notAsked := func(string) (int64, error) {
		t.Error("the image looks at the size")
		return 1 << 50, nil
	}
	for name, c := range map[string]struct {
		mounts string
		folder string
		wrong  string
	}{
		"memory":          {image + "103 100 0:60 / /var/lib/postgresql rw - tmpfs tmpfs rw,size=200000m\n", "/var/lib/postgresql", ""},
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
		folder, wrong, unclear := Mounts(c.mounts, "/var/lib/postgresql", data, notAsked)
		if folder != c.folder || wrong != c.wrong || unclear != "" {
			t.Errorf("%s: %q %q %q, want %q %q", name, folder, wrong, unclear, c.folder, c.wrong)
		}
	}
}

// TestMountsOnGVisor has the lines of /proc/self/mountinfo and the two sizes from
// statfs that Magic Containers showed on 25 December 2026. An app with a volume and
// an app without one had the same lines.
func TestMountsOnGVisor(t *testing.T) {
	const (
		top     = "/var/lib/postgresql"
		data    = top + "/19/docker"
		noDisk  = 3936817758208
		oneGB   = 965046272
		unknown = -1
		// The image does not attach these two.
		system = `48 47 0:49 / / rw - overlay none rw
55 48 0:55 / /etc/hosts rw - 9p none rw,trans=fd,rfdno=77,wfdno=77,aname=/,dfltuid=4294967294,dfltgid=4294967294,dcache=1000,cache=remote_revalidating,disable_fifo_open,directfs
`
		recorded = `66 48 0:64 / /var/lib/postgresql rw - 9p none rw,trans=fd,rfdno=79,wfdno=79,aname=/,dfltuid=4294967294,dfltgid=4294967294,dcache=1000,cache=remote_revalidating,disable_fifo_open,directfs
`
	)
	line := func(folder string) string {
		return strings.Replace(recorded, top, folder, 1)
	}
	for name, c := range map[string]struct {
		sizes         map[string]int64
		folder, wrong string
		unclear       bool
	}{
		"no volume":          {map[string]int64{top: noDisk}, "", "", false},
		"volume":             {map[string]int64{top: oneGB}, top, "", false},
		"largest volume":     {map[string]int64{top: Largest}, top, "", false},
		"a little too large": {map[string]int64{top: 2 * Largest}, top, "", true},
		"no answer":          {map[string]int64{top: unknown}, top, "", true},
		"empty answer":       {map[string]int64{top: 0}, top, "", true},
		"version folder":     {map[string]int64{top: noDisk, top + "/19": oneGB}, top + "/19", "", false},
		"old place":          {map[string]int64{top: noDisk, top + "/data": oneGB}, "", top + "/data", false},
	} {
		mounts := system
		for folder := range c.sizes {
			mounts += line(folder)
		}
		folder, wrong, unclear := Mounts(mounts, top, data, func(folder string) (int64, error) {
			if c.sizes[folder] == unknown {
				return 0, errors.New("no answer")
			}
			return c.sizes[folder], nil
		})
		if folder != c.folder || wrong != c.wrong || (unclear != "") != c.unclear {
			t.Errorf("%s: %q %q %q", name, folder, wrong, unclear)
		}
	}
}
