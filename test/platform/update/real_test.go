package update

import (
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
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

// inContainer runs a script like `apps exec`, with a terminal.
func inContainer(c *docker.Container, script string) (string, int) {
	cmd := exec.Command("docker", "exec", "-t", c.ID, "bash", "-c", script)
	out, _ := cmd.CombinedOutput()
	return string(out), cmd.ProcessState.ExitCode()
}

// TestRealImages does the complete run with two local images on one volume. Only the
// platform is a stand-in, so it is no evidence for bunny.net.
func TestRealImages(t *testing.T) {
	initial, target := localImages(t)
	t.Logf("%s -> %s", initial, target)
	c := spec(t)
	images := map[string]string{c.Initial.Name: initial, c.Target.Name: target}
	volume := docker.Volume(t)
	var all []*docker.Container

	f := newFake()
	f.started = func(dir string, a *fakeApp) {
		a.old = 0
		var file struct {
			App struct {
				Containers map[string]struct {
					Env map[string]string `json:"env"`
				} `json:"containers"`
			} `json:"app"`
		}
		settings, _ := os.ReadFile(filepath.Join(dir, "bunny.jsonc"))
		if err := json.Unmarshal(settings, &file); err != nil {
			t.Error(err)
		}
		secret, _ := os.ReadFile(filepath.Join(dir, ".env"))
		name, value, _ := strings.Cut(strings.TrimSpace(string(secret)), "=")
		env := file.App.Containers[database].Env
		for k, v := range env {
			if v == name {
				env[k] = value
			}
		}
		if len(all) > 0 {
			all[len(all)-1].Stop()
		}
		all = append(all, docker.Start(t, docker.Options{Image: images[a.image], Env: env, Ports: []string{},
			Volumes: map[string]string{volume: "/var/lib/postgresql"}}))
	}
	f.exec = func(script string) (string, int) { return inContainer(all[len(all)-1], script) }
	f.log = func() (text string) {
		for _, c := range all {
			text += c.Logs() + "\n"
		}
		return text
	}

	d := driver(f)
	d.Log = func(s string) {
		if strings.HasPrefix(s, "#") {
			t.Log(s)
		}
	}
	d.Time.Poll, d.Time.Ready, d.Time.Gone = 200*time.Millisecond, time.Minute, 20*time.Second
	s, err := d.Run(t.Context(), root(t), c)
	if err != nil || s.Result != "pass" || len(s.Changes) != 2 {
		t.Fatalf("%s %v", s.Result, err)
	}
	clean(t, f, d)
	for i, want := range []LogCount{{"initial", "counted", 1, 1, 0, 0}, {"update", "counted", 2, 2, 1, 0}, {"rollback", "counted", 3, 3, 2, 0}} {
		if s.Logs[i] != want {
			t.Errorf("log: %+v", s.Logs[i])
		}
	}
	for _, x := range s.Changes {
		t.Logf("%s: %.1fs\n%+v\n%+v", x.Name, x.Proven, x.Before, x.After)
	}
}

// inside returns a driver whose scripts run in one container.
func inside(t *testing.T, c *docker.Container) *Driver {
	t.Helper()
	f := newFake()
	f.apps = append(f.apps, &fakeApp{id: "SIM1"})
	f.exec = func(script string) (string, int) { return inContainer(c, script) }
	d := driver(f)
	d.spec, d.dir = spec(t), root(t)
	d.image = d.spec.Initial
	d.book = &reliability.Ledger{Run: "0123abcd", App: &reliability.Resource{State: reliability.Owned, ID: "SIM1", Pod: f.apps[1].pod(), Volume: "v"}}
	d.Time.Poll = 100 * time.Millisecond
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
	if _, err := d.ask(t.Context(), "extensions", extensionScript); err != nil {
		t.Fatal(err)
	}
	const rows = 500
	if _, err := d.write(t.Context(), 1, rows); err != nil {
		t.Fatal(err)
	}

	index := map[string]string{"vector": "update_vector_v_idx", "postgis": "update_postgis_place_idx", "trgm": "update_trgm_w_idx", "hstore": "update_hstore_h_idx"}
	questions := question.FindAllStringSubmatch(factsScript, -1)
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
