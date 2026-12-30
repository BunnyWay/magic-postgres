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

// These tests are parts of the group deletion of nativestart, and of the cases of the deletion in the tool
// reliability. The tool gives them their folder.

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

// history34 has the days of the backups that the image on the platform deletes from. With 14 days, the
// full backup of the day -18 is the oldest one that stays.
var history34 = []int{-34, -30, -26, -18, -16, -14, -12, -10, -8, -6, -4, -2, 0}

// TestHistory makes the fixture of TestLive, and saves it together with the volume of its database.
func TestHistory(t *testing.T) {
	r, content := past(t)
	r.save(content)
}

// TestRestoredHistory is TestHistory with a lost volume directly before the oldest backup that stays. The
// normal program of the image restores it with an approval. So all backups that stay have a new timeline.
func TestRestoredHistory(t *testing.T) {
	r, content := past(t, -18)
	for i, b := range r.fixture.Backups {
		if want := map[bool]string{true: "00000002", false: "00000001"}[i >= 3]; b.First[:8] != want {
			t.Fatalf("the backup %s has the timeline %s, want %s", b.Label, b.First[:8], want)
		}
	}
	r.save(content)
}

// TestInterruptedHistory is TestHistory after the death of the normal program of the image in the middle of
// its deletion. The fixture has only the files that are left, and the volume is the one after the death.
func TestInterruptedHistory(t *testing.T) {
	r, content := past(t)
	r.upload(content)
	r.interrupt()
	content = r.content()
	r.fixture.Objects = nil
	for key, now := range content {
		r.fixture.Objects = append(r.fixture.Objects, object(key, now))
	}
	r.save(content)
}

// past makes the history for one of the tests above. lost is like in makeHistory.
func past(t *testing.T, lost ...int) (rehearsal, map[string][]byte) {
	t.Helper()
	if os.Getenv("RETENTION_HISTORY_OUT") == "" {
		t.Skip("a live tool starts it")
	}
	a, image, inside, volume := newAuthority(t), localImage(t), program(t), docker.Volume(t)
	f, content := makeHistory(t, a, image, inside, volume, history34, 14, -18, "", lost...)
	s := selectedNow(t, f)
	return rehearsal{t, a, image, inside, f, s, nil, nil, volume}, content
}

// save checks the fixture, and writes it with the volume into the folder of the live tool.
func (r *rehearsal) save(content map[string][]byte) {
	t, f, dir := r.t, r.fixture, os.Getenv("RETENTION_HISTORY_OUT")
	t.Helper()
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
	pack := exec.Command("docker", "run", "--rm", "--label", "magic-postgres-test", "--label", docker.RunVariable+"="+os.Getenv(docker.RunVariable), "-v", r.volume+":/from:ro", "--entrypoint", "tar", r.image,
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
		t.Skip("a live tool starts it")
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
