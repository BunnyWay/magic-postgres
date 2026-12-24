package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// private returns a new folder that only this user can change.
func private(t *testing.T) string {
	t.Helper()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	return folder
}

func names(t *testing.T, folder string) (out []string) {
	t.Helper()
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestWriteConfig(t *testing.T) {
	folder := private(t)
	path := filepath.Join(folder, "backup.conf")
	// An older file with wrong rights must not keep them.
	if err := os.WriteFile(path, []byte("old"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := testConfig().Write(path, os.Getgid()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != 0o640 {
		t.Errorf("rights: %v", info.Mode())
	}
	content, _ := os.ReadFile(path)
	if options(t, string(content))["[global]repo1-s3-key-secret"] != testKey {
		t.Error("the file does not have the key")
	}
	if got := names(t, folder); len(got) != 1 {
		t.Errorf("files: %v", got)
	}
}

func TestWriteConfigRefusesDangerousPlaces(t *testing.T) {
	open, folder := private(t), private(t)
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(folder, "link")
	if err := os.Symlink(private(t), link); err != nil {
		t.Fatal(err)
	}
	c := testConfig()
	c.Data, c.Spool = filepath.Join(folder, "data"), filepath.Join(folder, "spool")
	for _, d := range []string{c.Data, c.Spool} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, path := range map[string]string{
		"others can write":  filepath.Join(open, "backup.conf"),
		"link":              filepath.Join(link, "backup.conf"),
		"in the database":   filepath.Join(c.Data, "backup.conf"),
		"in the spool":      filepath.Join(c.Spool, "backup.conf"),
		"relative":          "backup.conf",
		"folder is missing": filepath.Join(folder, "missing", "backup.conf"),
	} {
		err := c.Write(path, os.Getgid())
		if err == nil {
			t.Errorf("%s: accepted", name)
			os.Remove(path)
		} else if strings.Contains(err.Error(), testKey) {
			t.Errorf("%s: the error has the key", name)
		}
	}
	// A wrong configuration does not replace a correct file.
	path := filepath.Join(folder, "backup.conf")
	if err := c.Write(path, os.Getgid()); err != nil {
		t.Fatal(err)
	}
	c.SecretKey = ""
	if c.Write(path, os.Getgid()) == nil {
		t.Error("a wrong configuration was written")
	}
	if content, _ := os.ReadFile(path); !strings.Contains(string(content), testKey) {
		t.Error("the correct file is gone")
	}
}
