package docker

import (
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// layered writes a Dockerfile with a package layer that no earlier run made. The function returns
// the content of this layer, which is different in each build of it.
//
// No other build here starts from the Alpine image. While a different build uses a base image for
// the first time, BuildKit can build a layer on this base again, although it is in the cache.
func layered(t *testing.T) (folder string, layer func(image string) string) {
	Need(t)
	folder = t.TempDir()
	text := "FROM postgres:19-alpine\nRUN : apt-get " + rand.Text() + "; cat /proc/sys/kernel/random/uuid >/layer\n"
	if err := os.WriteFile(filepath.Join(folder, "Dockerfile"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return folder, func(image string) string {
		return must(t, nil, "run", "--rm", "--label", label, "--entrypoint", "cat", image, "/layer")
	}
}

// nextSecond waits, because Docker shows the time of a layer in full seconds.
func nextSecond() time.Time {
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
	return time.Now()
}

// TestOldPackageLayer proves that a build replaces a package layer from before the limit.
func TestOldPackageLayer(t *testing.T) {
	folder, layer := layered(t)
	limit := time.Now().Add(-LayerLimit)
	first := layer(buildSince(t, folder, limit))
	if layer(buildSince(t, folder, limit)) != first {
		t.Error("a layer below the limit is not from the cache")
	}
	second := layer(buildSince(t, folder, nextSecond()))
	if second == first {
		t.Error("the image has the old layer")
	}
	if layer(buildSince(t, folder, limit)) != second {
		t.Error("a later build does not have the new layer")
	}
}

// TestOneImage proves that all tests of one run get the same image, also if they start together,
// and if another run replaces the package layer.
func TestOneImage(t *testing.T) {
	folder, layer := layered(t)
	var images [2]string
	var both sync.WaitGroup
	for i := range images {
		both.Go(func() { images[i] = Build(t, folder) })
	}
	both.Wait()
	if images[0] == "" || images[0] != images[1] {
		t.Fatalf("two builds at the same time gave %q", images)
	}
	if layer(buildSince(t, folder, nextSecond())) == layer(images[0]) {
		t.Fatal("the layer is not replaced, so this test proves nothing")
	}
	if Build(t, folder) != images[0] {
		t.Error("the image changed during the run")
	}
}

// TestPackages writes the packages of the image for the workflow "Candidate", which compares them
// with its own: see docs/maintainers/publishing.md. Build gives this image to all tests of the run.
func TestPackages(t *testing.T) {
	Need(t)
	if runFolder() == "" {
		t.Fatal("this test needs \"go test\": without its folder, other tests can have a different image")
	}
	root := filepath.Join("..", "..")
	image := Build(t, root)

	output := func(name string, args ...string) string {
		cmd := exec.Command(name, args...)
		cmd.Dir = root
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return string(out)
	}
	list := output("bash", ".github/scripts/packages.sh", image)
	if !strings.Contains(list, "\npostgresql-19 ") {
		t.Fatalf("the list does not have PostgreSQL:\n%s", list)
	}
	if output("git", "status", "--porcelain", "--", "Dockerfile") != "" {
		t.Skip("the Dockerfile is not the one of the commit, so there is no list for the commit")
	}
	commit := strings.TrimSpace(output("git", "rev-parse", "HEAD"))
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(home, ".local", "state", "magic-postgres-suite")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, commit+".txt"), []byte("commit "+commit+"\n"+list), 0o644); err != nil {
		t.Fatal(err)
	}
}
