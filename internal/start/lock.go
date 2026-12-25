package start

import (
	"errors"
	"os"
	"syscall"
)

// ErrInUse means that a different container uses the volume.
var ErrInUse = errors.New("a different container uses the volume")

// Lock reserves a folder until the container ends, and changes nothing in it.
// Postgres has a lock too, but that lock does not work between containers.
func Lock(folder string) error {
	f, err := os.Open(folder)
	if err != nil {
		return err
	}
	// The file stays open, because the lock ends with it.
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		f.Close()
		return ErrInUse
	}
	locked = append(locked, f)
	return err
}

// locked keeps the files, so that the garbage collector does not close them.
var locked []*os.File
