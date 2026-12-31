package start

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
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
		"replica":               {map[string]string{"19/docker.replica/PG_VERSION": "19\n", "19/docker.replica/data/PG_VERSION": "19\n"}, HasReplica, ""},
		"rest of a copy":        {map[string]string{"19/docker.replica/PG_VERSION": "19\n", "19/docker.replica/state.json": `{"format":1,"state":"copying","system_id":"0"}`, "19/docker.replica/data/PG_VERSION": "19\n"}, CopyStopped, ""},
		"copy, new folder":      {map[string]string{"19/docker.replica/": ""}, CopyStopped, ""},
		"copy, other database":  {map[string]string{"19/docker.replica/": "", "data/PG_VERSION": "19\n", "data/global/pg_control": "x"}, OtherFolder, "data"},
		"copy, older database":  {map[string]string{"19/docker.replica/PG_VERSION": "19\n", "18/docker/PG_VERSION": "18\n"}, OtherVersion, "18"},
		"copy, volume root":     {map[string]string{"19/docker.replica/": "", "PG_VERSION": "19\n"}, RootFolder, ""},
		"copy and a restore":    {map[string]string{"19/docker.replica/": "", "19/docker.restoring/a": "x"}, Restoring, ""},
		"replica elsewhere":     {map[string]string{"data.replica/PG_VERSION": "19\n"}, OtherFolder, "data.replica"},
		"replica and database":  {map[string]string{"19/docker/PG_VERSION": "19\n", "19/docker/global/pg_control": "x", "19/docker.replica/PG_VERSION": "19\n"}, HasData, ""},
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

