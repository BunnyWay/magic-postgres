package control

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// place returns a path for the folder of the socket. The path is short, because
// the system limits it to about 100 characters.
func place(t *testing.T) string {
	t.Helper()
	parent, err := os.MkdirTemp("", "mp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(parent) })
	if parent, err = filepath.EvalSymlinks(parent); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(parent, "control")
}

func must(t *testing.T, errs ...error) {
	t.Helper()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyTheOwnerReachesTheSocket(t *testing.T) {
	folder := place(t)
	s, err := listen(folder)
	must(t, err)
	defer s.Close()
	for path, want := range map[string]os.FileMode{folder: os.ModeDir | 0o700, filepath.Join(folder, socketFile): os.ModeSocket | 0o600} {
		info, err := os.Lstat(path)
		must(t, err)
		if info.Mode() != want || !mine(info) {
			t.Errorf("%s has the mode %s", path, info.Mode())
		}
	}
}

func TestUnsafePlaces(t *testing.T) {
	for name, prepare := range map[string]func(folder, socket string) error{
		"the folder is a link": func(folder, _ string) error {
			return errors.Join(os.Mkdir(folder+"2", 0o700), os.Symlink(folder+"2", folder))
		},
		"the folder is a link to nothing": func(folder, _ string) error { return os.Symlink(folder+"2", folder) },
		"the folder is a file":            func(folder, _ string) error { return os.WriteFile(folder, nil, 0o600) },
		"others can enter": func(folder, _ string) error {
			return errors.Join(os.Mkdir(folder, 0o700), os.Chmod(folder, 0o711))
		},
		"a group can read": func(folder, _ string) error {
			return errors.Join(os.Mkdir(folder, 0o700), os.Chmod(folder, 0o740))
		},
		"others can write to the parent": func(folder, _ string) error { return os.Chmod(filepath.Dir(folder), 0o777) },
		"a group can write to the parent": func(folder, _ string) error {
			return os.Chmod(filepath.Dir(folder), 0o770)
		},
		"a file is in the place": func(folder, socket string) error {
			return errors.Join(os.Mkdir(folder, 0o700), os.WriteFile(socket, []byte("keep"), 0o600))
		},
		"a link is in the place": func(folder, socket string) error {
			return errors.Join(os.Mkdir(folder, 0o700), os.WriteFile(folder+"2", []byte("keep"), 0o600), os.Symlink(folder+"2", socket))
		},
		"a folder is in the place": func(_, socket string) error { return os.MkdirAll(socket, 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			folder := place(t)
			socket := filepath.Join(folder, socketFile)
			must(t, prepare(folder, socket))
			before, _ := os.Lstat(socket)
			s, err := listen(folder)
			if err == nil {
				s.Close()
			}
			if !errors.Is(err, ErrUnsafe) {
				t.Fatalf("the error is %v", err)
			}
			if after, _ := os.Lstat(socket); before != nil && !os.SameFile(before, after) {
				t.Error("the refusal changed the place")
			}
		})
	}
}

func TestLinkInTheParent(t *testing.T) {
	folder := place(t)
	real, link := filepath.Join(filepath.Dir(folder), "real"), filepath.Join(filepath.Dir(folder), "link")
	must(t, os.Mkdir(real, 0o700), os.Symlink(real, link))
	if s, err := listen(filepath.Join(link, "control")); !errors.Is(err, ErrUnsafe) {
		t.Errorf("%v, %v", s, err)
	}
	for _, path := range []string{"control", "/run/../run/control", ""} {
		if _, err := listen(path); !errors.Is(err, ErrUnsafe) {
			t.Errorf("%q: %v", path, err)
		}
	}
}

// After a crash, the socket stays, but nobody listens.
func TestSocketOfACrash(t *testing.T) {
	folder := place(t)
	must(t, os.Mkdir(folder, 0o700))
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(folder, socketFile)})
	must(t, err)
	old.SetUnlinkOnClose(false)
	must(t, old.Close())

	s, err := listen(folder)
	must(t, err)
	defer s.Close()
	c, err := net.Dial("unix", filepath.Join(folder, socketFile))
	must(t, err)
	c.Close()
}

func TestSecondListener(t *testing.T) {
	folder := place(t)
	first, err := listen(folder)
	must(t, err)
	if _, err := listen(folder); !errors.Is(err, ErrInUse) {
		t.Fatalf("the error is %v", err)
	}
	c, err := net.Dial("unix", filepath.Join(folder, socketFile))
	must(t, err)
	c.Close()

	must(t, first.Close(), first.Close())
	if _, err := os.Lstat(filepath.Join(folder, socketFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket stays: %v", err)
	}
	second, err := listen(folder)
	must(t, err)
	must(t, second.Close())
}

func TestPathTooLong(t *testing.T) {
	folder := place(t) + strings.Repeat("x", 120)
	if s, err := listen(folder); err == nil {
		s.Close()
		t.Error("the path fits")
	}
	// The lock must not stay.
	must(t, os.Rename(folder, place(t)))
}
