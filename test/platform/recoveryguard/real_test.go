package recoveryguard

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/retention"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const caFile = "/etc/s3-ca.pem"

// realPlatform gives each app of the fake a real container, and each zone a stand-in.
type realPlatform struct {
	*fake
	image      string
	store      *s3.Server
	volumes    map[string]string
	containers map[string][]*docker.Container
}

func newRealPlatform(t *testing.T, image string) *realPlatform {
	f := &realPlatform{fake: newFake(), image: image, volumes: map[string]string{}, containers: map[string][]*docker.Container{}}
	last := func(a *fakeApp) *docker.Container { return f.containers[a.id][len(f.containers[a.id])-1] }
	f.hook = func(call string) {
		if words := strings.Fields(call); strings.HasPrefix(call, "storage zones create") {
			var err error
			if f.store, err = s3.Start(words[3], fakeKey, "read-only-password"); err != nil {
				t.Error(err)
				return
			}
			t.Cleanup(f.store.Close)
			f.port = fmt.Sprintf(":%d", f.store.Port)
		}
	}
	f.started = func(a *fakeApp) {
		if f.volumes[a.id] == "" {
			f.volumes[a.id] = docker.Volume(t)
		}
		o := docker.Options{Image: image, Ports: []string{}, Env: maps.Clone(a.db.Env), Hosts: []string{f.place.S3Host()}, Files: map[string][]byte{caFile: f.store.CA},
			Volumes: map[string]string{f.volumes[a.id]: mount}}
		o.Env["SSL_CERT_FILE"], o.Env["BUNNYNET_MC_APPID"] = caFile, a.id
		if a.db.Command != nil {
			o.Entrypoint, o.Args = a.db.Command[0], a.db.Command[1:]
		}
		f.containers[a.id] = append(f.containers[a.id], docker.Start(t, o))
		// Like the platform, Docker starts a container again after its end. Docker refuses
		// the change at the moment when a container ends, so a second try is necessary.
		for try := 1; ; try++ {
			out, err := exec.Command("docker", "update", "--restart", "unless-stopped", last(a).ID).CombinedOutput()
			if err == nil {
				break
			}
			if try == 5 {
				t.Errorf("%s", out)
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	f.stopped = func(a *fakeApp) { last(a).Stop() }
	f.exec = func(a *fakeApp, script string) (string, int) {
		cmd := exec.Command("docker", "exec", "-t", last(a).ID, "bash", "-c", script)
		// Like on the platform, a restart can come while a script runs.
		f.mu.Unlock()
		out, _ := cmd.CombinedOutput()
		f.mu.Lock()
		if text := string(out); !strings.Contains(text, "@guard exit=0") {
			t.Logf("%s", text)
		}
		return string(out), cmd.ProcessState.ExitCode()
	}
	f.logs = func(a *fakeApp) (all string) {
		for _, c := range f.containers[a.id] {
			all += c.Logs()
		}
		return all
	}
	return f
}

func (f *realPlatform) driver() *Driver {
	d := driver(f.fake)
	d.Class, d.RemoveDocker = "local-image", nil
	d.Time.Poll, d.Time.Ready, d.Time.Gone = 500*time.Millisecond, 3*time.Minute, 20*time.Second
	return d
}

func realImage(t *testing.T) string {
	docker.Need(t)
	if image := os.Getenv("GUARD_TEST_IMAGE"); image != "" {
		return image
	}
	return docker.Build(t, "../../..")
}

// TestRealImage runs the same scripts in the unchanged image, with the S3 stand-in.
// Only the platform is a stand-in, so it is no evidence for bunny.net. GUARD_TEST_IMAGE
// is a local image. Without it, the test builds the project.
func TestRealImage(t *testing.T) {
	f := newRealPlatform(t, realImage(t))
	d := f.driver()
	s, err := d.Run(t.Context(), root(t), config())
	for _, step := range s.Passed {
		t.Logf("%5.1fs %s %v", step.Seconds, step.Name, step.Facts)
	}
	if err != nil || s.Result != "pass" {
		t.Fatalf("%s %v", s.Result, err)
	}
	clean(t, f.fake, d)
}

// TestRealRestore does all cases of "nativestart restore" with the unchanged image. All groups run
// at the same time, like on the platform.
func TestRealRestore(t *testing.T) {
	image := realImage(t)
	dir, c := root(t), config()
	c.Minutes = 15
	platforms, runs := map[string]*realPlatform{}, map[string]*Restore{}
	for _, group := range GroupNames {
		f := newRealPlatform(t, image)
		platforms[group], runs[group] = f, &Restore{Driver: f.driver(), Group: group, Files: 20}
		zone, slow := f.hook, false
		f.hook = func(call string) {
			switch zone(call); {
			case group != groupInterrupted:
			case strings.HasPrefix(call, "apps env set"):
				slow = true
				// A few change files must take as long as the many ones of a live run.
				f.store.SetFaults(s3.Fault{Delay: time.Second, Match: func(r *http.Request) bool {
					return r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/0000000100000000/")
				}})
			case slow && strings.HasPrefix(call, "apps undeploy"):
				// The stop needs a moment, and the restore still reads slowly then.
				slow = false
				time.AfterFunc(5*time.Second, func() { f.store.SetFaults() })
			}
		}
		runs[group].S3 = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			pool := x509.NewCertPool()
			pool.AppendCertsFromPEM(f.store.CA)
			local := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, DisableKeepAlives: true,
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					return new(net.Dialer).DialContext(ctx, network, fmt.Sprintf("127.0.0.1:%d", f.store.Port))
				}}
			return local.RoundTrip(r)
		})}
	}
	local := runs[groupDeletion]
	local.Connect = func(_ base.Place, zone, key string) (*retention.Zone, error) {
		store := platforms[groupDeletion].store
		return retention.Local(fmt.Sprintf("127.0.0.1:%d", store.Port), zone, key, s3.Region, store.CA)
	}
	local.Test = func(ctx context.Context, name string, env ...string) (string, error) {
		store, dir := platforms[groupDeletion].store, filepath.Join(local.source.dir, historyDir)
		if name == "TestMoments" {
			if err := os.WriteFile(filepath.Join(dir, "ca.pem"), store.CA, 0o600); err != nil {
				return "", err
			}
			env = append(env, fmt.Sprintf("RETENTION_LOCAL_PORT=%d", store.Port))
		}
		return retention.GoTest(ctx, "../../..", local.source.book.Run, "", nil, 1, 10*time.Minute, "./test/platform/retention", "^"+name+"$", append(env, "RETENTION_TEST_IMAGE="+image)...)
	}
	results, err := RunGroups(t.Context(), dir, c, GroupNames, func(group string) *Restore { return runs[group] })
	for _, s := range results {
		for _, step := range s.Passed {
			t.Logf("%s %5.1fs %s %v", s.Group, step.Seconds, step.Name, step.Facts)
		}
		t.Logf("%s %s %v", s.Group, s.Result, s.Times)
		clean(t, platforms[s.Group].fake, runs[s.Group].Driver)
	}
	if err != nil {
		t.Fatal(err)
	}
}
