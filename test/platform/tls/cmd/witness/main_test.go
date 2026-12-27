package main

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

// TestCommand shows that a wrong request gives an error, and no answer.
func TestCommand(t *testing.T) {
	request, answer := filepath.Join(t.TempDir(), "request.json"), filepath.Join(t.TempDir(), "answer.json")
	if err := os.WriteFile(request, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(request, answer, ""); err == nil || !strings.Contains(err.Error(), "known form") {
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
		if err := run(path, answer, ""); err == nil || !strings.Contains(err.Error(), "not a file, or is too large") {
			t.Errorf("%s: %v", path, err)
		}
	}
	if _, err := os.Stat(answer); !os.IsNotExist(err) {
		t.Error("there is an answer")
	}
}

// TestKey shows that the program opens a sealed password only with the flag -key.
func TestKey(t *testing.T) {
	dir := t.TempDir()
	key, request, answer := filepath.Join(dir, "key"), filepath.Join(dir, "request.json"), filepath.Join(dir, "answer.json")
	if err := run("", "", key); err != nil {
		t.Fatal(err)
	}
	public, err := witness.Key(key)
	if err != nil {
		t.Fatal(err)
	}
	var r witness.Request // It has no address, so the program stops after the password.
	if err := r.Seal(public, "simulated"); err != nil {
		t.Fatal(err)
	}
	text, err := json.Marshal(r)
	if err := errors.Join(err, os.WriteFile(request, text, 0o600)); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"": "key of this computer", key: "known form"} {
		if err := run(request, answer, path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("-key %q: %v", path, err)
		}
	}
}
