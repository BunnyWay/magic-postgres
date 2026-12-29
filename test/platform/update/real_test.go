package update

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/crash"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/facts"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

func dockerDo(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

// localImages returns the IDs of two images on this computer, and pulls nothing.
// UPDATE_TEST_IMAGES has one or two names. Without it, the test builds the project.
// Without a second image, the target is the first one with a changed program.
func localImages(t *testing.T) (initial, target string) {
	t.Helper()
	docker.Need(t)
	names := strings.Fields(os.Getenv("UPDATE_TEST_IMAGES"))
	if len(names) == 0 {
		names = []string{docker.Build(t, "../../..")}
	}
	id := func(name string) string { return dockerDo(t, "image", "inspect", "-f", "{{.Id}}", name) }
	initial = id(names[0])
	if len(names) > 1 {
		return initial, id(names[1])
	}
	// Bytes after the end of a Linux program change nothing but its sum.
	target = docker.BuildOn(t, initial, "RUN echo target >>/usr/local/bin/magic-postgres")
	t.Cleanup(func() { exec.Command("docker", "rmi", target).Run() })
	return initial, target
}

// inContainer runs a script like `apps console`, with a terminal.
func inContainer(c *docker.Container, script string) (string, int) {
	cmd := exec.Command("docker", "exec", "-t", c.ID, "bash", "-c", script)
	out, _ := cmd.CombinedOutput()
	return string(out), cmd.ProcessState.ExitCode()
}

const caFile = "/etc/s3-ca.pem"

// realPlatform gives the app of the fake real containers on one volume, and its zone an
// S3 stand-in.
type realPlatform struct {
	*fake
	all   []*docker.Container // The databases, the running one is the last.
	store *s3.Server
}

func (p *realPlatform) db() *docker.Container { return p.all[len(p.all)-1] }

func newRealPlatform(t *testing.T, images map[string]string) *realPlatform {
	p := &realPlatform{fake: newFake()}
	volume, app := docker.Volume(t), ""
	var secrets []byte
	p.Hook = func(call string) {
		if words := strings.Fields(call); strings.HasPrefix(call, "storage zones create") {
			var err error
			if p.store, err = s3.Start(words[3], fakeKey, "read-only-password"); err != nil {
				t.Error(err)
				return
			}
			t.Cleanup(p.store.Close)
			p.Port = fmt.Sprintf(":%d", p.store.Port)
		}
	}
	p.started = func(dir string, a *fakeApp) {
		a.old = 0
		var file struct {
			App struct {
				Containers map[string]struct {
					Env     map[string]string `json:"env"`
					Command []string          `json:"command"`
				} `json:"containers"`
			} `json:"app"`
		}
		settings, _ := os.ReadFile(filepath.Join(dir, "bunny.jsonc"))
		if err := json.Unmarshal(settings, &file); err != nil {
			t.Error(err)
		}
		// The platform keeps the values of the first deployment.
		if len(p.all) == 0 {
			secrets, _ = os.ReadFile(filepath.Join(dir, ".env"))
		} else if _, err := os.Stat(filepath.Join(dir, ".env")); err == nil {
			t.Error("a change of the image has the file with the secrets")
		}
		for line := range strings.Lines(string(secrets)) {
			name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
			for _, c := range file.App.Containers {
				for k, v := range c.Env {
					if v == name {
						c.Env[k] = value
					}
				}
			}
		}
		// The platform replaces the complete pod.
		if len(p.all) > 0 {
			p.db().Stop()
		}
		if app != "" {
			dockerDo(t, "rm", "-f", app)
		}
		o := docker.Options{Image: images[a.image(database)], Env: file.App.Containers[database].Env, Ports: []string{},
			Volumes: map[string]string{volume: "/var/lib/postgresql"}}
		if command := file.App.Containers[database].Command; len(command) > 0 {
			o.Entrypoint, o.Args = command[0], command[1:]
		}
		if p.store != nil {
			o.Env["SSL_CERT_FILE"], o.Env["BUNNYNET_MC_APPID"] = caFile, a.ID
			o.Hosts, o.Files = []string{platform.Regions[0].Zone.S3Host()}, map[string][]byte{caFile: p.store.CA}
		}
		p.all = append(p.all, docker.Start(t, o))
		if side, ok := file.App.Containers[client]; ok {
			args := []string{"run", "-d", "--network", "container:" + p.db().ID, "--entrypoint", side.Command[0]}
			for k, v := range side.Env {
				args = append(args, "-e", k+"="+v)
			}
			app = dockerDo(t, append(append(args, images[a.image(client)]), side.Command[1:]...)...)
			id := app
			t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", id).Run() })
		}
	}
	p.exec = func(container, script string) (string, int) {
		if container == client {
			out, err := exec.Command("docker", "exec", "-t", app, "bash", "-c", script).CombinedOutput()
			return string(out), map[bool]int{false: 1}[err == nil]
		}
		out, code := inContainer(p.db(), script)
		if strings.Contains(script, crash.RestartScript) {
			// The platform starts the same container again. The app stays, but it needs the new network.
			p.db().Wait(10 * time.Second)
			p.db().Restart()
			dockerDo(t, "restart", "-t", "0", app)
		}
		return out, code
	}
	p.log = func() (pods []string) {
		for _, c := range p.all {
			pods = append(pods, c.Logs())
		}
		return pods
	}
	return p
}

func (p *realPlatform) driver(t *testing.T) *Driver {
	d := driver(p.fake)
	d.Log = func(s string) {
		if strings.HasPrefix(s, "#") {
			t.Log(s)
		}
	}
	d.Time.Poll, d.Time.Ready, d.Time.Gone = 200*time.Millisecond, 3*time.Minute, 20*time.Second
	return d
}

// TestRealImages does the complete run of all cases at the same time, each one with two
// local images on its own volume. Only the platform and S3 are stand-ins, so it is no
// evidence for bunny.net.
func TestRealImages(t *testing.T) {
	initial, target := localImages(t)
	t.Logf("%s -> %s", initial, target)
	cases(t, func(t *testing.T, c Spec) {
		t.Parallel()
		p := newRealPlatform(t, map[string]string{c.Initial.Name: initial, c.Target.Name: target})
		d := p.driver(t)
		s, err := d.Run(t.Context(), root(t), c)
		if err != nil || s.Result != "pass" {
			t.Fatalf("%s %v", s.Result, err)
		}
		clean(t, p.fake, d)
		want := []LogCount{{"initial", "counted", 1, 1, 0, 0, 0}, {"update", "counted", 2, 2, 1, 0, 0}, {"rollback", "counted", 3, 3, 2, 0, 0}}
		switch c.Case {
		case Backups:
			checkClientTLS(t, s)
			t.Logf("client TLS: %v", s.ClientTLS)
		case FirstUpdate:
			want = want[:2]
		case Outages:
			want[2] = LogCount{"crash in the outage", "counted", 3, 3, 1, 1, 0}
		case Crashes:
			want = []LogCount{want[0], {"update", "counted", 2, 2, 0, 1, 0}, {"crash of the target", "counted", 3, 3, 0, 2, 0}, {"rollback", "counted", 4, 4, 0, 3, 0}}
		}
		if c.interrupt() {
			checkFirstBackup(t, s)
		}
		if len(s.Changes)+len(s.Crashes) < len(want)-1 || !slices.Equal(s.Logs, want) {
			t.Errorf("log: %+v", s.Logs)
		}
		for _, x := range s.Crashes {
			t.Logf("%s: %d confirmed rows, %d kept", x.Name, x.Confirmed, x.Kept)
		}
		for _, x := range s.Changes {
			// A crash can stop writes before the deployment starts. Compare the actual rows.
			if c.backups() {
				sql := fmt.Sprintf("select extract(epoch from (min(at) filter (where started = %d) - max(at) filter (where started = %d))) from update_beats",
					x.After.Started, x.Before.Started)
				out, err := p.db().Exec("psql", "-XAtqc", sql)
				if err != nil || x.Downtime <= 0 || strings.TrimSpace(out) != fmt.Sprintf("%.6f", x.Downtime) {
					t.Errorf("%s: downtime %.6f, rows give %q, %v", x.Name, x.Downtime, out, err)
				}
			} else if x.Downtime != 0 {
				t.Errorf("%s: downtime without a client", x.Name)
			}
			t.Logf("%s: %.1fs, downtime %.1fs\n%+v\n%+v", x.Name, x.Proven, x.Downtime, x.Before, x.After)
		}
		for _, step := range s.Passed {
			if step.Facts != nil {
				t.Logf("%s %v", step.Name, step.Facts)
			}
		}
	})
}

// TestRealFaults breaks a real database after the update. The run must fail, and leave
// nothing.
func TestRealFaults(t *testing.T) {
	initial, target := localImages(t)
	for name, x := range map[string]struct {
		call string // The fault comes before the command number nth with this text.
		nth  int
		do   func(p *realPlatform, d *Driver)
		want string
	}{
		"backups stop": {fmt.Sprintf("generate_series(%d", rowsEach+1), 1, func(p *realPlatform, d *Driver) {
			p.store.SetFaults(s3.Outage())
			d.Time.Ready = 15 * time.Second
		}, "in S3"},
		"lost row": {"apps deploy", 2, func(p *realPlatform, d *Driver) {
			if out, err := p.db().Exec("psql", "-Xqc", "delete from update_rows where n = 7"); err != nil {
				t.Errorf("%v %s", err, out)
			}
		}, "ROWS ARE LOST"},
		// The oldest row of the app is lost. A later one without an answer keeps the number equal.
		"lost confirmed row": {"'kept='", 1, func(p *realPlatform, d *Driver) {
			if out, err := p.db().Exec("psql", "-Xqc", "with b as (select min(at) as first, max(at) as last, started from update_beats group by started order by started limit 1),"+
				" lost as (delete from update_beats where at = (select first from b)) insert into update_beats select last + interval '1 ms', started from b"); err != nil {
				t.Errorf("%v %s", err, out)
			}
		}, "CONFIRMED ROWS OF THE APP ARE LOST"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := spec(t)
			c.Case = Backups
			if name == "lost confirmed row" {
				c.Case = Crashes
			}
			p := newRealPlatform(t, map[string]string{c.Initial.Name: initial, c.Target.Name: target})
			d := p.driver(t)
			zone, n := p.Hook, 0
			p.Hook = func(call string) {
				if zone(call); strings.Contains(call, x.call) {
					if n++; n == x.nth {
						x.do(p, d)
					}
				}
			}
			s, err := d.Run(t.Context(), root(t), c)
			if err == nil || s.Result != "fail" || !strings.Contains(err.Error(), x.want) || n != x.nth {
				t.Fatalf("%s %d %v", s.Result, n, err)
			}
			clean(t, p.fake, d)
		})
	}
}

