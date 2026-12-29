package backup

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestArchiveHistories has a database after restores. A new place needs each
// history file, and none of the old change files. The folder pg_wal can be a link
// to a folder next to the database.
func TestArchiveHistories(t *testing.T) {
	for name, c := range map[string]struct{ wal, link string }{
		"folder": {"docker/pg_wal", ""},
		"link":   {"wal", "../wal"},
	} {
		volume := t.TempDir()
		data, marks := filepath.Join(volume, "docker"), filepath.Join(volume, c.wal, "archive_status")
		if err := os.MkdirAll(data, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(marks, 0o700); err != nil {
			t.Fatal(err)
		}
		if c.link != "" {
			if err := os.Symlink(c.link, filepath.Join(data, "pg_wal")); err != nil {
				t.Fatal(err)
			}
		}
		put := func(path, content string) {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// Postgres can write to the volume, and the image runs as root. So a mark can
		// be a link to a file of the database.
		victim := filepath.Join(data, "PG_VERSION")
		put(victim, "19\n")
		for _, mark := range []string{"00000004.history.ready", "00000005.history.done"} {
			if err := os.Symlink(victim, filepath.Join(marks, mark)); err != nil {
				t.Fatal(err)
			}
		}
		for _, file := range []string{"../00000002.history", "../00000003.history", "../00000004.history", "../00000005.history",
			"../000000030000000000000008", "00000002.history.done", "000000030000000000000008.done"} {
			put(filepath.Join(marks, file), "")
		}
		want := []string{"00000002.history.ready", "00000003.history.ready", "000000030000000000000008.done", "00000004.history.ready", "00000005.history.ready"}
		slices.Sort(want)
		// The container can stop before Postgres uploads them.
		for range 2 {
			if err := archiveHistories(data); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			var got []string
			entries, _ := os.ReadDir(marks)
			for _, e := range entries {
				got = append(got, e.Name())
				if !e.Type().IsRegular() {
					t.Errorf("%s: %s is not a file", name, e.Name())
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s: the marks are %v, want %v", name, got, want)
			}
		}
		if content, _ := os.ReadFile(victim); string(content) != "19\n" {
			t.Errorf("%s: a file of the database has %q", name, content)
		}
	}
}

// TestArchiveHistoriesFolder has a volume without the folder of the marks. Postgres
// starts with it, so the image must too. It needs the folder only for a history.
func TestArchiveHistoriesFolder(t *testing.T) {
	data := t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "pg_wal"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := archiveHistories(data); err != nil {
		t.Error(err)
	}
	if left, _ := os.ReadDir(filepath.Join(data, "pg_wal")); len(left) > 0 {
		t.Errorf("without a history, the image made %v", left)
	}
	if err := os.WriteFile(filepath.Join(data, "pg_wal/00000002.history"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := archiveHistories(data); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(data, "pg_wal/archive_status/00000002.history.ready")); err != nil {
		t.Error(err)
	}
}

// TestArchiveHistoriesOwner refuses a folder of a different user.
func TestArchiveHistoriesOwner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the test needs a folder of a different user")
	}
	data := t.TempDir()
	wal := filepath.Join(data, "pg_wal")
	if err := os.Mkdir(wal, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wal, "00000002.history"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(wal, "archive_status")); err != nil {
		t.Fatal(err)
	}
	if err := archiveHistories(data); err == nil || !strings.Contains(err.Error(), "does not belong") {
		t.Errorf("the image follows a link to a folder of the system: %v", err)
	}
}
