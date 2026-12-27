package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestCommand shows that a wrong request gives an error, and no answer.
func TestCommand(t *testing.T) {
	request, answer := filepath.Join(t.TempDir(), "request.json"), filepath.Join(t.TempDir(), "answer.json")
	if err := os.WriteFile(request, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(request, answer); err == nil || !strings.Contains(err.Error(), "known form") {
		t.Error(err)
	}
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(t.TempDir(), "large")
	if err := errors.Join(os.WriteFile(large, nil, 0o600), os.Truncate(large, 5<<20)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pipe, large} {
		if err := run(path, answer); err == nil || !strings.Contains(err.Error(), "not a file, or is too large") {
			t.Errorf("%s: %v", path, err)
		}
	}
	if _, err := os.Stat(answer); !os.IsNotExist(err) {
		t.Error("there is an answer")
	}
}
