package reliability

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/files"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/gotest"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// cdn is the public side of the receiver: HTTPS with a valid certificate, and HTTP to the
// container. It returns its name and its certificate.
func cdn(t *testing.T, n *docker.Network, c *docker.Container) (host string, ca []byte) {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(n.Six(1), "0"))
	if err != nil {
		t.Fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP(n.Six(1))}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: listener, TLS: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		Config: &http.Server{Handler: &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
			address, _ := c.AddressOf(fmt.Sprint(hookPort))
			r.Out.URL.Scheme, r.Out.URL.Host = "http", address
		}}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return listener.Addr().String(), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// official is the official image of a container, or nothing.
func official(a *fakeApp, name string) string {
	if image := a.Containers[name].Image; image == official18 || image == official19 || image == alpine {
		return image
	}
	return ""
}

// endpoints gives a container the variables of the platform for an app with a public port.
func endpoints(a *fakeApp, name string) {
	if len(a.Endpoints) > 0 {
		env := a.Containers[name].Env
		env["BUNNYNET_MC_HOSTIP"], env["BUNNYNET_MC_PUBLIC_ENDPOINTS"] = "5.5.5.5", a.Endpoints[0]["host"].(string)
	}
}

// TestRealImageDatabase starts the command of the case WithDatabase two times on one volume. Docker
// only warns about each volume at otherFolder. TestVolumeElsewhere in internal/supervisor has the
// refusal, with recorded data of the platform.
func TestRealImageDatabase(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	docker.Need(t)
	t.Parallel()
	text, _, err := bareSettings(newLedger(config(WrongFolder+" database"), "0123abcd", "local-image"))
	var file struct {
		App struct {
			Containers map[string]struct {
				Command []string `json:"command"`
			} `json:"containers"`
		} `json:"app"`
	}
	if err := errors.Join(err, json.Unmarshal(text, &file)); err != nil {
		t.Fatal(err)
	}
	command := file.App.Containers[database].Command
	c := docker.Start(t, docker.Options{Image: docker.Build(t, "../../.."), Ports: []string{}, Volumes: map[string]string{docker.Volume(t): otherFolder},
		Env: map[string]string{"POSTGRES_PASSWORD": "simulated-password", "BACKUPS": "off"}, Entrypoint: command[0], Args: command[1:]})
	var first string
	for n := 1; n <= 2; n++ {
		for end := time.Now().Add(time.Minute); strings.Count(c.Logs(), " MP201: ") < n; time.Sleep(200 * time.Millisecond) {
			if time.Now().After(end) || c.Stopped() {
				t.Fatalf("start %d does not come:\n%s", n, c.Logs())
			}
		}
		if log := c.Logs(); strings.Count(log, hasDatabase) != n || strings.Count(log, "The folder "+otherFolder+" can be a volume.") != n {
			t.Errorf("start %d does not have the mark and the folder:\n%s", n, log)
		}
		id, err := c.ExecRoot("bash", "-c", "pg_controldata -D "+otherFolder+"/19/docker | grep -E 'system identifier|cluster state'")
		if err != nil || !strings.Contains(id, "shut down") || n == 2 && id != first {
			t.Errorf("start %d: the database on the volume is %q, and was %q: %v", n, id, first, err)
		}
		if first = id; n == 1 {
			c.Stop()
			c.Restart()
		}
	}
}

