package start

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/BunnyWay/magic-postgres/internal/replica"
	"github.com/BunnyWay/magic-postgres/internal/restore"
)

// creating is the end of the folder name during a creation. The settings refuse
// a PGDATA with this name, so such a folder is never a complete database.
const creating = ".creating"

// Inspect looks for a database on the volume, and changes nothing. The detail
// is the version for OtherVersion, the folder for OtherFolder, and the file for
// LockEmpty.
func Inspect(root, data, major string) (state Volume, detail string, err error) {
	if inside, err := replica.Inside(data); err != nil {
		return Unreadable, "", err
	} else if inside {
		return HasReplica, "", nil
	}
	entries, err := os.ReadDir(data)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Unreadable, "", err
	}
	if len(entries) > 0 {
		version, err := version(data)
		if err != nil {
			return Unreadable, "", err
		}
		if version != "" && version != major {
			return OtherVersion, version, nil
		}
		_, err = os.Stat(filepath.Join(data, "global", "pg_control"))
		switch {
		case version == "" || errors.Is(err, fs.ErrNotExist):
			return Damaged, "", nil
		case err != nil:
			return Unreadable, "", err
		}
		if path, empty, err := emptyLock(data); err != nil {
			return Unreadable, "", err
		} else if empty {
			return LockEmpty, path, nil
		}
		return HasData, "", nil
	}
	// rest is the folder of a copy that did not end.
	var rest fs.FileInfo
	if folder, err := os.Lstat(replica.Folder(data)); err == nil {
		if !replica.Interrupted(data, major) {
			return HasReplica, "", nil
		}
		rest = folder
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Unreadable, "", err
	}

	// An empty folder is not enough. The official image of an older version
	// uses other folders, so look for a database in the full volume.
	state = Empty
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		// A creation can stop, and then the customer can change PGDATA.
		if strings.HasSuffix(path, creating) {
			return fs.SkipDir
		}
		// The rest of a copy is no database. The volume can have one next to it.
		// Without REPLICA_OF, PGDATA can have a link, and then its path is different.
		if rest != nil {
			if folder, err := entry.Info(); err != nil {
				return err
			} else if os.SameFile(folder, rest) {
				return fs.SkipDir
			}
		}
		if restore.Reserved(path) {
			state = Restoring
			return fs.SkipDir
		}
		if _, err := os.Stat(filepath.Join(path, "PG_VERSION")); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		version, err := version(path)
		switch {
		case err != nil:
			return err
		case version == "":
			state = Damaged
		case version != major:
			state, detail = OtherVersion, version
		case path == root:
			state = RootFolder
		default:
			state, detail = OtherFolder, path
		}
		return fs.SkipAll
	})
	if err != nil {
		return Unreadable, "", err
	}
	if rest != nil && state == Empty {
		state = CopyStopped
	}
	return state, detail, nil
}

// Obstacle finds a link or a file in the path from the root to the database
// folder, or to the database folder of its replica. It follows no link. The list
// of mounts and Inspect use paths without links, so they prove only such a place.
func Obstacle(root, data string) (detail string, err error) {
	for _, end := range []string{data, replica.Data(data)} {
		path := root
		for _, name := range strings.Split(strings.TrimPrefix(end, root), "/") {
			path = filepath.Join(path, name)
			info, err := os.Lstat(path)
			switch {
			case errors.Is(err, fs.ErrNotExist):
			case err != nil:
				return "", err
			case info.Mode().Type() == fs.ModeSymlink:
				return "The symbolic link is " + path + ".", nil
			case !info.IsDir():
				return "The file is " + path + ".", nil
			}
		}
	}
	return "", nil
}

