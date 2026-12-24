package start

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BunnyWay/magic-postgres/internal/restore"
)

// creating is the end of the folder name during a creation. The settings refuse
// a PGDATA with this name, so such a folder is never a complete database.
const creating = ".creating"

// Inspect looks for a database on the volume, and changes nothing. The detail
// is the version for OtherVersion, the folder for OtherFolder, and the file for
// LockEmpty.
func Inspect(root, data, major string) (state Volume, detail string, err error) {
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
	return state, detail, nil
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

// Mounts reads the list of mounts from /proc/self/mountinfo. "folder" is where
// the customer attached the volume of the database, or empty. "wrong" is a volume that the
// database would not use, or that is the database folder itself. Then a new
// database is not possible.
func Mounts(mountinfo, root, data string) (folder, wrong string) {
	for _, line := range strings.Split(mountinfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		source, mount := fields[3], fields[4]
		if !within(root, mount) || temporary.MatchString(source) {
			continue
		}
		if !within(mount, data) || mount == data {
			wrong = mount
		}
		if within(mount, data) && len(mount) >= len(folder) {
			folder = mount
		}
	}
	return folder, wrong
}

// within tells if a path is a folder, or is inside it.
func within(folder, path string) bool {
	return path == folder || strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
}

// Reserved tells if a path is a folder that only a creation uses, or is inside
// one.
func Reserved(path string) bool { return strings.Contains(path+"/", creating+"/") }
