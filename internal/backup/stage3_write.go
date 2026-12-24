package backup

import (
	"errors"
	"os"
	"path/filepath"
)

// Write puts the configuration in a file that only its owner can change, and
// that only the group can also read. The folder must be outside the volume, so
// that the secrets never go into a backup.
func (c Config) Write(path string, group int) error {
	content, err := c.render()
	if err != nil {
		return err
	}
	folder := filepath.Dir(path)
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("the configuration must have a full path")
	}
	if inside(c.Data, folder) || inside(c.Spool, folder) {
		return errors.New("the configuration must be outside the database and the spool")
	}
	info, err := os.Lstat(folder)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
		return errors.New("the folder of the configuration must be a real folder that only its owner can change")
	}
	return replace(path, []byte(content), 0o640, -1, group)
}

// replace writes a file in one step. A reader, or a crash, finds the old
// content or the new content, and never a part. An owner of -1 is the user of this process.
func replace(path string, content []byte, mode os.FileMode, owner, group int) (err error) {
	// The new file starts with rights for the owner only.
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() {
		f.Close()
		if err != nil {
			os.Remove(f.Name())
		}
	}()
	if err := f.Chown(owner, group); err != nil {
		return err
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if _, err := f.Write(content); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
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
