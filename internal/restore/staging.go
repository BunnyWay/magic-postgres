package restore

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	// restoring is the end of the name of the folder for a restore. The settings
	// must refuse a PGDATA with this name, so such a folder is never a complete
	// database.
	restoring   = ".restoring"
	stagedData  = "data"
	markerFile  = "marker.json"
	markerDraft = "marker.tmp"
)

// Reserved tells if a path is a folder that only a restore uses, or is inside
// one.
func Reserved(path string) bool { return strings.Contains(path+"/", restoring+"/") }

// Volume is where the database goes. The caller must hold the lock of the
// volume.
type Volume struct {
	// Root is where the volume is attached. Data is the database folder.
	Root, Data string
	// Own gives a file to the user of Postgres. It must not follow a link.
	Own func(path string) error
}

// marker proves that a folder is ours. Only root can change it.
type marker struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
	Data    string `json:"data"`
}

// staging is a path in the folder of the restore, next to the database.
func (v Volume) staging(name string) string { return filepath.Join(v.Data+restoring, name) }

// inspect looks for a database and for the rest of an earlier restore, and
// changes nothing. It is an error if there is a file that is not ours.
func (v Volume) inspect() (found bool, err error) {
	if err := v.path(); err != nil {
		return false, err
	}
	if err := v.empty(); err != nil {
		return false, err
	}
	return v.leftover()
}

// path checks the way to the database. A link can lead out of the volume.
func (v Volume) path() error {
	unsafe := func(detail string) error { return problem(ReasonVolume, detail) }
	clean := func(path string) bool { return filepath.IsAbs(path) && filepath.Clean(path) == path }
	if !clean(v.Root) || !clean(v.Data) || !strings.HasPrefix(v.Data, strings.TrimSuffix(v.Root, "/")+"/") || Reserved(v.Data) || v.Own == nil {
		return unsafe("the database folder must be inside the volume")
	}
	if info, err := os.Lstat(v.Root); err != nil || !info.IsDir() {
		return because(ReasonVolume, "the volume is not there", err)
	}
	for folder := filepath.Dir(v.Data); folder != v.Root; folder = filepath.Dir(folder) {
		info, err := os.Lstat(folder)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return because(ReasonVolume, "the way to the database folder has a link or a file", err)
		}
	}
	return nil
}

// empty tells if the volume can take the database.
func (v Volume) empty() error {
	info, err := os.Lstat(v.Data)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() {
		return because(ReasonVolume, "the database folder is not a folder", err)
	}
	entries, err := os.ReadDir(v.Data)
	if err != nil || len(entries) > 0 {
		return because(ReasonVolume, "the database folder has files", err)
	}
	// The last step gives a folder its name, and this works only on one disk.
	if device(info) != deviceOf(filepath.Dir(v.Data)) {
		return problem(ReasonVolume, "the database folder is a volume of its own")
	}
	return nil
}

// leftover finds the folder of an earlier restore, and proves that it is ours.
func (v Volume) leftover() (found bool, err error) {
	foreign := func(err error) (bool, error) {
		return false, because(ReasonVolume, "the folder "+filepath.Base(v.staging(""))+" is not from this image", err)
	}
	info, err := os.Lstat(v.staging(""))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || device(info) != deviceOf(filepath.Dir(v.Data)) {
		return foreign(err)
	}
	entries, err := os.ReadDir(v.staging(""))
	if err != nil {
		return foreign(err)
	}
	var marked, data bool
	for _, e := range entries {
		switch {
		case e.Name() == markerFile && e.Type().IsRegular():
			marked = true
		case e.Name() == markerDraft && e.Type().IsRegular():
		case e.Name() == stagedData && e.IsDir():
			data = true
		default:
			return foreign(nil)
		}
	}
	if !marked {
		// The marker is the first file and the last one. Without it, there can be
		// no data.
		if data {
			return foreign(nil)
		}
		return true, nil
	}
	content, err := readFile(v.staging(markerFile))
	if err != nil {
		return foreign(err)
	}
	var m marker
	if err := decode(content, &m); err != nil || m.Version != formatVersion || m.Data != v.Data || !idPattern.MatchString(m.ID) {
		return foreign(err)
	}
	return true, nil
}

