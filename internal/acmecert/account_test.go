package acmecert

import (
	"bytes"
	"crypto"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

const someDirectory = "https://127.0.0.1:1/directory"

// newAccount returns an account on a volume with a database folder.
func newAccount(t testing.TB) (a *Account, folder string) {
	t.Helper()
	volume := t.TempDir()
	folder = filepath.Join(volume, "acme")
	a, err := OpenAccount(folder, filepath.Join(volume, "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a, folder
}

// onlyFile returns the one file in a folder.
func onlyFile(t testing.TB, folder string) string {
	t.Helper()
	all, err := os.ReadDir(folder)
	if err != nil || len(all) != 1 {
		t.Fatalf("got %v, %v", all, err)
	}
	return filepath.Join(folder, all[0].Name())
}

func same(a, b crypto.Signer) bool {
	return a.Public().(interface{ Equal(crypto.PublicKey) bool }).Equal(b.Public())
}

func TestAccountFolder(t *testing.T) {
	volume := t.TempDir()
	data := filepath.Join(volume, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(volume, "link")
	if err := os.Symlink(data, link); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		path, database string
		want           tlsconfig.Reason
	}{
		"in the database":           {filepath.Join(data, "acme"), data, tlsconfig.ReasonInBackup},
		"the database":              {data, data, tlsconfig.ReasonInBackup},
		"in the database by a link": {filepath.Join(link, "acme"), data, tlsconfig.ReasonInBackup},
		"unknown database":          {filepath.Join(volume, "acme"), "", tlsconfig.ReasonSetup},
		"relative":                  {"acme", data, tlsconfig.ReasonFolder},
	} {
		_, err := OpenAccount(c.path, c.database)
		if err == nil {
			t.Errorf("%s: no problem", name)
			continue
		}
		wants(t, err, c.want)
	}
	if all, _ := os.ReadDir(data); len(all) != 0 {
		t.Error("there is a file in the database folder")
	}
}

func TestAccountKey(t *testing.T) {
	a, folder := newAccount(t)
	first, err := a.key(someDirectory)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(onlyFile(t, folder))
	if err != nil || info.Mode() != 0o600 {
		t.Errorf("the mode is %v, %v", info.Mode(), err)
	}
	if again, err := a.key(someDirectory); err != nil || !same(first, again) {
		t.Errorf("the second key is different: %v", err)
	}
	if other, err := a.key(someDirectory + "2"); err != nil || same(first, other) {
		t.Errorf("two authorities have the same key: %v", err)
	}
	a.Close()
	b, err := OpenAccount(folder, filepath.Join(filepath.Dir(folder), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if again, err := b.key(someDirectory); err != nil || !same(first, again) {
		t.Errorf("the key after a restart is different: %v", err)
	}
}

// TestAccountUnsafe shows that a key that somebody else can know, or that is
// damaged, is not in use, and that nothing replaces it.
func TestAccountUnsafe(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, file string){
		"readable": func(t *testing.T, file string) { check(t, os.Chmod(file, 0o640)) },
		"damaged":  func(t *testing.T, file string) { check(t, os.WriteFile(file, []byte("SECRET"), 0o600)) },
		"empty":    func(t *testing.T, file string) { check(t, os.Truncate(file, 0)) },
		"large":    func(t *testing.T, file string) { check(t, os.Truncate(file, 1<<20)) },
		"more": func(t *testing.T, file string) {
			content, err := os.ReadFile(file)
			check(t, err)
			check(t, os.WriteFile(file, append(content, "SECRET"...), 0o600))
		},
		"link": func(t *testing.T, file string) {
			check(t, os.Rename(file, file+".real"))
			check(t, os.Symlink(filepath.Base(file)+".real", file))
		},
		"folder": func(t *testing.T, file string) {
			check(t, os.Remove(file))
			check(t, os.Mkdir(file, 0o700))
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, folder := newAccount(t)
			_, err := a.key(someDirectory)
			check(t, err)
			file := onlyFile(t, folder)
			spoil(t, file)
			before, _ := os.ReadFile(file)
			_, err = a.key(someDirectory)
			wants(t, err, ReasonAccount)
			if err != nil && strings.Contains(err.Error(), "SECRET") {
				t.Error("the content is in the problem")
			}
			if after, _ := os.ReadFile(file); !bytes.Equal(before, after) {
				t.Error("the file is different")
			}
		})
	}
}

func check(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
