package replica

import (
	"context"
	"fmt"
	"maps"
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
func TestRealImage(t *testing.T) {
	docker.Need(t)
	image := docker.Build(t, "../../..")
	t.Log("local image", image)
	for _, name := range []string{"setup", "address"} {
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
			}
			c.Ended = func(a *standin.App) {
				pods[a.ID].Stop()
				logs[a.ID] += pods[a.ID].Logs() + "\n"
			}
			c.Deployed = func(_ string, a, before *standin.App) {
				endpoint(a)
				if before == nil {
					volumes[a.ID] = docker.Volume(t)
				}
				env := maps.Clone(a.Containers["db"].Env)
				host := strings.TrimSuffix(a.Endpoints[0]["host"].(string), ":5432")
				env["BUNNYNET_MC_APPID"] = a.ID
				env["BUNNYNET_MC_PUBLIC_ENDPOINTS"] = "1.1.1.1:5432"
				env["BUNNYNET_MC_HOSTIP"] = "5.5.5.5"
				at := 2
				if env["REPLICA_OF"] != "" {
					at = 3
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
				return standin.Text(standin.Object{"items": strings.Split(logs[a.ID]+pods[a.ID].Logs(), "\n")})
			}
			d := driver{cli: c, class: "local", timing: base.Normal, elapsed: time.Since, log: func(s string) { t.Log(s) }}
			d.client = func(ctx context.Context, dsn, secret, query string) base.Reply {
				host := strings.TrimPrefix(strings.Fields(dsn)[0], "host=")
				return psql(ctx, strings.Replace(dsn, host, hosts[host], 1), secret, query)
			}
			d.timing.Poll, d.timing.Ready, d.timing.Gone = 500*time.Millisecond, 2*time.Minute, 10*time.Second
			checkRun(t, d, c, name)
		})
	}
}