// clear removes the rest of an earlier restore. It removes the marker last.
func (v Volume) clear() error {
	if err := v.path(); err != nil {
		return err
	}
	if found, err := v.leftover(); !found || err != nil {
		return err
	}
	err := os.RemoveAll(v.staging(stagedData))
	for _, name := range []string{markerDraft, markerFile, ""} {
		if err != nil {
			break
		}
		if err = os.Remove(v.staging(name)); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	if err == nil {
		err = syncFolder(filepath.Dir(v.Data))
	}
	if err != nil {
		return because(ReasonVolume, "the image cannot delete the rest of an earlier restore", err)
	}
	return nil
}

// create makes an empty folder for the database, and returns its path.
func (v Volume) create(id string) (folder string, err error) {
	folder = v.staging(stagedData)
	err = func() error {
		if err := os.MkdirAll(filepath.Dir(v.Data), 0o755); err != nil {
			return err
		}
		if err := os.Mkdir(v.staging(""), 0o711); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		// Postgres must reach its own folder, but must not change the marker.
		if err := os.Chmod(v.staging(""), 0o711); err != nil {
			return err
		}
		m := encode(marker{formatVersion, id, v.Data})
		if err := replace(v.staging(markerDraft), v.staging(markerFile), m, nil); err != nil {
			return err
		}
		if err := syncFolder(filepath.Dir(v.Data)); err != nil {
			return err
		}
		if err := os.Mkdir(folder, 0o700); err != nil {
			return err
		}
		return v.Own(folder)
	}()
	if err != nil {
		return "", because(ReasonVolume, "the image cannot write to it", err)
	}
	return folder, nil
}

// publish gives the database its name. This is one step, so a crash leaves the
// complete database or none.
func (v Volume) publish() error {
	if err := v.path(); err != nil {
		return err
	}
	if err := v.empty(); err != nil {
		return err
	}
	// This deletes only an empty folder.
	if err := os.Remove(v.Data); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return because(ReasonVolume, "the database folder has files", err)
	}
	if err := os.Rename(v.staging(stagedData), v.Data); err != nil {
		return because(ReasonVolume, "the image cannot move the database to its folder", err)
	}
	if err := errors.Join(syncFolder(filepath.Dir(v.Data)), v.clear()); err != nil {
		return &Problem{Reason: ReasonVolume, Detail: "the image cannot complete the last step", Err: err, Published: true}
	}
	return nil
}

// free is the space that Postgres can use on the disk of a folder.
func free(folder string) (int64, error) {
	for {
		var s syscall.Statfs_t
		err := syscall.Statfs(folder, &s)
		if errors.Is(err, fs.ErrNotExist) && folder != "/" {
			folder = filepath.Dir(folder)
			continue
		}
		return int64(s.Bavail) * s.Bsize, err
	}
}

func device(info fs.FileInfo) uint64 { return uint64(info.Sys().(*syscall.Stat_t).Dev) }

func deviceOf(folder string) uint64 {
	info, err := os.Lstat(folder)
	if err != nil {
		return 0
	}
	return device(info)
}

// readFile reads a small file. It does not follow a link, and does not wait
// for a pipe.
func readFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.Join(errNotAFile, err)
	}
	return io.ReadAll(io.LimitReader(f, maxDocument+1))
}

// replace writes a file in one step. The draft must be in the same folder.
func replace(draft, path string, content []byte, own func(string) error) (err error) {
	if err := os.Remove(draft); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// O_EXCL does not follow a link that appears now.
	f, err := os.OpenFile(draft, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if own != nil {
		if err := own(draft); err != nil {
			return err
		}
	}
	if err := os.Rename(draft, path); err != nil {
		return err
	}
	return syncFolder(filepath.Dir(path))
}

// syncFolder makes a new name in a folder permanent.
func syncFolder(folder string) error {
	f, err := os.Open(folder)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
