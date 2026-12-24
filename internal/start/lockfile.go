package start

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// lockFile has the process number of the server that uses a database folder.
const lockFile = "postmaster.pid"

// emptyLock tells if the lock file exists, but has no content. Postgres creates
// the file and then writes into it, so a kill between these steps leaves this.
// Postgres then refuses each start.
//
// Nobody can prove here that the file is old. The lock of the volume holds back
// only containers of this image on this computer, and a process number means
// nothing in a different container. So the image reports the file, and never
// deletes it.
func emptyLock(data string) (path string, empty bool, err error) {
	path = filepath.Join(data, lockFile)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, false, nil
	}
	if err != nil {
		return path, false, err
	}
	return path, info.Mode().IsRegular() && info.Size() == 0, nil
}