// version reads the major version of a database folder.
func version(folder string) (string, error) {
	content, err := os.ReadFile(filepath.Join(folder, "PG_VERSION"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(content)), err
}

// temporary finds the volumes that Docker and Kubernetes create on their own
// for an image. They have a long number in their name, and they disappear with
// the container.
var temporary = regexp.MustCompile(`/[0-9a-f]{64}(/|$)`)

const (
	// Largest is the size of the largest volume on Magic Containers.
	Largest = 100 << 30
	// host is far above it. Only the disk of a host is so large.
	host = 10 * Largest
)

// Size returns the size of the file system of a folder.
func Size(folder string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(folder, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Blocks) * int64(stat.Bsize), nil
}

// hidden tells if a line of mountinfo has the form of gVisor. It is the same
// for a volume of the customer and for a temporary one, without a name.
func hidden(fields []string) bool {
	n := len(fields)
	return n >= 9 && fields[3] == "/" && fields[n-4] == "-" && fields[n-3] == "9p" && fields[n-2] == "none"
}

// Mounts reads the list of mounts from /proc/self/mountinfo. "folder" is where
// the customer attached the volume of the database, or empty. "wrong" is a volume that the
// database would not use, or that is the database folder itself. Then a new
// database is not possible.
//
// gVisor hides the name of a temporary volume, but "size" then gives the disk
// of the host. If the size is not clear, the mount counts as a volume, and
// "unclear" has the reason.
func Mounts(mountinfo, root, data string, size func(string) (int64, error)) (folder, wrong, unclear string) {
	for _, line := range strings.Split(mountinfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		source, mount := fields[3], fields[4]
		if !within(root, mount) || temporary.MatchString(source) {
			continue
		}
		doubt := ""
		if hidden(fields) {
			switch n, err := size(mount); {
			case err != nil:
				doubt = "The size of " + mount + " is not known: " + err.Error() + "."
			case n > host:
				continue
			case n <= 0 || n > Largest:
				doubt = fmt.Sprintf("The size of %s is %d bytes.", mount, n)
			}
		}
		if !within(mount, data) || mount == data {
			wrong = mount
		}
		if within(mount, data) && len(mount) >= len(folder) {
			folder, unclear = mount, doubt
		}
	}
	return folder, wrong, unclear
}

// Inside returns each mount at a folder or below it, also a temporary one. Its
// files are not from the volume that has the folder. The path of the folder must
// have no links.
func Inside(mountinfo, folder string) (mounts []string) {
	for line := range strings.Lines(mountinfo) {
		if fields := strings.Fields(line); len(fields) >= 5 {
			if mount := unescape.Replace(fields[4]); within(folder, mount) {
				mounts = append(mounts, mount)
			}
		}
	}
	return mounts
}

// Elsewhere finds the folders outside the root that can be a volume of the
// customer. It is only for a database folder without a volume.
//
// "certain" has each folder with the form of gVisor and the size of a volume.
// Magic Containers attaches nothing else like it, but Docker with gVisor can.
// "possible" has all others.
//
// A file, a read-only folder, a tmpfs, and a mount of the system are in neither.
func Elsewhere(mountinfo, root, data string, size func(string) (int64, error), isFolder func(string) (bool, error)) (certain, possible []string) {
	// If nothing covers it, a parent of the root has the database.
	holder := "/"
	var mounts [][]string
	for _, line := range strings.Split(mountinfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 9 {
			continue
		}
		fields[4] = unescape.Replace(fields[4])
		if mount := fields[4]; within(mount, data) && len(mount) >= len(holder) {
			holder = mount
		}
		mounts = append(mounts, fields)
	}
	for _, fields := range mounts {
		source, mount, options, kind := fields[3], fields[4], fields[5], fields[len(fields)-3]
		switch {
		case mount == "/" || mount == holder || within(root, mount),
			within("/proc", mount) || within("/sys", mount) || within("/dev", mount),
			strings.HasPrefix(options, "ro") || strings.HasPrefix(fields[len(fields)-1], "ro"),
			kind == "tmpfs" && source == "/",
			temporary.MatchString(source):
			continue
		}
		folder, err := isFolder(mount)
		if err == nil && !folder {
			continue
		}
		if !hidden(fields) {
			possible = append(possible, mount)
			continue
		}
		switch n, sizeErr := size(mount); {
		case sizeErr == nil && n > host:
		case err == nil && sizeErr == nil && n > 0 && n <= Largest:
			certain = append(certain, mount)
		default:
			possible = append(possible, mount)
		}
	}
	return certain, possible
}

// unescape reads the characters that the kernel hides in a path of mountinfo.
var unescape = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

// IsFolder tells if a path is a folder.
func IsFolder(path string) (bool, error) {
	info, err := os.Stat(path)
	return err == nil && info.IsDir(), err
}

// most is how many entries of a volume the image looks at. A volume can be large.
const most = 100

// ForDatabase tells if a volume can only be for a database: it is empty, or it
// has a database at one of the usual places. "data" is the database folder
// inside a volume at the correct place.
func ForDatabase(volume fs.FS, data string) bool {
	top, err := volume.Open(".")
	if err != nil {
		return false
	}
	defer top.Close()
	folder, ok := top.(fs.ReadDirFile)
	if !ok {
		return false
	}
	entries, err := folder.ReadDir(most)
	if errors.Is(err, io.EOF) {
		return true
	}
	// A new volume on Magic Containers has only the folder "lost+found".
	if err == nil && len(entries) == 1 && entries[0].Name() == "lost+found" {
		return true
	}
	places := []string{data, "."}
	for _, entry := range entries {
		places = append(places, entry.Name(), entry.Name()+"/docker")
	}
	return slices.ContainsFunc(places, func(place string) bool {
		_, err := fs.Stat(volume, path.Join(place, "PG_VERSION"))
		return err == nil
	})
}

// within tells if a path is a folder, or is inside it.
func within(folder, path string) bool {
	return path == folder || strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
}

// Reserved tells if a path is a folder that only a creation uses, or is inside
// one.
func Reserved(path string) bool { return strings.Contains(path+"/", creating+"/") }
