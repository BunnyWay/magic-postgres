package tlsconfig

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func open(t testing.TB, path string) *Folder {
	t.Helper()
	f, err := OpenFolder(path, "", NoGroup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func selfSigned(t testing.TB) *Material {
	t.Helper()
	m, err := newSelfSigned(Names{}, now)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func mode(t testing.TB, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode()
}

func names(t testing.TB, folder string) (out []string) {
	t.Helper()
	all, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		out = append(out, e.Name())
	}
	return out
}

func TestFolderKeepsAPair(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tls")
	// Without a umask, only our own permissions protect the key.
	defer syscall.Umask(syscall.Umask(0))
	f := open(t, path)
	if _, err := f.load("a.pem", now); reason(err) != ReasonMissing {
		t.Errorf("empty folder: %v", err)
	}
	first, second := selfSigned(t), selfSigned(t)
	for _, m := range []*Material{first, second} {
		if err := f.save("a.pem", m); err != nil {
			t.Fatal(err)
		}
		if got, err := f.load("a.pem", now); err != nil || !got.equal(m) {
			t.Errorf("a different pair: %v", err)
		}
	}
	if got := mode(t, path); got != os.ModeDir|0o700 {
		t.Errorf("the folder has %v", got)
	}
	if got := mode(t, f.Path("a.pem")); got != 0o600 {
		t.Errorf("the file has %v", got)
	}
	if got := names(t, path); len(got) != 1 {
		t.Errorf("the folder has %v", got)
	}
}

// TestFolderForAGroup shows the permissions that Postgres accepts for a key of
// root: the group can read, and nobody else.
func TestFolderForAGroup(t *testing.T) {
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range groups {
		path := filepath.Join(t.TempDir(), "tls")
		f, err := OpenFolder(path, "", group)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.save("a.pem", selfSigned(t)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.load("a.pem", now); err != nil {
			t.Error(err)
		}
		if mode(t, path) != os.ModeDir|0o750 || mode(t, f.Path("a.pem")) != 0o640 {
			t.Errorf("the modes are %v and %v", mode(t, path), mode(t, f.Path("a.pem")))
		}
		for _, p := range []string{path, f.Path("a.pem")} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if got := int(info.Sys().(*syscall.Stat_t).Gid); got != group {
				t.Errorf("%s has the group %d, want %d", p, got, group)
			}
		}
		f.Close()
	}
}

// TestFolderOutsideBackups shows that a key cannot get into the database folder,
// also not through a link.
func TestFolderOutsideBackups(t *testing.T) {
	volume := t.TempDir()
	data := filepath.Join(volume, "19", "docker")
	if err := os.MkdirAll(filepath.Join(data, "pg_wal"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(volume, "link")
	if err := os.Symlink(data, link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ path, database string }{
		{data, data},
		{filepath.Join(data, "tls"), data},
		{filepath.Join(data, "pg_wal", "tls"), data},
		{filepath.Join(link, "tls"), data},
		{filepath.Join(data, "tls"), link},
		{filepath.Join(volume, "19"), data},
		{filepath.Join(volume, "19"), filepath.Join(volume, "19", "later", "docker")},
		{filepath.Join(volume, "tls"), "relative"},
	} {
		if f, err := OpenFolder(c.path, c.database, NoGroup); reason(err) != ReasonInBackup {
			t.Errorf("%s for %s: %v", c.path, c.database, err)
			f.Close()
		}
	}
	if got := names(t, data); len(got) != 1 {
		t.Errorf("the database folder has %v", got)
	}
	for _, database := range []string{data, link, data + "-later"} {
		f, err := OpenFolder(filepath.Join(volume, "tls"), database, NoGroup)
		if err != nil {
			t.Errorf("next to %s: %v", database, err)
		}
		f.Close()
	}
}

func TestFolderRefuses(t *testing.T) {
	for name, prepare := range map[string]func(path string) error{
		"link": func(path string) error {
			return errors.Join(os.Mkdir(path+"-real", 0o700), os.Symlink(path+"-real", path))
		},
		"file":              func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"all can read":      func(path string) error { return errors.Join(os.Mkdir(path, 0o700), os.Chmod(path, 0o755)) },
		"a group can write": func(path string) error { return errors.Join(os.Mkdir(path, 0o700), os.Chmod(path, 0o770)) },
	} {
		path := filepath.Join(t.TempDir(), "tls")
		if err := prepare(path); err != nil {
			t.Fatal(err)
		}
		if f, err := OpenFolder(path, "", NoGroup); reason(err) != ReasonFolder {
			t.Errorf("%s: %v", name, err)
			f.Close()
		}
	}
	if _, err := OpenFolder(filepath.Join(t.TempDir(), "no", "tls"), "", NoGroup); reason(err) != ReasonFolder {
		t.Errorf("no parent: %v", err)
	}
	if _, err := OpenFolder("tls", "", NoGroup); reason(err) != ReasonFolder {
		t.Errorf("relative: %v", err)
	}
}

func TestFileRefuses(t *testing.T) {
	m := selfSigned(t)
	for name, change := range map[string]func(path string) error{
		"all can read":     func(path string) error { return os.Chmod(path, 0o644) },
		"a group can read": func(path string) error { return os.Chmod(path, 0o640) },
		"damaged":          func(path string) error { return os.Truncate(path, 700) },
		"empty":            func(path string) error { return os.Truncate(path, 0) },
		"too large":        func(path string) error { return os.Truncate(path, 2<<20) },
		"link": func(path string) error {
			return errors.Join(os.Rename(path, path+"-real"), os.Symlink("a.pem-real", path))
		},
		"folder": func(path string) error { return errors.Join(os.Remove(path), os.Mkdir(path, 0o600)) },
		"pipe":   func(path string) error { return errors.Join(os.Remove(path), syscall.Mkfifo(path, 0o600)) },
	} {
		f := open(t, filepath.Join(t.TempDir(), "tls"))
		if err := f.save("a.pem", m); err != nil {
			t.Fatal(err)
		}
		if err := change(f.Path("a.pem")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.load("a.pem", now); reason(err) != ReasonFile {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestFailedSaveKeepsTheOldFile shows that a new file replaces the old one only
// when it is complete.
func TestFailedSaveKeepsTheOldFile(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can always write")
	}
	path := filepath.Join(t.TempDir(), "tls")
	f, m := open(t, path), selfSigned(t)
	if err := f.save("a.pem", m); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o500); err != nil {
		t.Fatal(err)
	}
	err := f.save("a.pem", selfSigned(t))
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if reason(err) != ReasonStorage {
		t.Errorf("the save says %v", err)
	}
	// A folder with this name stops the last step.
	if err := os.Mkdir(f.Path("b.pem"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.save("b.pem", m); reason(err) != ReasonStorage {
		t.Errorf("the save says %v", err)
	}
	if got, err := f.load("a.pem", now); err != nil || !got.equal(m) {
		t.Errorf("the old pair is gone: %v", err)
	}
	if got := strings.Join(names(t, path), " "); got != "a.pem b.pem" {
		t.Errorf("a failed save leaves a key: %s", got)
	}
}

// TestRestOfACrash shows that a file which nobody finished goes away. It can
// have a key.
func TestRestOfACrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tls")
	f := open(t, path)
	if err := f.save("a.pem", selfSigned(t)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{unfinished + "ABC", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(path, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	open(t, path)
	if got := strings.Join(names(t, path), " "); got != "a.pem notes.txt" {
		t.Errorf("the folder has %s", got)
	}
}

// TestReadersSeeOnePair reads during many replacements. A reader must never get
// the certificate of one pair with the key of another, or a part of a file.
func TestReadersSeeOnePair(t *testing.T) {
	f := open(t, filepath.Join(t.TempDir(), "tls"))
	pairs := []*Material{selfSigned(t), selfSigned(t)}
	if err := f.save("a.pem", pairs[0]); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				content, err := os.ReadFile(f.Path("a.pem"))
				if err != nil {
					t.Error(err)
					return
				}
				got, err := decode(content, now)
				if err != nil || !got.equal(pairs[0]) && !got.equal(pairs[1]) {
					t.Errorf("a reader sees a mixed pair: %v", err)
					return
				}
			}
		})
	}
	for i := range 100 {
		if err := f.save("a.pem", pairs[i%2]); err != nil {
			t.Error(err)
		}
	}
	close(done)
	readers.Wait()
}
