package scale

import (
	"errors"
	"os"
	"syscall"
)

// lockFile takes a lock that also works between processes, until the file
// closes. The kernel releases it after a crash. With syscall.LOCK_NB, it returns
// syscall.EWOULDBLOCK if somebody else has the lock.
//
// Control keeps the descriptor open until the call ends. With Fd, a Close at the
// same time could give its number, and so the lock, to a different file.
func lockFile(f *os.File, how int) error {
	raw, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var locked error
	err = raw.Control(func(fd uintptr) {
		for {
			if locked = syscall.Flock(int(fd), how); !errors.Is(locked, syscall.EINTR) {
				return
			}
		}
	})
	if err != nil {
		return err
	}
	return locked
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

// closeLock releases the lock of openLock, and closes the file. A close alone is not enough: a
// child process between fork and exec has the file too, and keeps the lock until its exec.
func closeLock(f *os.File) error {
	return errors.Join(lockFile(f, syscall.LOCK_UN), f.Close())
}

// syncDir makes a new or renamed file in the folder durable.
func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