// TestReplicaFolder has PGDATA in a folder with the name of a replica. A database
// of the customer starts there, but never the copy inside a replica.
func TestReplicaFolder(t *testing.T) {
	database := func(folder string) map[string]string {
		return map[string]string{folder + "/PG_VERSION": "19\n", folder + "/global/pg_control": "x"}
	}
	two := database("a.replica/data")
	maps.Copy(two, database("a.replica"))
	copied := database("a.replica/data")
	copied["a.replica/PG_VERSION"], copied["a.replica/state.json"] = "19\n", "{}"
	for name, c := range map[string]struct {
		files map[string]string
		data  string
		state Volume
	}{
		"own, below":        {database("a.replica/live"), "a.replica/live", HasData},
		"own, same name":    {database("a.replica/data"), "a.replica/data", HasData},
		"own, suffix":       {database("a.replica"), "a.replica", HasData},
		"own, two":          {two, "a.replica/data", HasData},
		"copy":              {copied, "a.replica/data", HasReplica},
		"folder of a copy":  {copied, "a.replica", Damaged},
		"other in a folder": {copied, "a.replica/live", OtherFolder},
	} {
		root := t.TempDir()
		files(t, root, c.files)
		if state, detail, err := Inspect(root, filepath.Join(root, c.data), "19"); err != nil || state != c.state {
			t.Errorf("%s: %v %q %v, want %v", name, state, detail, err, c.state)
		}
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

// TestInspectLink has a link in PGDATA, and the rest of a copy behind it. Without
// REPLICA_OF, the refusal must name the replica, and not a different database.
func TestInspectLink(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "real/docker.replica")
	if err := errors.Join(os.MkdirAll(folder, 0o700), os.Symlink("real", filepath.Join(root, "19")),
		os.WriteFile(folder+"/PG_VERSION", []byte("19\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "19/docker")
	if got, detail, err := Inspect(root, data, "19"); got != CopyStopped || err != nil {
		t.Errorf("%d %q %v", got, detail, err)
	}
	other := filepath.Join(root, "real/data")
	if err := errors.Join(os.Mkdir(other, 0o700), os.WriteFile(other+"/PG_VERSION", []byte("19\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if got, detail, err := Inspect(root, data, "19"); got != OtherFolder || detail != other || err != nil {
		t.Errorf("with a database: %d %q %v", got, detail, err)
	}
}

// TestObstacle has a link in each part of the path to a replica.
func TestObstacle(t *testing.T) {
	for _, place := range []string{"", "19", "19/docker", "19/docker.replica", "19/docker.replica/data"} {
		for kind, want := range map[string]string{"folder": "", "link": "The symbolic link is ", "link to nothing": "The symbolic link is ", "file": "The file is "} {
			root := filepath.Join(t.TempDir(), "root")
			path, other := filepath.Join(root, place), t.TempDir()
			err := os.MkdirAll(filepath.Dir(path), 0o700)
			switch kind {
			case "folder":
				err = errors.Join(err, os.Mkdir(path, 0o700))
			case "link":
				err = errors.Join(err, os.Symlink(other, path))
			case "link to nothing":
				err = errors.Join(err, os.Symlink(filepath.Join(other, "nothing"), path))
			case "file":
				err = errors.Join(err, os.WriteFile(path, nil, 0o600))
			}
			if err != nil {
				t.Fatal(err)
			}
			if want != "" {
				want += path + "."
			}
			if got, err := Obstacle(root, filepath.Join(root, "19/docker")); got != want || err != nil {
				t.Errorf("%s at %q: %q %v", kind, place, got, err)
			}
		}
	}
	// A link in a different place is not in the path.
	root := t.TempDir()
	if err := errors.Join(os.MkdirAll(filepath.Join(root, "19/docker.replica/data"), 0o700),
		os.Symlink("19", filepath.Join(root, "old")), os.Symlink("/", filepath.Join(root, "19/docker.replica/data/pg_wal"))); err != nil {
		t.Fatal(err)
	}
	if got, err := Obstacle(root, filepath.Join(root, "19/docker")); got != "" || err != nil {
		t.Errorf("a link in a different place: %q %v", got, err)
	}
}

// TestInside finds also a mount that is no volume of the customer, because its
// files are not from the outer volume.
func TestInside(t *testing.T) {
	const folder = "/var/lib/postgresql/19/docker.replica"
	line := func(mount string) string { return "102 100 0:64 / " + mount + " rw - 9p none rw,aname=/\n" }
	for mount, want := range map[string][]string{
		folder:                        {folder},
		folder + "/data":              {folder + "/data"},
		folder + `/data/a\040b`:       {folder + "/data/a b"},
		folder + "s":                  nil,
		"/var/lib/postgresql/19":      nil,
		"/var/lib/postgresql/19/data": nil,
	} {
		if got := Inside(line("/")+line("/var/lib/postgresql")+line(mount), folder); !slices.Equal(got, want) {
			t.Errorf("%s: %q", mount, got)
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

// TestElsewhere has the recorded lists of Magic Containers and Docker. Only the
// first list of each has all mounts of the system.
func TestElsewhere(t *testing.T) {
	const top, data = "/var/lib/postgresql", "/var/lib/postgresql/19/docker"
	content, err := os.ReadFile("testdata/mounts.txt")
	if err != nil {
		t.Fatal(err)
	}
	type list struct {
		mounts string
		sizes  map[string]int64
		kinds  map[string]string
	}
	lists := map[string]list{}
	for _, section := range strings.Split(string(content), "=== ")[1:] {
		name, rest, _ := strings.Cut(section, "\n")
		mounts, sizes, _ := strings.Cut(rest, "--- mount|")
		l := list{mounts, map[string]int64{}, map[string]string{}}
		for _, line := range strings.Split(sizes, "\n")[1:] {
			if f := strings.Split(line, "|"); len(f) == 7 {
				l.kinds[f[0]] = f[1]
				if l.sizes[f[0]], err = strconv.ParseInt(f[5], 10, 64); err != nil {
					t.Fatal(err)
				}
			}
		}
		lists[name] = l
	}
	const cloud, docker = "Magic Containers, 1 GB volume at /data", "Docker, named volume at /data"
	// changed replaces a text in a list, and the size and the kind of /data.
	changed := func(name, old, text string, size int64, kind string) list {
		l := lists[name]
		if !strings.Contains(l.mounts, old) {
			t.Fatalf("%s has no %q", name, old)
		}
		sizes, kinds := maps.Clone(l.sizes), maps.Clone(l.kinds)
		for _, folder := range []string{"/data", "/my data"} {
			sizes[folder], kinds[folder] = size, kind
		}
		return list{strings.Replace(l.mounts, old, text, 1), sizes, kinds}
	}
	type want struct{ certain, possible string }
	cases := map[string]want{
		"Magic Containers, no volume": {},
		cloud:                         {"/data", ""},
		"Magic Containers, 1 GB volume at /var/lib/postgresql and 1 GB volume at /data":            {"/data", ""},
		"Magic Containers, 1 GB volume at /var/lib and 1 GB volume at /docker-entrypoint-initdb.d": {"/var/lib /docker-entrypoint-initdb.d", ""},
		docker:                                {"", "/data"},
		"Docker, folder of the host at /data": {"", "/data"},
		"Docker, one read-only file of the host for POSTGRES_PASSWORD_FILE": {},
		"Docker, read-only folder of the host at /data":                     {},
		"Docker, --tmpfs /data":                                             {},
	}
	if len(lists) != len(cases) {
		t.Errorf("%d lists", len(lists))
	}
	for name, l := range map[string]list{
		"largest":        changed(cloud, "/data", "/data", Largest, "folder"),
		"too large":      changed(cloud, "/data", "/data", 2*Largest, "folder"),
		"no size":        changed(cloud, "/data", "/data", 0, "folder"),
		"size fails":     changed(cloud, "/data", "/data", -1, "folder"),
		"temporary":      changed(cloud, "/data", "/data", 2*host, "folder"),
		"read-only":      changed(cloud, "/data rw", "/data ro", 1<<30, "folder"),
		"read-only disk": changed(docker, "/data rw,relatime master:1 - ext4 /dev/x rw", "/data rw,relatime master:1 - ext4 /dev/x ro", 1<<30, "folder"),
		"file":           changed(cloud, "/data", "/data", 1<<30, "file"),
		"kind fails":     changed(cloud, "/data", "/data", 1<<30, ""),
		"space":          changed(cloud, "/data", `/my\040data`, 1<<30, "folder"),
		"holds the root": changed(docker, " "+top+" ", " /etc/other ", 1<<30, "folder"),
	} {
		lists[name] = l
	}
	for name, w := range map[string]want{
		"largest": {"/data", ""}, "too large": {"", "/data"}, "no size": {"", "/data"}, "size fails": {"", "/data"},
		"temporary": {}, "read-only": {}, "read-only disk": {}, "file": {}, "kind fails": {"", "/data"}, "space": {"/my data", ""},
	} {
		cases[name] = w
	}
	// Without a mount at the root, a volume at a parent has the database.
	parent := lists["holds the root"]
	parent.mounts = strings.Replace(parent.mounts, " /data ", " /var/lib ", 1)
	lists["holds the root"], cases["holds the root"] = parent, want{}

	for name, w := range cases {
		l, ok := lists[name]
		if !ok {
			t.Errorf("no list %q", name)
			continue
		}
		certain, possible := Elsewhere(l.mounts, top, data, func(folder string) (int64, error) {
			if l.sizes[folder] < 0 {
				return 0, errors.New("no answer")
			}
			return l.sizes[folder], nil
		}, func(path string) (bool, error) {
			if l.kinds[path] == "" {
				return false, errors.New("no answer")
			}
			return l.kinds[path] == "folder", nil
		})
		if got := (want{strings.Join(certain, " "), strings.Join(possible, " ")}); got != w {
			t.Errorf("%s: %q, want %q", name, got, w)
		}
	}
}

// counted counts the files and folders that somebody opens.
type counted struct {
	fs.FS
	n int
}

func (c *counted) Open(name string) (fs.File, error) {
	c.n++
	return c.FS.Open(name)
}

// TestLargeVolume has many folders, and no database at the usual places.
func TestLargeVolume(t *testing.T) {
	files := fstest.MapFS{}
	for i := range 20 * most {
		files[strconv.Itoa(i)+"/docker/file"] = &fstest.MapFile{}
	}
	volume := &counted{FS: files}
	if ForDatabase(volume, "19/docker") {
		t.Error("a volume with other files is for a database")
	}
	if volume.n > 3*most {
		t.Errorf("the search opens %d files", volume.n)
	}
}
