package update

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
)

const hunter = "hunter2-SIMULATED"

type object = map[string]any

type fakeApp struct {
	id, name, volume, image, registry string
	starts, rows                      int
	run                               string
	stopped                           bool
	old                               int // This many looks still reach the old container.
	before                            string
}

// fake is bunny.net in memory. It proves nothing about the platform.
type fake struct {
	mu     sync.Mutex
	apps   []*fakeApp
	number int
	calls  []string
	// fault breaks one thing from the deployment number `at` on. lose is a part of a
	// command that works, but has no answer, one time.
	fault, lose string
	at          int
	deploys     int
	hook        func(string)
	// The test with Docker replaces these. started gets the folder of the settings.
	started func(dir string, a *fakeApp)
	exec    func(script string) (string, int)
	log     func() string
}

func newFake() *fake {
	return &fake{apps: []*fakeApp{{id: "foreign1", name: "production-app"}}}
}

func (f *fake) broken(fault string) bool { return f.fault == fault && f.deploys >= f.at }

func (f *fake) Run(ctx context.Context, dir string, args []string) (host.Reply, error) {
	call := strings.Join(args, " ")
	if f.hook != nil {
		f.hook(call)
	}
	if ctx.Err() != nil {
		return host.Reply{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	out, code := f.answer(dir, args, call)
	if f.lose != "" && strings.Contains(call, f.lose) {
		f.lose = ""
		return host.Reply{}, errors.New("no answer")
	}
	return host.Reply{Out: []byte(out), Code: code}, nil
}

func text(v any) (string, int) {
	b, _ := json.Marshal(v)
	return string(b), 0
}

func (a *fakeApp) pod() string { return fmt.Sprintf("pod-%s-%d", a.id, a.starts) }

func (f *fake) answer(dir string, args []string, call string) (string, int) {
	is := func(words string) bool { return strings.HasPrefix(call+" ", words+" ") }
	id := ""
	if i := slices.Index(args, "--id"); i >= 0 {
		id = args[i+1]
	} else if is("api GET") {
		id, _, _ = strings.Cut(strings.TrimPrefix(args[2], "/mc/apps/"), "/")
	}
	var a *fakeApp
	if i := slices.IndexFunc(f.apps, func(a *fakeApp) bool { return a.id == id }); i >= 0 {
		a = f.apps[i]
	}
	switch {
	case is("--version"):
		return platform.HelpVersion + " linux-x64\n", 0
	case is("apps list"):
		list := []object{}
		for _, a := range f.apps {
			list = append(list, object{"id": a.id, "name": a.name, "status": "active"})
		}
		return text(list)
	case is("apps deploy"):
		return f.deploy(dir)
	case is("apps volumes list") && a == nil:
		return "[]", 0
	case is("api GET") && a == nil:
		out, _ := text(object{"error": object{"title": "Not Found", "status": 404, "instance": "/v3/apps/" + id}, "status": 404})
		return out, 1
	case a == nil || a.name == "production-app":
		return hunter, 1
	case is("api GET") && strings.Contains(call, "/logs?"):
		return f.logs(a, args[2])
	case is("api GET"):
		return text(object{"id": a.id, "name": a.name, "env": hunter})
	case is("apps volumes list"):
		list := []object{{"id": a.volume, "name": volumeName, "size": volumeGB, "attachedInstancesCount": 1,
			"volumeInstances": []object{{"region": region, "status": "attached"}}}}
		if f.broken("second volume") {
			list = append(list, object{"id": "other", "name": volumeName, "size": volumeGB})
		}
		return text(list)
	case is("apps endpoints list"):
		if f.broken("public") {
			return `[{"id":"e1"}]`, 0
		}
		return "[]", 0
	case is("apps show"):
		_, digest, _ := strings.Cut(a.image, "@")
		return text(object{"id": a.id, "name": a.name, "status": "active", "containerInstances": []object{{"podId": a.pod()}},
			"containerTemplates": []object{{"name": database, "imageDigest": digest, "imageRegistryId": a.registry, "env": hunter}}})
	case is("apps undeploy"):
		a.stopped = true
		return hunter, 0
	case is("apps delete"):
		if f.fault != "app stays" {
			f.apps = slices.DeleteFunc(f.apps, func(x *fakeApp) bool { return x == a })
		}
		return hunter, 0
	case is("apps exec"):
		if args[slices.Index(args, "--pod")+1] != a.pod() {
			return hunter, 1
		}
		if f.exec != nil {
			return f.exec(args[len(args)-1])
		}
		out, code := f.inside(a, args[len(args)-1])
		return strings.ReplaceAll(out, "\n", "\r\n"), code
	}
	return hunter, 1
}

func (f *fake) deploy(dir string) (string, int) {
	var file struct {
		App struct {
			Name       string
			Containers map[string]struct{ Image, Registry string }
		}
	}
	settings, _ := os.ReadFile(filepath.Join(dir, "bunny.jsonc"))
	if json.Unmarshal(settings, &file, json.MatchCaseInsensitiveNames(true)) != nil {
		return hunter, 1
	}
	f.deploys++
	db := file.App.Containers[database]
	link := filepath.Join(dir, ".bunny")
	saved, _ := os.ReadFile(link)
	for _, a := range f.apps {
		if !strings.Contains(string(saved), `"`+a.id+`"`) || f.broken("second app") {
			continue
		}
		if f.broken("no effect") {
			return hunter, 0
		}
		a.before, a.image, a.old = a.image, db.Image, 2
		a.starts++
		if f.broken("new volume") {
			a.volume += "x"
		}
		if f.broken("lost rows") {
			a.rows--
		}
		if f.broken("other registry") {
			a.registry = "7"
		}
		if f.started != nil {
			f.started(dir, a)
		}
		return hunter, 0
	}
	f.number++
	a := &fakeApp{id: fmt.Sprintf("SIM%d", f.number), name: file.App.Name, image: db.Image, registry: db.Registry, starts: 1}
	a.volume = "volume-" + a.id
	f.apps = append(f.apps, a)
	if f.fault != "no link" {
		os.WriteFile(link, []byte(`{"app":"`+a.id+`"}`), 0o600)
	}
	if f.started != nil {
		f.started(dir, a)
	}
	return hunter, 0
}

// logs answers with an object in items[].message. The names inside it are invented.
func (f *fake) logs(a *fakeApp, path string) (string, int) {
	switch f.fault {
	case "log form":
		return "<html>" + hunter, 0
	case "log error":
		return hunter, 1
	case "log silent":
		return "[]", 0
	}
	line := func(text string) object { return object{"message": object{"text": text}} }
	list := []object{line("password " + hunter)}
	if f.log != nil {
		word, _, _ := strings.Cut(path[strings.Index(path, "=")+1:], "&")
		for l := range strings.Lines(f.log()) {
			if strings.Contains(l, word) {
				list = append(list, line(l))
			}
		}
		return text(object{"items": list})
	}
	for n := range a.starts {
		if strings.Contains(path, "=MP201&") {
			list = append(list, line("[magic] INFO MP201: The database accepts connections."))
		}
		if strings.Contains(path, "=MP215&") && n > 0 {
			list = append(list, line("[magic] INFO MP215: The database stopped cleanly."))
		}
	}
	return text(object{"items": list})
}

var wrote = regexp.MustCompile(`md5\('([0-9a-f]{8}):' .*generate_series\(([0-9]+), ([0-9]+)\)`)

func (f *fake) inside(a *fakeApp, script string) (string, int) {
	out := ""
	switch m := wrote.FindStringSubmatch(script); {
	case strings.Contains(script, extensionScript):
		out = "installed=5\n"
	case m != nil:
		a.run = m[1]
		if from, _ := strconv.Atoi(m[2]); from == a.rows+1 {
			a.rows, _ = strconv.Atoi(m[3])
		}
		out = "written=" + m[3] + "\n"
	case strings.Contains(script, readyScript):
		out = "ready=42\n"
	case strings.Contains(script, factsScript):
		running, starts := a.image, a.starts
		if a.old > 0 {
			a.old--
			running, starts = a.before, starts-1
		}
		if f.broken("same content") {
			running = "same"
		}
		if f.broken("wrong content") {
			running += "x"
		}
		pick := func(fault, bad, good string) string {
			return map[bool]string{true: bad, false: good}[f.broken(fault)]
		}
		out = fmt.Sprintf("build=%s\nversion=%s\nsystem_id=%s\ncatalog=%s\nstarted=%d\nrows=%d\nsum=%s\n", contentOf(running),
			pick("major", "200001", "190001"), pick("other database", "7", "7400"), pick("catalog", "2", "1"), 1000+starts, a.rows, sum(a.run, a.rows))
		for _, name := range extensions {
			out += name + "=" + pick("extension version", "2.0", "1.0") + "\n"
		}
		for name, answer := range answers {
			out += name + "=" + cmp.Or(pick("extension answer", "1", ""), answer) + "\n"
		}
		out += "indexes=170\n"
	default:
		return fmt.Sprintf("%s\n%s\n@update exit=1\n", begin, hunter), 1
	}
	return fmt.Sprintf("login text\n%s\n%s@update exit=0\n", begin, out), 0
}
