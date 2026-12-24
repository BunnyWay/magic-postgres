package scale

import (
	"errors"
	"os"
	"syscall"
)

// lockFile takes a lock that also works between processes, until the file
// closes. The kernel releases it after a crash. With syscall.LOCK_NB, it returns
// syscall.EWOULDBLOCK if somebody else has the lock.
func lockFile(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// openLock opens a file that exists only for its lock, and takes the lock.
func openLock(path string, how int) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f, how); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// syncDir makes a new or renamed file in the folder durable.
func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
