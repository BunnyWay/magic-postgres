package control

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

const socketFile = "control.sock"

var (
	// ErrUnsafe means that a different user can have changed the place of the
	// socket. The package then changes nothing there.
	ErrUnsafe = errors.New("control: the place of the socket is not safe")
	// ErrInUse means that a different process listens there.
	ErrInUse = errors.New("control: a different process uses the socket")
)

func unsafe(path, why string) error { return fmt.Errorf("%w: %s: %s", ErrUnsafe, path, why) }

// socket is a listener that only the user of this process can reach.
//
// The folder is the protection: nobody else can enter it. So nobody can connect
// in the time between the creation of the socket and its permissions, and
// nobody can put a link there. The package does not ask the kernel for the user
// of a client, because this check would add nothing.
type socket struct {
	*net.UnixListener
	folder *os.File
	once   sync.Once
	err    error
}

// listen creates the folder if it is missing. The parent must exist.
func listen(folder string) (*socket, error) {
	if !filepath.IsAbs(folder) || filepath.Clean(folder) != folder {
		return nil, unsafe(folder, "the path is not complete")
	}
	if err := parents(filepath.Dir(folder)); err != nil {
		return nil, err
	}
	if err := os.Mkdir(folder, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	f, err := os.OpenFile(folder, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return nil, unsafe(folder, "it is not a real folder")
	}
	if err != nil {
		return nil, err
	}
	s := &socket{folder: f}
	if err := s.open(folder); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *socket) open(folder string) error {
	info, err := s.folder.Stat()
	if err != nil {
		return err
	}
	if !mine(info) || info.Mode().Perm()&0o077 != 0 {
		return unsafe(folder, "a different user can enter it")
	}
	// The lock ends with the process. So a socket without a lock is from a
	// process that ended.
	err = syscall.Flock(int(s.folder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return ErrInUse
	}
	if err != nil {
		return err
	}
	path := filepath.Join(folder, socketFile)
	switch old, err := os.Lstat(path); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case old.Mode().Type() != fs.ModeSocket || !mine(old):
		return unsafe(path, "it is not a socket of this user")
	default:
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	if s.UnixListener, err = net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"}); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// parents checks that no other user can replace a folder in the path. In a
// folder like /tmp, a user can replace only own files.
func parents(path string) error {
	for ; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		owner := info.Sys().(*syscall.Stat_t).Uid
		switch {
		case !info.IsDir():
			return unsafe(path, "it is not a real folder")
		case owner != 0 && !mine(info):
			return unsafe(path, "it belongs to a different user")
		case info.Mode().Perm()&0o022 != 0 && info.Mode()&fs.ModeSticky == 0:
			return unsafe(path, "a different user can write to it")
		case path == filepath.Dir(path):
			return nil
		}
	}
}

func mine(info fs.FileInfo) bool {
	s, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(s.Uid) == os.Geteuid()
}

// Close deletes the socket, and then gives the lock back. In a different order,
// it could delete the socket of the next process.
func (s *socket) Close() error {
	s.once.Do(func() {
		if s.UnixListener != nil {
			s.err = s.UnixListener.Close()
		}
		// A child process can have a copy of the file for a moment, so closing it
		// is not enough.
		syscall.Flock(int(s.folder.Fd()), syscall.LOCK_UN)
		s.err = errors.Join(s.err, s.folder.Close())
	})
	return s.err
}
