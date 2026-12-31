package replica

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// TestRealImage uses the same scripts, settings and client as the live tool.
// A local network replaces Anycast. Each change starts a new container on the same volume.
// Without its endpoint, the primary leaves this network, and keeps its way to S3.
func TestRealImage(t *testing.T) {
	docker.Need(t)
	image := docker.Build(t, "../../..")
	t.Log("local image", image)
	for _, name := range []string{"setup", "address", "faults"} {
		t.Run(name, func(t *testing.T) {
			n := docker.NewNetwork(t)
			c := standin.New()
			var store *s3.Server
			volumes := map[string]string{}
			pods := map[string]*docker.Container{}
			hosts := map[string]string{}
			logs := map[string]string{}
			c.Hook = func(call string) {
				if strings.HasPrefix(call, "storage zones create ") {
					var err error
					store, err = s3.Start(strings.Fields(call)[3], standin.Key, "")
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(store.Close)
					c.Port = fmt.Sprintf(":%d", store.Port)
				}
				if words := strings.Fields(call); strings.HasPrefix(call, "apps endpoints remove ") {
					n.Leave(pods[words[slices.Index(words, "--id")+1]])
				}
			}
			c.Ended = func(a *standin.App) {
				pods[a.ID].Stop()
				logs[a.ID] += pods[a.ID].Logs() + "\n"
			}
			c.Deployed = func(_ string, a, before *standin.App) {
				endpoint(a)
				at := number(a) + 1 // The primary has the number 2.
				if before != nil && len(before.Endpoints) == 0 {
					n.Join(pods[a.ID], at)
					return
				}
				if before == nil {
					volumes[a.ID] = docker.Volume(t)
					if a.Containers["db"].Env["REPLICA_OF"] == "" { // The size decides the WAL limit.
						volumes[a.ID] = docker.SmallVolume(t, image, 1024)
					}
				}
				env := maps.Clone(a.Containers["db"].Env)
				host := strings.TrimSuffix(a.Endpoints[0]["host"].(string), ":5432")
				env["BUNNYNET_MC_APPID"] = a.ID
				env["BUNNYNET_MC_PUBLIC_ENDPOINTS"] = "1.1.1.1:5432"
				env["BUNNYNET_MC_HOSTIP"] = "5.5.5.5"
				if env["REPLICA_OF"] != "" {
					env["REPLICA_OF"] = n.Four(2)
				}
				env["SSL_CERT_FILE"] = "/etc/zone.pem"
				pod := docker.Start(t, docker.Options{Image: image, Env: env, Volumes: map[string]string{volumes[a.ID]: "/var/lib/postgresql"}, Hosts: []string{c.Place.S3Host()}, Files: map[string][]byte{"/etc/zone.pem": store.CA}})
				pods[a.ID] = pod
				ip, err := pod.ExecRoot("hostname", "-i")
				if err != nil {
					t.Fatal(err)
				}
				hosts[host] = strings.Fields(ip)[0]
				n.Join(pod, at)
			}
			c.Console = func(a *standin.App, container, script string) (string, int) {
				if strings.Contains(script, "IDENTIFY_SYSTEM") {
					script = strings.Replace(script, a.Containers["db"].Env["REPLICA_OF"], n.Four(2), 1)
				}
				out, err := pods[a.ID].ExecRoot("bash", "-c", script)
				if err != nil {
					return "", 1
				}
				return out + "\n", 0
			}
			c.Logs = func(a *standin.App, path string) (string, int) {
				// The platform returns only the lines with the word.
				word, _, _ := strings.Cut(path[strings.Index(path, "search=")+len("search="):], "&")
				all := strings.Split(logs[a.ID]+pods[a.ID].Logs(), "\n")
				return standin.Text(standin.Object{"items": slices.DeleteFunc(all, func(s string) bool { return !strings.Contains(s, word) })})
			}
			d := driver{cli: c, class: "local", timing: base.Normal, elapsed: time.Since, log: func(s string) { t.Log(s) }}
			d.client = func(ctx context.Context, dsn, secret, query, cert string) base.Reply {
				host := strings.TrimPrefix(strings.Fields(dsn)[0], "host=")
				return psql(ctx, strings.Replace(dsn, host, hosts[host], 1), secret, query, cert)
			}
			d.timing.Poll, d.timing.Ready, d.timing.Gone = 500*time.Millisecond, 2*time.Minute, 10*time.Second
			checkRun(t, d, c, name)
		})
	}
}
