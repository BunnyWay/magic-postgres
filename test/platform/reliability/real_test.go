package reliability

import (
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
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
	if image := a.containers[name].Image; image == official18 || image == official19 || image == alpine {
		return image
	}
	return ""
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
	for _, track := range Tracks {
		t.Run(string(track), func(t *testing.T) {
			t.Parallel()
			const ca = "/etc/s3-ca.pem"
			// Docker never refuses a volume at otherFolder. This folder gives the same refusal, so
			// the text of the message is real, and only the folder is not.
			const refusedFolder = volumeRoot + "/data"
			f := newFake()
			d := driver(f)
			d.Class, d.Log = "local-image", func(s string) { t.Log(s) }
			d.Time.Poll, d.Time.Ready, d.Time.Gone = 500*time.Millisecond, 4*time.Minute, 20*time.Second
			d.pace = pace{minute: time.Minute, batch: 10 * time.Second, sample: 30 * time.Second, event: 5 * time.Minute, settle: time.Second}
			c := config(track)
			if track == Soak || track == Events {
				c.Minutes = 15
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
					f.port = fmt.Sprintf(":%d", store.Port)
				}
			}
			// beside starts a container in the network of the database, as in a pod.
			beside := func(a *fakeApp, name string) {
				args := []string{"run", "-d", "--network", "container:" + containers[database].ID}
				for k, v := range a.containers[name].Env {
					args = append(args, "-e", k+"="+v)
				}
				id := docker1(append(args, cmp.Or(official(a, name), image))...)
				t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", id).Run() })
				containers[name] = &docker.Container{ID: id}
			}
			f.started = func(a *fakeApp) {
				if a.volume == "" && (track == NoVolume || track == WrongFolder) {
					o := docker.Options{Image: image, Ports: []string{}, Env: a.containers[database].Env}
					if track == WrongFolder {
						o.Volumes = map[string]string{docker.Volume(t): refusedFolder}
					}
					bare = docker.Start(t, o)
					return
				}
				if hook, ok := a.containers[receiver]; ok {
					public = docker.NewPublicNetwork(t)
					containers[receiver] = docker.Start(t, docker.Options{Image: image, Env: hook.Env, Ports: []string{fmt.Sprint(hookPort)},
						Entrypoint: hook.Command[0], Args: hook.Command[1:]})
					f.host, trust = cdn(t, public, containers[receiver])
					return
				}
				if db := containers[database]; db != nil && track != Moves {
					db.Restart()
					return
				} else if db != nil { // A new image needs a new pod.
					for _, c := range containers {
						docker1("stop", "-t", "30", c.ID)
					}
				}
				o := docker.Options{Image: cmp.Or(official(a, database), image), Ports: []string{}, Env: a.containers[database].Env,
					Volumes: map[string]string{volume: volumeRoot}}
				if track == WrongFolder {
					o.Volumes[docker.Volume(t)] = otherFolder
				}
				if command := a.containers[database].Command; len(command) > 0 {
					o.Entrypoint, o.Args = command[0], command[1:]
				}
				if store != nil {
					o.Env["BUNNYNET_MC_APPID"] = a.id
					o.Env["SSL_CERT_FILE"], o.Hosts, o.Files = ca, []string{platform.Regions[0].Zone.S3Host()}, map[string][]byte{ca: append(slices.Clone(store.CA), trust...)}
				}
				containers[database] = docker.Start(t, o)
				if public != nil {
					public.Join(containers[database], 2)
				}
				// The platform starts a container that ended, but not a stopped app.
				docker1("update", "--restart", "unless-stopped", containers[database].ID)
				for _, name := range []string{client, old18, other19, alpine19} {
					if _, ok := a.containers[name]; ok {
						beside(a, name)
					}
				}
			}
			f.stopped = func(a *fakeApp) {
				if a.volume == "" && bare != nil {
					bare.Stop()
					return
				}
				for name := range a.containers {
					if name == database || name == receiver { // The others are in the network of the database.
						containers[name].Stop()
					}
				}
			}
			f.log = func(a *fakeApp) (list []object) {
				c := containers[database]
				if a.volume == "" {
					c = bare
				}
				for line := range strings.Lines(docker1("logs", "--timestamps", c.ID)) {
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
			if err != nil || s.Result != "pass" {
				t.Fatalf("%s %v", s.Result, err)
			}
			if track == Events { // The runs of the platform keep this log.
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
			for _, name := range []string{eventsFile, samplesFile, archiveFile, logFile} {
				if text, err := os.ReadFile(filepath.Join(d.dir, name)); err == nil {
					t.Logf("%s\n%s", name, text)
				}
			}
			clean(t, f, d)
		})
	}
}
