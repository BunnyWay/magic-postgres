package tls

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

// localApp gives all containers of one app the same network address.
type localApp struct {
	id, name, region, container, image, registry, address, volume string
	ports                                                         []int
	args                                                          []string
	env                                                           map[string]string
	pod                                                           int
	web                                                           standin.Container
	previous                                                      string
}

// local is the platform with real containers. Their network has no way to the internet, and
// its addresses look public, but nobody on the internet announces them.
type local struct {
	*testing.T
	mu            sync.Mutex
	image, subnet string
	apps          []*localApp
	// first closes the authority for the first request. renewal closes it after the first
	// certificate, and never opens it again.
	first, renewal bool
}

func (l *local) docker(args ...string) (string, int) { return l.with(nil, args...) }

// with gives secrets to docker in its environment, because everybody can see the arguments.
func (l *local) with(env []string, args ...string) (string, int) {
	cmd := exec.Command("docker", args...)
	cmd.Env = append(os.Environ(), env...)
	out, _ := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), cmd.ProcessState.ExitCode()
}

func (l *local) must(args ...string) {
	if out, code := l.docker(args...); code != 0 {
		l.Errorf("docker %s: %s", args[0], out)
	}
}

func (a *localApp) podName() string { return fmt.Sprintf("%s-%d", a.name, a.pod) }

// run replaces the containers and keeps the volume and address.
func (l *local) run(a *localApp) {
	if a.pod > 0 {
		if a.web.Image != "" {
			l.must("rm", "-f", "-v", a.name+"-web")
			log, _ := l.docker("logs", a.podName())
			a.previous += log + "\n"
		}
		l.must("stop", "-t", "30", a.podName())
		l.must("rm", a.podName())
	}
	a.pod++
	a.env["BUNNYNET_MC_HOSTIP"] = "5.5.5.5"
	image, args := l.image, []string{"create", "--name", a.podName(), "--network", l.subnet, "--ip", a.address}
	var public []string
	for _, p := range a.ports {
		public = append(public, fmt.Sprintf("%s:%d", a.address, p))
	}
	if a.env["BUNNYNET_MC_PUBLIC_ENDPOINTS"] = strings.Join(public, ","); a.container == issuer {
		image = a.image
	} else {
		args = append(args, "-v", a.volume+":/var/lib/postgresql")
	}
	var env []string
	for k, v := range a.env {
		args, env = append(args, "-e", k), append(env, k+"="+v)
	}
	if out, code := l.with(env, append(append(args, image), a.args...)...); code != 0 {
		l.Errorf("docker create: %s", out)
	}
	if a.container == issuer { // Only the compiler needs the internet.
		l.must("network", "connect", "bridge", a.podName())
	}
	l.must("start", a.podName())
	if a.web.Image != "" {
		args := []string{"run", "-d", "--name", a.name + "-web", "--network", "container:" + a.podName(), a.web.Image}
		l.must(append(args, a.web.Command...)...)
	}
}

// directory closes or opens the authority, which is the first app.
func (l *local) directory(signal string) {
	l.must("exec", l.apps[0].podName(), "pkill", signal, "-x", "authority")
}

func (l *local) deploy(dir string) {
	var file struct {
		App struct {
			Name       string   `json:"name"`
			Regions    []string `json:"regions"`
			Containers map[string]struct {
				Image     string            `json:"image"`
				Registry  string            `json:"registry"`
				Command   []string          `json:"command"`
				Env       map[string]string `json:"env"`
				Endpoints []struct {
					Ports []struct {
						Public int `json:"public"`
					} `json:"ports"`
				} `json:"endpoints"`
			} `json:"containers"`
		} `json:"app"`
	}
	settings, _ := os.ReadFile(filepath.Join(dir, "bunny.jsonc"))
	secrets, _ := os.ReadFile(filepath.Join(dir, ".env"))
	if err := json.Unmarshal(settings, &file); err != nil {
		l.Error(err)
	}
	values := standin.ReadEnv(string(secrets))
	for name, c := range file.App.Containers {
		if name == webContainer {
			continue
		}
		a := &localApp{id: fmt.Sprintf("local%d", len(l.apps)+1), name: file.App.Name, region: file.App.Regions[0], container: name, image: c.Image, registry: c.Registry, args: c.Command,
			address: fmt.Sprintf("%s.%d", strings.TrimPrefix(l.subnet, "magic-test-"), len(l.apps)+10), env: map[string]string{}}
		maps.Copy(a.env, c.Env)
		for _, p := range c.Endpoints[0].Ports {
			a.ports = append(a.ports, p.Public)
		}
		for k, v := range a.env {
			if secret, ok := values[v]; ok {
				a.env[k] = secret
			}
		}
		if name == database {
			a.volume = docker.Volume(l.T)
			if w, ok := file.App.Containers[webContainer]; ok {
				a.web = standin.Container{Image: w.Image, Registry: w.Registry, Command: w.Command}
				l.Cleanup(func() { l.docker("rm", "-f", "-v", a.name+"-web") })
			}
		}
		l.apps = append(l.apps, a)
		l.run(a)
		l.Cleanup(func() { l.docker("rm", "-f", "-v", a.podName()) })
	}
}

