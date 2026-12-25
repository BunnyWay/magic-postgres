package reliability

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// TestRealImage runs the same tracks and scripts in the image of the project, with
// the local S3 stand-in. Only the platform is a stand-in. It is no evidence for
// bunny.net.
func TestRealImage(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	docker.Need(t)
	image := docker.Build(t, "../../..")
	for _, track := range Tracks {
		t.Run(string(track), func(t *testing.T) {
			t.Parallel()
			const ca = "/etc/s3-ca.pem"
			f := newFake()
			d := driver(f)
			d.Class, d.Log = "local-image", func(s string) { t.Log(s) }
			d.Time.Poll, d.Time.Ready, d.Time.Gone = 500*time.Millisecond, 4*time.Minute, 20*time.Second

			var store *s3.Server
			containers := map[string]*docker.Container{}
			docker1 := func(args ...string) string {
				out, err := exec.Command("docker", args...).CombinedOutput()
				if err != nil {
					t.Errorf("docker %s: %v", args[0], err)
				}
				return strings.TrimSpace(string(out))
			}
			f.hook = func(call string) {
				if words := strings.Fields(call); strings.HasPrefix(call, "storage zones create") {
					var err error
					if store, err = s3.Start(words[3], fakeKey, "read-only-password"); err != nil {
						t.Error(err)
						return
					}
					t.Cleanup(store.Close)
					f.endpoint = fmt.Sprintf("%s:%d", s3Host, store.Port)
				}
			}
			f.started = func(a *fakeApp) {
				if db := containers[database]; db != nil {
					db.Restart()
					return
				}
				o := docker.Options{Image: image, Ports: []string{}, Env: a.containers[database].Env,
					Volumes: map[string]string{docker.Volume(t): "/var/lib/postgresql"}}
				if store != nil {
					o.Env["SSL_CERT_FILE"], o.Hosts, o.Files = ca, []string{s3Host}, map[string][]byte{ca: store.CA}
				}
				containers[database] = docker.Start(t, o)
				// The platform starts a container that ended, but not a stopped app.
				docker1("update", "--restart", "unless-stopped", containers[database].ID)
				if side, ok := a.containers[client]; ok {
					args := []string{"run", "-d", "--network", "container:" + containers[database].ID}
					for k, v := range side.Env {
						args = append(args, "-e", k+"="+v)
					}
					id := docker1(append(args, image)...)
					t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", id).Run() })
					containers[client] = &docker.Container{ID: id}
				}
			}
			f.stopped = func(*fakeApp) { containers[database].Stop() }
			f.exec = func(_ *fakeApp, container, script string) (string, int) {
				cmd := exec.Command("docker", "exec", "-t", containers[container].ID, "bash", "-c", script)
				out, _ := cmd.CombinedOutput()
				return string(out), cmd.ProcessState.ExitCode()
			}

			s, err := d.Run(t.Context(), root(t), config(track))
			if err != nil || s.Result != "pass" {
				t.Fatalf("%s %v", s.Result, err)
			}
			for _, step := range s.Passed {
				t.Logf("%5.1fs %s %v", step.Seconds, step.Name, step.Facts)
			}
			clean(t, f, d)
		})
	}
}