// TestRealImage runs the same tracks and scripts in the image of the project, with
// the local S3 stand-in. Only the platform is a stand-in. It is no evidence for
// bunny.net.
func TestRealImage(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	docker.Need(t)
	image := docker.Build(t, "../../..")
	for _, form := range forms {
		if config(form).Case == WithDatabase {
			continue // Docker gives no refusal for it. TestRealImageDatabase has its volume.
		}
		t.Run(string(form), func(t *testing.T) {
			t.Parallel()
			c := config(form)
			track := c.Track
			const ca = "/etc/s3-ca.pem"
			// Docker never refuses a volume at otherFolder. This folder gives the same refusal, so
			// the text of the message is real, and only the folder is not.
			const refusedFolder = volumeRoot + "/data"
			f := newFake()
			d := driver(f)
			d.Class, d.Log = "local-image", func(s string) { t.Log(s) }
			d.Time.Poll, d.Time.Ready, d.Time.Gone = 500*time.Millisecond, 4*time.Minute, 20*time.Second
			d.pace = pace{minute: time.Minute, batch: 10 * time.Second, sample: 30 * time.Second, event: 5 * time.Minute, settle: time.Second}
			if track == Soak || track == Events {
				c.Minutes = 15
			}
			d.Test = func(ctx context.Context, name string, env ...string) (string, error) {
				dir := filepath.Join(d.dir, historyDir)
				if name == "TestMoments" {
					if err := os.WriteFile(filepath.Join(dir, "ca.pem"), f.store.CA, 0o600); err != nil {
						return "", err
					}
					env = append(env, fmt.Sprintf("RETENTION_LOCAL_PORT=%d", f.store.Port))
				}
				out, err := gotest.Run(ctx, "../../..", d.Book.Run, "", nil, 1, 10*time.Minute, "./test/platform/retention", "^"+name+"$", append(env, "RETENTION_TEST_IMAGE="+image)...)
				if err != nil {
					t.Logf("%s\n%s", name, out)
				}
				return out, err
			}
			d.Connect = func(_ base.Place, zone, key string) (*files.Zone, error) {
				return files.Local(fmt.Sprintf("127.0.0.1:%d", f.store.Port), zone, key, s3.Region, f.store.CA)
			}

			var store *s3.Server
			var public *docker.Network
			var trust []byte
			var bare *docker.Container // the app without a volume for the database
			containers := map[string]*docker.Container{}
			volume := docker.Volume(t)
			if track == Events || track == Moves { // The volume of the platform has 1 GB.
				volume = docker.SmallVolume(t, image, 1024)
			}
			// docker1 returns only the standard output. If "run" must pull the image, Docker writes
			// about the pull to the standard error, and only the ID to the standard output.
			docker1 := func(args ...string) string {
				var stderr strings.Builder
				cmd := exec.Command("docker", args...)
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil {
					t.Errorf("docker %s: %v\n%s", args[0], err, stderr.String())
				}
				return strings.TrimSpace(string(out))
			}
			f.Hook = func(call string) {
				if words := strings.Fields(call); strings.HasPrefix(call, "storage zones create") {
					var err error
					if store, err = s3.Start(words[3], fakeKey, "read-only-password"); err != nil {
						t.Error(err)
						return
					}
					t.Cleanup(store.Close)
					f.store = store
					f.Port = fmt.Sprintf(":%d", store.Port)
				}
			}
			// beside starts a container in the network of the database, as in a pod.
			beside := func(a *fakeApp, name string) {
				endpoints(a, name)
				args := []string{"run", "-d", "--network", "container:" + containers[database].ID}
				for k, v := range a.Containers[name].Env {
					args = append(args, "-e", k+"="+v)
				}
				id := docker1(append(args, cmp.Or(official(a, name), image))...)
				t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", id).Run() })
				containers[name] = &docker.Container{ID: id}
			}
			f.started = func(a *fakeApp) {
				if a.bare() && (track == NoVolume || track == WrongFolder) {
					o := docker.Options{Image: image, Ports: []string{}, Env: a.Containers[database].Env}
					if c.Case == WithFiles {
						command := a.Containers[database].Command
						o.Volumes, o.Entrypoint, o.Args = map[string]string{docker.Volume(t): otherFolder}, command[0], command[1:]
					} else if track == WrongFolder {
						o.Volumes = map[string]string{docker.Volume(t): refusedFolder}
					}
					bare = docker.Start(t, o)
					return
				}
				if hook, ok := a.Containers[receiver]; ok {
					public = docker.NewPublicNetwork(t)
					containers[receiver] = docker.Start(t, docker.Options{Image: image, Env: hook.Env, Ports: []string{fmt.Sprint(hookPort)},
						Entrypoint: hook.Command[0], Args: hook.Command[1:]})
					f.host, trust = cdn(t, public, containers[receiver])
					return
				}
				endpoints(a, database)
				if db := containers[database]; db != nil && track != Moves {
					db.Restart()
					return
				} else if db != nil { // A new image needs a new pod.
					for _, c := range containers {
						docker1("stop", "-t", "30", c.ID)
					}
				}
				o := docker.Options{Image: cmp.Or(official(a, database), image), Ports: []string{}, Env: a.Containers[database].Env,
					Volumes: map[string]string{volume: volumeRoot}}
				if track == WrongFolder {
					o.Volumes[docker.Volume(t)] = otherFolder
				}
				if command := a.Containers[database].Command; len(command) > 0 {
					o.Entrypoint, o.Args = command[0], command[1:]
				}
				if store != nil {
					o.Env["BUNNYNET_MC_APPID"] = a.ID
					o.Env["SSL_CERT_FILE"], o.Hosts, o.Files = ca, []string{platform.Regions[0].Zone.S3Host()}, map[string][]byte{ca: append(slices.Clone(store.CA), trust...)}
				}
				containers[database] = docker.Start(t, o)
				if public != nil {
					public.Join(containers[database], 2)
				}
				// The platform starts a container that ended, but not a stopped app.
				docker1("update", "--restart", "unless-stopped", containers[database].ID)
				for _, name := range []string{client, old18, other19, alpine19} {
					if _, ok := a.Containers[name]; ok {
						beside(a, name)
					}
				}
			}
			f.stopped = func(a *fakeApp) {
				if a.bare() && bare != nil {
					bare.Stop()
					return
				}
				for name := range a.Containers {
					if name == database || name == receiver { // The others are in the network of the database.
						containers[name].Stop()
					}
				}
			}
			f.log = func(a *fakeApp) (list []object) {
				c := containers[database]
				if a.bare() {
					c = bare
				}
				// The image writes its messages to the standard error.
				text, err := exec.Command("docker", "logs", "--timestamps", c.ID).CombinedOutput()
				if err != nil {
					t.Errorf("docker logs: %v", err)
				}
				for line := range strings.Lines(string(text)) {
					at, text, _ := strings.Cut(line, " ")
					text = strings.Replace(text, "is at "+refusedFolder+".", "is at "+otherFolder+".", 1)
					if moment, err := time.Parse(time.RFC3339, at); err == nil {
						list = append(list, object{"time": moment, "stream": "stdout", "log": text})
					}
				}
				return list
			}
			f.exec = func(_ *fakeApp, container, script string) (string, int) {
				cmd := exec.Command("docker", "exec", "-t", containers[container].ID, "bash", "-c", script)
				out, _ := cmd.CombinedOutput()
				return string(out), cmd.ProcessState.ExitCode()
			}

			s, err := d.Run(t.Context(), root(t), c)
			// Show the lines that the judge reads before a failure removes the evidence.
			for _, name := range []string{eventsFile, samplesFile, archiveFile, logFile} {
				if text, err := os.ReadFile(filepath.Join(d.dir, name)); err == nil {
					t.Logf("%s\n%s", name, text)
				}
			}
			if err != nil || s.Result != "pass" {
				t.Fatalf("%s %v", s.Result, err)
			}
			if track == Events && !c.deletes() { // The runs of the platform keep this log.
				log := containers[database].Logs()
				if !strings.Contains(log, "MP601") || !strings.Contains(log, "MP416") || strings.Contains(log, "RESTORE_APPROVAL=") || strings.Contains(log, "postgres://") {
					t.Error("the log of the container has no messages, or it has an approval or a connection text")
				}
			}
			for _, step := range s.Passed {
				if n, ok := step.Facts["last_s3_bytes"]; ok != (step.Facts["samples"] != "") || n == "0" {
					t.Errorf("the size of S3 is %q", n)
				}
				t.Logf("%5.1fs %s %v", step.Seconds, step.Name, step.Facts)
			}
			clean(t, f, d)
		})
	}
}
