package docker

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// LayerLimit is the highest age of the layer with the Debian packages. A candidate gets the
// newest packages, so an older layer here tests different ones.
const LayerLimit = 24 * time.Hour

// Build builds an image from a folder and returns its ID. All packages of one "go test" get the same
// image, also if another build replaces the layers during the run. So the package list of the
// full suite is right for each of its tests.
func Build(t *testing.T, folder string) string {
	t.Helper()
	path, err := filepath.Abs(folder)
	if err != nil {
		t.Fatal(err)
	}
	oldest := time.Now().Add(-LayerLimit)
	shared := runFolder()
	if shared == "" {
		return buildSince(t, folder, oldest)
	}
	// The first process builds, and the others wait for its result.
	file, err := os.OpenFile(filepath.Join(shared, fmt.Sprintf("%s-%x", label, sha256.Sum256([]byte(path)))), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	known, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	if len(known) > 0 {
		return string(known)
	}
	image := buildSince(t, folder, oldest)
	if _, err := file.WriteString(image); err != nil {
		t.Fatal(err)
	}
	return image
}

// runFolder returns the folder that all test processes of one "go test" share. The go command
// removes it at the end. A test program that runs alone has no such folder.
func runFolder() string {
	program, err := os.Executable()
	folder := filepath.Dir(filepath.Dir(program))
	if err != nil || !strings.HasPrefix(filepath.Base(folder), "go-build") {
		return ""
	}
	return folder
}

// buildSince builds an image from a folder. If its package layer is from before oldest, it builds
// again with the newest base image and packages. Later builds then get the new layer from the cache.
func buildSince(t *testing.T, folder string, oldest time.Time) string {
	t.Helper()
	oldest = oldest.Truncate(time.Second) // Docker shows full seconds.
	start := time.Now().Truncate(time.Second)
	args := []string{"build", "-q", "--label", label, folder}
	image := must(t, nil, args...)
	made, found := packageLayer(t, image)
	if !found || !made.Before(oldest) && made.Before(start) {
		return image
	}
	// The layer is old, or it is new, but possibly on an old base image.
	pullBase(t, folder)
	if made.Before(oldest) {
		args = append(args, "--no-cache")
	}
	image = must(t, nil, args...)
	if made, _ = packageLayer(t, image); made.Before(oldest) {
		t.Fatalf("the package layer of %s is still old after a new build", folder)
	}
	return image
}

// packageLayer returns the time of the newest layer that installs packages, if there is one.
func packageLayer(t *testing.T, image string) (made time.Time, found bool) {
	t.Helper()
	// The newest layer is first. The base image can have such layers too, below ours.
	for line := range strings.Lines(must(t, nil, "history", "--no-trunc", "--format", "{{.CreatedAt}} {{.CreatedBy}}", image)) {
		created, command, _ := strings.Cut(line, " ")
		if !strings.Contains(command, "apt-get") {
			continue
		}
		made, err := time.Parse(time.RFC3339, created)
		if err != nil {
			t.Fatal(err)
		}
		return made, true
	}
	return time.Time{}, false
}

// pullBase gets the newest base image of the last stage. A build alone prefers the local one.
func pullBase(t *testing.T, folder string) {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(folder, "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	var base string
	for line := range strings.Lines(string(text)) {
		if words := strings.Fields(line); len(words) > 1 && words[0] == "FROM" {
			base = words[1]
		}
	}
	must(t, nil, "pull", "-q", base)
}