// inside returns a driver whose scripts run in one container.
func inside(t *testing.T, c *docker.Container) *Driver {
	t.Helper()
	f := newFake()
	app := &standin.App{ID: "SIM1"}
	f.Apps = append(f.Apps, app)
	f.exec = func(_, script string) (string, int) { return inContainer(c, script) }
	d := driver(f)
	d.Time.Poll = 100 * time.Millisecond
	d.spec = spec(t)
	d.image = d.spec.Initial
	d.open(root(t), base.NewLedger(d.spec.config(d.image), "0123abcd", simulated))
	d.Book.App = &base.Resource{State: base.Owned, ID: "SIM1", Pod: app.Pod(), Volume: "v"}
	return d
}

// TestRealSetupServer has a server like the one of the first setup, and then the same
// database in its final folder. Only the second one is ready.
func TestRealSetupServer(t *testing.T) {
	image, _ := localImages(t)
	c := docker.Start(t, docker.Options{Image: image, Ports: []string{}, Entrypoint: "sleep", Args: []string{"infinity"}})
	d := inside(t, c)
	do := func(script string) {
		t.Helper()
		if out, err := c.Exec("bash", "-ec", "cd /var/lib/postgresql; "+script); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	do("initdb -A trust db.creating; pg_ctl -D $PWD/db.creating -l log -w start")
	if err := d.ready(t.Context()); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Errorf("the setup server: %v", err)
	}
	do("pg_ctl -D $PWD/db.creating -w stop; mv db.creating db; pg_ctl -D $PWD/db -l log -w start")
	if err := d.ready(t.Context()); err != nil {
		t.Error(err)
	}
}

