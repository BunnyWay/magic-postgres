package tlsconfig

import (
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	// NoGroup means that only the user of this program can read the folder.
	NoGroup = -1
	// unfinished starts the name of a file that is not complete.
	unfinished = ".new-"
	// largest is more than any real chain needs.
	largest = 1 << 20
)

// Folder keeps certificates with their keys, one pair in one file. All work
// stays inside the folder, also if somebody replaces its path with a link.
type Folder struct {
	path  string
	root  *os.Root
	group int
}

// OpenFolder opens a folder for certificates, and creates it if necessary. Its
// parent must exist.
//
// "database" is the database folder. A backup contains all of it, so the two
// must not contain each other. It can be missing on the volume, and it can be
// empty for a folder that is not on the volume.
//
// "group" can read the files, but cannot change them. It is for the user of
// Postgres. NoGroup gives access to nobody else.
//
// An unsafe folder is a problem, and stays as it is: somebody else can already
// know the keys inside.
func OpenFolder(path, database string, group int) (*Folder, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, problem(ReasonFolder, "")
	}
	if database != "" {
		if err := outside(path, database); err != nil {
			return nil, err
		}
	}
	f := &Folder{path: path, group: group}
	if err := f.open(); err != nil {
		f.Close()
		return nil, because(ReasonFolder, err)
	}
	return f, nil
}

// outside refuses a folder that a backup would contain.
func outside(path, database string) error {
	if !filepath.IsAbs(database) {
		return problem(ReasonInBackup, "")
	}
	ours, err := resolve(path)
	if err != nil {
		return because(ReasonFolder, err)
	}
	theirs, err := resolve(database)
	if err != nil {
		return because(ReasonFolder, err)
	}
	if within(theirs, ours) || within(ours, theirs) {
		return problem(ReasonInBackup, "")
	}
	return nil
}

// resolve follows all links in the part of the path that exists.
func resolve(path string) (string, error) {
	path = filepath.Clean(path)
	real, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, fs.ErrNotExist) || path == "/" {
		return real, err
	}
	// A link to nothing is not the same as nothing.
	if _, err := os.Lstat(path); err == nil {
		return "", errLink
	}
	parent, err := resolve(filepath.Dir(path))
	return filepath.Join(parent, filepath.Base(path)), err
}

func within(folder, path string) bool {
	return path == folder || strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
}

var (
	errLink       = errors.New("a link is in the place of a file or a folder")
	errPermission = errors.New("the owner or the permissions are wrong")
	errSize       = errors.New("the file is too large")
)

func (f *Folder) open() error {
	parent, err := os.OpenRoot(filepath.Dir(f.path))
	if err != nil {
		return err
	}
	defer parent.Close()
	name := filepath.Base(f.path)
	if err := parent.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	seen, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	if !seen.IsDir() {
		return errLink
	}
	if f.root, err = parent.OpenRoot(name); err != nil {
		return err
	}
	info, err := f.root.Stat(".")
	if err != nil {
		return err
	}
	switch {
	case !os.SameFile(seen, info):
		return errLink
	case !mine(info) || info.Mode().Perm()&0o027 != 0:
		return errPermission
	}
	mode := os.FileMode(0o700)
	if f.group != NoGroup {
		mode = 0o750
		if err := f.root.Chown(".", -1, f.group); err != nil {
			return err
		}
	}
	if err := f.root.Chmod(".", mode); err != nil {
		return err
	}
	return f.clean()
}

// clean deletes the files that a crash left. Only one program writes here.
func (f *Folder) clean() error {
	all, err := fs.ReadDir(f.root.FS(), ".")
	if err != nil {
		return err
	}
	for _, e := range all {
		if strings.HasPrefix(e.Name(), unfinished) {
			err = errors.Join(err, f.root.Remove(e.Name()))
		}
	}
	return err
}

func mine(info fs.FileInfo) bool {
	s, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(s.Uid) == os.Geteuid()
}

// Path is the complete name of a file in the folder.
func (f *Folder) Path(name string) string { return filepath.Join(f.path, name) }

// Close ends the use of the folder. The files stay.
func (f *Folder) Close() error {
	if f == nil || f.root == nil {
		return nil
	}
	return f.root.Close()
}

func (f *Folder) mode() os.FileMode {
	if f.group == NoGroup {
		return 0o600
	}
	return 0o640
}

// save replaces a file in one step. A reader sees the old pair or the new pair,
// and a crash leaves one of them.
func (f *Folder) save(name string, m *Material) error {
	return because(ReasonStorage, f.replace(name, m.encode()))
}

// mark creates an empty file. Only its name has a meaning.
func (f *Folder) mark(name string) error { return because(ReasonStorage, f.replace(name, nil)) }

func (f *Folder) replace(name string, content []byte) (err error) {
	temporary := unfinished + rand.Text()
	file, err := f.root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, f.root.Remove(temporary))
		}
	}()
	// The permissions are complete before the key is in the file.
	if f.group != NoGroup {
		err = file.Chown(-1, f.group)
	}
	if err == nil {
		err = file.Chmod(f.mode())
	}
	if err == nil {
		_, err = file.Write(content)
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err = f.root.Rename(temporary, name); err != nil {
		return err
	}
	return f.sync()
}

// sync makes the new name permanent. After it fails, the file is new, but a
// crash of the node can bring the old one back.
func (f *Folder) sync() error {
	folder, err := f.root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(folder.Sync(), folder.Close())
}

// load reads and checks a pair. It refuses a file that somebody else can read
// or change, because its key is not a secret any more.
func (f *Folder) load(name string, now time.Time) (*Material, error) {
	content, err := f.read(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &Problem{Reason: ReasonMissing, Err: err}
	}
	if err != nil {
		return nil, &Problem{Reason: ReasonFile, Err: err}
	}
	m, err := decode(content, now)
	switch {
	case err == nil, is(err, ReasonExpired), is(err, ReasonNotYetValid):
		return m, err
	}
	return nil, &Problem{Reason: ReasonFile, Err: err}
}

func (f *Folder) read(name string) ([]byte, error) {
	seen, err := f.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	// Before the file is open, because a pipe would block.
	if !seen.Mode().IsRegular() {
		return nil, errLink
	}
	file, err := f.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	switch {
	case err != nil:
		return nil, err
	case !os.SameFile(seen, info):
		return nil, errLink
	case !mine(info) || info.Mode().Perm()&^f.mode() != 0 || f.group != NoGroup && int(info.Sys().(*syscall.Stat_t).Gid) != f.group:
		return nil, errPermission
	case info.Size() > largest:
		return nil, errSize
	}
	return io.ReadAll(io.LimitReader(file, largest))
}

// remove deletes a file. A missing file is not a problem.
func (f *Folder) remove(name string) error {
	err := f.root.Remove(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = f.sync()
	}
	return because(ReasonStorage, err)
}
