package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadQueue(t *testing.T) {
	folder := t.TempDir()
	state := filepath.Join(folder, "archive_status")
	if _, err := ReadQueue(folder, mb); err == nil {
		t.Error("a missing folder looks like an empty queue")
	}
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if q, err := ReadQueue(folder, mb); err != nil || q != (Queue{}) {
		t.Errorf("empty: %+v, %v", q, err)
	}
	for name, age := range map[string]time.Duration{
		"000000010000000000000005.done":                  time.Hour,
		"000000010000000000000006.ready":                 2 * time.Minute,
		"000000010000000000000007.ready":                 time.Minute,
		"00000002.history.ready":                         3 * time.Minute,
		"000000010000000000000004.00000028.backup.ready": time.Second,
	} {
		path := filepath.Join(state, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	q, err := ReadQueue(folder, mb)
	if err != nil || q.Files != 4 || q.Bytes != 2*mb || q.First != at(1, 6) || q.Last != at(1, 7) || !q.Oldest.Equal(now.Add(-3*time.Minute)) {
		t.Errorf("%+v, %v", q, err)
	}
	if _, err := ReadQueue(folder, 0); err == nil {
		t.Error("a wrong file size is accepted")
	}
}