var question = regexp.MustCompile(`-c "(select 'ask_([a-z]+)=[^"]*)"`)

// TestRealDamage shows that each question uses its index, and that the facts notice
// real damage. After each repair, they are good again.
func TestRealDamage(t *testing.T) {
	image, _ := localImages(t)
	c := docker.Start(t, docker.Options{Image: image, Env: map[string]string{"POSTGRES_PASSWORD": "x", "BACKUPS": "off"}, Ports: []string{},
		Volumes: map[string]string{docker.Volume(t): "/var/lib/postgresql"}})
	d := inside(t, c)
	sql := func(text string) string {
		t.Helper()
		out, err := c.Exec("psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-d", "postgres", "-c", text)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		return out
	}

	if err := d.until(t.Context(), time.Minute, "ready database", func() error { return d.ready(t.Context()) }); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ask(t.Context(), "extensions", facts.InstallScript); err != nil {
		t.Fatal(err)
	}
	const rows = 500
	if _, err := d.write(t.Context(), 1, rows); err != nil {
		t.Fatal(err)
	}

	index := map[string]string{"vector": "update_vector_v_idx", "postgis": "update_postgis_place_idx", "trgm": "update_trgm_w_idx", "hstore": "update_hstore_h_idx"}
	questions := question.FindAllStringSubmatch(facts.Script, -1)
	if len(questions) != len(index) {
		t.Fatalf("%d questions", len(questions))
	}
	for _, q := range questions {
		if plan := sql("set enable_seqscan = off; explain " + q[1]); !strings.Contains(plan, index[q[2]]) {
			t.Errorf("%s does not use its index:\n%s", q[2], plan)
		}
	}

	for _, x := range []struct{ name, damage, repair, want string }{
		{"changed row", "update update_rows set body = 'x' where n = 7", "update update_rows set body = md5('0123abcd:7') where n = 7", "ROWS ARE LOST"},
		{"lost row", "delete from update_rows where n = 500", "insert into update_rows values (500, md5('0123abcd:500'))", "ROWS ARE LOST"},
		{"wrong neighbor", "delete from update_vector where n = 500", "insert into update_vector values (500, '[500,500,7]')", "ask_vector: the extension does not give the known answer"},
		// The row comes back without its entry in one index. The rows are still correct.
		{"index without a row", `begin; update pg_index set indisready = false where indexrelid = 'update_rows_body'::regclass;
			delete from update_rows where n = 9; insert into update_rows values (9, md5('0123abcd:9'));
			update pg_index set indisready = true where indexrelid = 'update_rows_body'::regclass; commit`, "reindex index update_rows_body", "did not end normally"},
		{"no extension", "drop extension pg_trgm cascade", "create extension pg_trgm", "pg_trgm: the extension is missing"},
	} {
		sql(x.damage)
		if _, err := d.look(t.Context(), rows); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", x.name, err)
		}
		sql(x.repair)
		if _, err := d.look(t.Context(), rows); err != nil {
			t.Fatalf("after the repair of %s: %v", x.name, err)
		}
	}
	if !strings.Contains(c.Logs(), `lacks matching index tuple within index "update_rows_body"`) {
		t.Error("amcheck did not find the damaged index")
	}
}