func (l *local) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	call := strings.Join(args, " ")
	is := func(words string) bool { return strings.HasPrefix(call, words) }
	reply := func(v any) (base.Reply, error) {
		b, err := json.Marshal(v)
		return base.Reply{Out: b}, err
	}
	i := slices.IndexFunc(l.apps, func(a *localApp) bool {
		return slices.Contains(args, a.id) || is("api GET /mc/apps/"+a.id)
	})
	switch {
	case is("apps list"):
		list := []object{}
		for _, a := range l.apps {
			list = append(list, object{"id": a.id, "name": a.name, "status": "active"})
		}
		return reply(list)
	case is("apps deploy"):
		l.deploy(dir)
		return reply("")
	case i < 0:
		return newFake().Run(ctx, dir, args) // The version, and the recorded 404.
	}
	a := l.apps[i]
	switch {
	case is("apps show"):
		var templates, instances []object
		add := func(name, image, registry string) {
			_, digest, _ := strings.Cut(image, "@")
			templates = append(templates, object{"name": name, "image": platform.Shown(image), "imageDigest": digest, "imageRegistryId": registry})
			instances = append(instances, object{"podId": a.podName()})
		}
		add(a.container, a.image, a.registry)
		if a.web.Image != "" {
			add(webContainer, a.web.Image, a.web.Registry)
		}
		return reply(object{"id": a.id, "name": a.name, "status": "active", "containerInstances": instances,
			"containerTemplates": templates,
			"regionSettings":     object{"allowedRegionIds": []string{a.region}, "requiredRegionIds": []string{a.region}},
			"overview":           object{"regions": []object{{"region": a.region, "pods": []object{{"name": a.podName()}}}}}})
	case is("apps volumes list"):
		if a.volume == "" {
			return reply([]object{})
		}
		return reply([]object{{"id": a.volume, "name": volumeName, "size": volumeGB, "attachedInstancesCount": 1,
			"volumeInstances": []object{{"region": a.region, "status": "attached"}}}})
	case is("apps endpoints list"):
		if len(a.ports) == 0 {
			return reply([]object{})
		}
		return reply([]object{{"id": "endpoint-" + a.id, "container": a.container, "name": "outside", "type": anycast, "ssl": nil,
			"host": fmt.Sprintf("%s:%d", a.address, a.ports[0]), "ports": mapped(a.ports)}})
	case is("apps endpoints remove"):
		a.ports = nil
		l.must("network", "disconnect", l.subnet, a.podName())
	case is("apps env push"):
		file, _ := os.ReadFile(args[3])
		maps.Copy(a.env, standin.ReadEnv(string(file)))
		if l.first {
			l.directory("-USR1")
			time.Sleep(time.Second)
		}
		l.run(a)
		for l.first && ctx.Err() == nil { // Until the request failed.
			if log, _ := l.docker("logs", a.podName()); strings.Contains(log, "MP612") {
				l.directory("-USR2")
				l.first = false
			}
			time.Sleep(time.Second)
		}
	case is("apps restart"):
		if a.web.Image != "" {
			l.run(a)
		} else {
			l.must("restart", "-t", "30", a.podName())
		}
	case is("apps delete"):
		if a.web.Image != "" {
			l.must("rm", "-f", "-v", a.name+"-web")
		} else if l.Failed() || a.container == database {
			log, _ := l.docker("logs", a.podName())
			l.Log(log)
		}
		l.must("rm", "-f", "-v", a.podName())
		l.apps = slices.Delete(l.apps, i, i+1)
	case is("apps console"):
		if !slices.Contains(args, a.podName()) || len(args[len(args)-1]) > 1<<17 {
			return base.Reply{Code: 1}, nil
		}
		out, code := l.docker("exec", "-t", a.podName(), "bash", "-c", args[len(args)-1])
		return base.Reply{Out: []byte(out), Code: code}, nil
	case is("api GET") && strings.Contains(call, "/logs?"):
		if l.renewal { // The tool reads the log after the first certificate.
			l.directory("-USR1")
			l.renewal = false
		}
		log, _ := l.docker("logs", a.podName())
		found := strings.Split(a.previous+log, "\n")
		slices.Reverse(found)
		return reply(object{"items": logged(args[2], found)})
	case is("api GET"):
		return reply(object{"id": a.id, "name": a.name})
	}
	return base.Reply{}, nil
}

