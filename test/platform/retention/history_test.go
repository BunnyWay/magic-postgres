package retention

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// These two tests are parts of the group deletion of nativestart, which gives them their folder.

// localImage returns the ID of the image. It loads the image if this computer does not have it.
func localImage(t *testing.T) string {
	t.Helper()
	name := os.Getenv("RETENTION_TEST_IMAGE")
	id := func() (string, error) {
		out, err := exec.Command("docker", "image", "inspect", "-f", "{{.Id}}", name).Output()
		return strings.TrimSpace(string(out)), err
	}
	if found, err := id(); err == nil {
		return found
	}
	if err := exec.Command("docker", "pull", "-q", name).Run(); err != nil {
		t.Fatal("the image cannot be loaded")
	}
	found, err := id()
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// TestHistory makes the fixture of TestLive, and saves it together with the volume of its database.
func TestHistory(t *testing.T) {
	dir := os.Getenv("RETENTION_HISTORY_OUT")
	if dir == "" {
		t.Skip("nativestart starts it")
	}
	image, volume := localImage(t), docker.Volume(t)
	history := []int{-34, -30, -26, -18, -16, -14, -12, -10, -8, -6, -4, -2, 0}
	f, content := makeHistory(t, newAuthority(t), image, program(t), volume, history, 14, -18, "")
	if err := f.Check(time.Now()); err != nil {
		t.Fatal(err)
	}
	f.Moments = append(f.Moments, firstKept(t, f, 5, "-34 -30 -26 -18 -16 -14"))
	if err := f.Save(dir, content); err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(filepath.Join(dir, VolumeKey), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	pack := exec.Command("docker", "run", "--rm", "--label", "magic-postgres-test", "--label", docker.RunVariable+"="+os.Getenv(docker.RunVariable), "-v", volume+":/from:ro", "--entrypoint", "tar", image,
		"-cz", "--numeric-owner", "-C", "/from", "19")
	pack.Stdout = out
	if err := pack.Run(); err != nil {
		t.Fatal("the volume cannot be packed: ", err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestKilledHistory stops TestHistory while it has a container and a volume: with the end of the
// context, like Ctrl-C, and from a different process, like the cleanup after SIGKILL.
func TestKilledHistory(t *testing.T) {
	docker.Need(t)
	if os.Getenv("RETENTION_TEST_IMAGE") == "" {
		t.Setenv("RETENTION_TEST_IMAGE", docker.Build(t, "../../.."))
	}
	for name, stop := range map[string]func(id string, cancel func()) error{
		"signal":  func(_ string, cancel func()) error { cancel(); return nil },
		"cleanup": func(id string, _ func()) error { return docker.RemoveRun(id) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			id := "mpg-test-" + strings.ToLower(rand.Text()[:12])
			there := func(list ...string) bool {
				out, err := exec.Command("docker", append(list, "-q", "--filter", "label="+docker.RunVariable+"="+id)...).Output()
				if err != nil {
					t.Fatal(err)
				}
				return len(out) > 0
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := GoTest(ctx, "../../..", id, "", nil, 1, 5*time.Minute, "./test/platform/retention", "^TestHistory$", "RETENTION_HISTORY_OUT="+filepath.Join(t.TempDir(), "out"))
				done <- err
			}()
			for !there("ps") || !there("volume", "ls") {
				select {
				case err := <-done:
					t.Fatal("the test ended too early: ", err)
				case <-time.After(200 * time.Millisecond):
				}
			}
			if err := stop(id, cancel); err != nil {
				t.Error(err)
			}
			if err := <-done; err == nil {
				t.Error("the killed test passed")
			}
			if there("ps", "-a") || there("volume", "ls") {
				t.Error("a container or a volume is still there")
			}
			if left, _ := filepath.Glob(filepath.Join(os.TempDir(), id+"-*")); len(left) > 0 {
				t.Errorf("files are still there: %q", left)
			}
		})
	}
}

// TestMoments restores each moment of the fixture from the zone, and compares its rows.
func TestMoments(t *testing.T) {
	dir := os.Getenv("RETENTION_FIXTURE")
	if dir == "" {
		t.Skip("nativestart starts it")
	}
	f, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	zone, err := Bunny(base.Place(os.Getenv("BUNNY_S3_REGION")), os.Getenv("BUNNY_S3_ZONE"), os.Getenv("BUNNY_S3_KEY"))
	if port := os.Getenv("RETENTION_LOCAL_PORT"); port != "" {
		ca, bad := os.ReadFile(filepath.Join(dir, "ca.pem"))
		if bad != nil {
			t.Fatal(bad)
		}
		zone, err = Local("127.0.0.1:"+port, os.Getenv("BUNNY_S3_ZONE"), os.Getenv("BUNNY_S3_KEY"), s3.Region, ca)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Moments) != len(MomentNames) {
		t.Fatal(fmt.Sprintf("%d moments", len(f.Moments)))
	}
	a, image, s := newAuthority(t), localImage(t), selectedNow(t, f)
	for _, m := range f.Moments {
		t.Run(m.Name, func(t *testing.T) {
			t.Parallel()
			restore(t, a, image, f, s, zone, m)
		})
	}
}
