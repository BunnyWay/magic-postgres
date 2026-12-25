package recoveryguard

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// TestRealImage runs the same scripts in the unchanged image, with the S3 stand-in.
// Only the platform is a stand-in, so it is no evidence for bunny.net. GUARD_TEST_IMAGE
// is a local image. Without it, the test builds the project.
func TestRealImage(t *testing.T) {
	docker.Need(t)
	image := os.Getenv("GUARD_TEST_IMAGE")
	if image == "" {
		image = docker.Build(t, "../../..")
	}
	const ca = "/etc/s3-ca.pem"
	f := newFake()
	d := driver(f)
	d.Class = "local-image"
	d.Time.Poll, d.Time.Ready, d.Time.Gone = 500*time.Millisecond, 2*time.Minute, 20*time.Second

	var store *s3.Server
	containers := map[string]*docker.Container{}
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
		o := docker.Options{Image: image, Ports: []string{}, Env: a.db.Env, Hosts: []string{s3Host}, Files: map[string][]byte{ca: store.CA},
			Volumes: map[string]string{docker.Volume(t): mount}}
		o.Env["SSL_CERT_FILE"], o.Env["BUNNYNET_MC_APPID"] = ca, a.id
		if a.db.Command != nil {
			o.Entrypoint, o.Args = a.db.Command[0], a.db.Command[1:]
		}
		containers[a.id] = docker.Start(t, o)
	}
	f.stopped = func(a *fakeApp) { containers[a.id].Stop() }
	f.exec = func(a *fakeApp, script string) (string, int) {
		cmd := exec.Command("docker", "exec", "-t", containers[a.id].ID, "bash", "-c", script)
		out, _ := cmd.CombinedOutput()
		if text := string(out); !strings.Contains(text, "@guard exit=0") {
			t.Logf("%s", text)
		}
		return string(out), cmd.ProcessState.ExitCode()
	}

	s, err := d.Run(t.Context(), root(t), config())
	for _, step := range s.Passed {
		t.Logf("%5.1fs %s %v", step.Seconds, step.Name, step.Facts)
	}
	if err != nil || s.Result != "pass" {
		t.Fatalf("%s %v", s.Result, err)
	}
	clean(t, f, d)
}