// TestRealRenewal does the case renewal with real containers: the image, and the authority in
// the image of Go. It also breaks the first request, and the renewal. It takes about 45 minutes,
// because the image waits after a failure, so it needs a decision: TLS_REAL_IMAGE is the name
// of a local image. It is no evidence for bunny.net.
func TestRealRenewal(t *testing.T) {
	image := os.Getenv("TLS_REAL_IMAGE")
	if image == "" || testing.Short() {
		t.Skip("needs TLS_REAL_IMAGE and 45 minutes")
	}
	docker.Need(t)
	for name, l := range map[string]*local{"renewal": {}, "first request fails": {first: true}, "no renewal": {renewal: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l.T, l.image = t, image
			l.test(Renewal, name == "no renewal")
		})
	}
}

func TestRealWeb(t *testing.T) {
	image := os.Getenv("TLS_REAL_IMAGE")
	if image == "" || testing.Short() {
		t.Skip("needs TLS_REAL_IMAGE")
	}
	docker.Need(t)
	l := &local{T: t, image: image}
	l.test(Web, false)
}

// test does the case. With missing, no renewal arrives.
func (l *local) test(c Case, missing bool) {
	t := l.T
	three := fmt.Sprintf("30.%d.%d", rand.N(256), rand.N(256))
	l.subnet = "magic-test-" + three
	l.must("network", "create", "--internal", "--subnet", three+".0/24", "--gateway", three+".1", l.subnet)
	t.Cleanup(func() { l.docker("network", "rm", "-f", l.subnet) })
	s := spec(t)
	s.Allow, s.Minutes = three+".1", 60
	if c == Renewal {
		source := filepath.Join(t.TempDir(), "source.tar.gz")
		if out, err := exec.Command("tar", "-C", "../../..", "-czf", source, "go.mod", "go.sum", "test/platform/tls/authority/main.go").CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		s.Authority = Authority{Image: startImage(t), Registry: "7", Source: source}
	}
	s = proven(t, s, canary(s, "local-image"))
	d := &Driver{CLI: l, Class: "local-image", Case: c, Time: base.Normal, Dial: witness.Direct, Log: func(s string) { t.Log(time.Now().UTC().Format(time.TimeOnly), s) }}
	d.Time.Poll, d.Time.Gone = 2*time.Second, time.Minute
	got, err := d.Run(t.Context(), root(t), s)
	for _, step := range got.Passed {
		t.Logf("%6.1fs %s %v", step.Seconds, step.Name, step.Facts)
	}
	if missing {
		plans, bad := os.ReadFile(filepath.Join(d.Dir, "evidence/plans.txt"))
		log, bad2 := os.ReadFile(filepath.Join(d.Dir, "evidence/image-log.json"))
		t.Logf("%v\n%s\n%s", err, plans, log)
		if err == nil || !strings.Contains(err.Error(), "no new certificate") || strings.Contains(err.Error(), "is not complete") || got.Cleanup != "complete" ||
			bad != nil || bad2 != nil || !strings.Contains(string(plans), `"failures":1`) || !strings.Contains(string(log), "MP612") || !strings.Contains(string(log), "received SIGHUP") || d.leaks(string(plans)+string(log)) {
			t.Fatalf("%s %s %v %v", got.Result, got.Cleanup, bad, bad2)
		}
		return
	}
	if err != nil || got.Result != Pass || got.Cleanup != "complete" || c == Renewal && !got.Authority.Closed || len(l.apps) != 0 {
		t.Fatalf("%s %s %v", got.Result, got.Cleanup, err)
	}
	if c == Web {
		out, code := l.docker("ps", "-aq", "--filter", "name="+got.Ledger.App.Name)
		if code != 0 || out != "" || got.Endpoint != endRemoved || len(got.Passed) != 5 {
			t.Fatal("the web test or its cleanup is incomplete")
		}
	}
	if _, err := net.DialTimeout("tcp", net.JoinHostPort(d.state.Endpoint.Address, "5432"), time.Second); err == nil {
		t.Error("the database is still there")
	}
}

// startImage is the image of Go that start.sh gives to the tool.
func startImage(t *testing.T) string {
	script, err := os.ReadFile("../live/start.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(script), "\ngolang=")
	name, _, _ := strings.Cut(rest, "\n")
	return name
}
