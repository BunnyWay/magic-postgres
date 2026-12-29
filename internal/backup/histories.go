package backup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// archiveHistories asks Postgres to upload the history files of its timelines
// again. After a restore, the database is on a new timeline. Postgres uploads the
// history of it only one time, to the place of that moment. Without this file, no
// restore can use the backups at a new place.
//
// Call it only for an empty place, and before Postgres runs. At a place with
// files, a different history with the same name blocks the archive.
func archiveHistories(data string) error {
	// The folder pg_wal can be a link, also to a folder outside of the database.
	wal := filepath.Join(data, "pg_wal")
	entries, err := os.ReadDir(wal)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if historyPattern.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return nil
	}
	uid, gid, err := owner(os.Stat(data))
	if err != nil {
		return err
	}
	folder, err := openOwned(wal, uid)
	if err != nil {
		return err
	}
	defer folder.Close()
	// Postgres makes this folder too if it is missing, but without the marks.
	const status = "archive_status"
	err = folder.Mkdir(status, 0o700)
	if err == nil {
		err = folder.Lchown(status, uid, gid)
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	marks, err := openOwned(filepath.Join(wal, status), uid)
	if err != nil {
		return err
	}
	defer marks.Close()
	for _, name := range names {
		if err := markReady(marks, name, uid, gid); err != nil {
			return errors.Join(errors.New("the image cannot mark a history file for the archive"), err)
		}
	}
	f, err := marks.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// openOwned opens a folder, also through a link. Postgres can write to the volume,
// and the image runs as root. So the folder must be one that Postgres can change
// itself.
func openOwned(path string, uid int) (*os.Root, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	if other, _, err := owner(root.Stat(".")); err != nil || other != uid {
		return nil, errors.Join(errors.New("the folder "+filepath.Base(path)+" does not belong to the owner of the database"), err, root.Close())
	}
	return root, nil
}

// markReady makes a new mark, and never opens an old one: it can be a link.
func markReady(marks *os.Root, name string, uid, gid int) error {
	if err := marks.Remove(name + ".ready"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := marks.OpenFile(name+".ready", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Chown(uid, gid), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := marks.Remove(name + ".done"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func owner(info fs.FileInfo, err error) (uid, gid int, _ error) {
	if err != nil {
		return 0, 0, err
	}
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, errors.New("the owner of a folder is not known")
	}
	return int(s.Uid), int(s.Gid), nil
}
