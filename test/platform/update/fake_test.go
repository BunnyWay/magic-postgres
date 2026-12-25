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
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
)

const (
	hunter  = "hunter2-SIMULATED"
	fakeKey = "SIMULATED-write-password"
)

type object = map[string]any

type fakeApp struct {
	id, name, volume, image, registry string
	starts, rows                      int
	run                               string
	stopped                           bool
	old                               int // This many looks still reach the old container.
	before                            string
	app                               string // The image of the app in the same pod.
	wal, asked                        int
}

// fake is bunny.net in memory. It proves nothing about the platform.
type fake struct {
	mu     sync.Mutex
	apps   []*fakeApp
	zones  map[string]string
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
	// endpoint is the address of S3.
	endpoint string
}

func newFake() *fake {
	return &fake{apps: []*fakeApp{{id: "foreign1", name: "production-app"}}, zones: map[string]string{"11": "production-zone"},
		endpoint: "de-s3.storage.bunnycdn.com"}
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
	case is("storage zones list"):
		list := []object{}
		for id, name := range f.zones {
			n, _ := strconv.Atoi(id)
			list = append(list, object{"Id": n, "Name": name, "Region": region, "PullZones": []object{}, "Password": hunter})
		}
		return text(list)
	case is("storage zones create"):
		f.number++
		f.zones[strconv.Itoa(5000+f.number)] = args[3]
		return hunter, 0
	case is("storage zones credentials"):
		s := host.Recorded
		os.WriteFile(filepath.Join(dir, ".env"), fmt.Appendf(nil, "%s=%s\n%s=%s\n%s=https://%s\n%s=de\n",
			s.Bucket, f.zones[args[3]], s.Secret, fakeKey, s.Endpoint, f.endpoint, s.Region), 0o600)
		return fakeKey, 0
	case is("storage zones delete"):
		if f.fault != "zone stays" {
			delete(f.zones, args[3])
		}
		return "", 0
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
		templates := []object{{"name": database, "imageDigest": digest, "imageRegistryId": a.registry, "env": hunter}}
		if _, digest, _ := strings.Cut(a.app, "@"); a.app != "" {
			templates = append(templates, object{"name": client, "imageDigest": digest, "imageRegistryId": "1249", "env": hunter})
		}
		return text(object{"id": a.id, "name": a.name, "status": "active", "containerInstances": []object{{"podId": a.pod()}},
			"containerTemplates": templates})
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
	if !platform.NameFirst(settings) {
		return hunter, platform.GuardCode
	}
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
	a := &fakeApp{id: fmt.Sprintf("SIM%d", f.number), name: file.App.Name, image: db.Image, registry: db.Registry, starts: 1, app: file.App.Containers[client].Image}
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

// fakeStart is the time of the start number 0. Each next one is a minute later.
var fakeStart = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

// logs answers with the form of a real answer, or with invented names for a real container.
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
	if f.log == nil {
		// The form of a real answer. The first start is number 1.
		at := func(n int, text string) object {
			when := fakeStart.Add(time.Duration(n) * time.Minute)
			return object{"timestamp": when.Add(12 * time.Second), "labels": object{"pod": fmt.Sprintf("pod-%s-%d", a.id, n)},
				"message": object{"log": text + "\r\n", "time": when.Add(11 * time.Second)}}
		}
		list := []object{at(1, "password "+hunter)}
		for n := 1; n <= a.starts; n++ {
			if strings.Contains(path, "=MP201&") {
				list = append(list, at(n, "[magic] INFO MP201: The database accepts connections."))
			}
			if strings.Contains(path, "=MP215&") && n < a.starts {
				list = append(list, at(n, "[magic] INFO MP215: The database stopped cleanly."))
			}
			if strings.Contains(path, "=MP208&") && n > 1 && f.fault == "refused start" {
				list = append(list, at(n, "[magic] REFUSED MP208: A different container uses the volume."))
			}
		}
		return text(object{"items": list})
	}
	list := []object{line("password " + hunter)}
	word, _, _ := strings.Cut(path[strings.Index(path, "=")+1:], "&")
	for l := range strings.Lines(f.log()) {
		if strings.Contains(l, word) {
			list = append(list, line(l))
		}
	}
	return text(object{"items": list})
}

var wrote = regexp.MustCompile(`md5\('([0-9a-f]{8}):' .*generate_series\(([0-9]+), ([0-9]+)\)`)

// backups answers the scripts of the package reliability, which have other marks.
func (f *fake) backups(a *fakeApp, script string) (string, int) {
	out, stopped := "", f.broken("backups stop")
	switch is := func(s string) bool { return strings.Contains(script, s) }; {
	case is("pg_switch_wal"):
		a.wal++
		out = fmt.Sprintf("wal=%024X\nswitched=true\n", a.wal)
	case is("last_archived_wal"):
		last := a.wal
		if stopped {
			last--
		}
		out = fmt.Sprintf("archived=%024X\n", last)
	case is("backup now"):
		a.asked++
	case is("magic-postgres status"):
		pick := func(fault, bad, good string) string {
			return map[bool]string{true: bad, false: good}[f.broken(fault)]
		}
		out = "Protection    " + pick("at risk", "AT RISK. Read the lines below, and the log.", "Protected. S3 has your changes, except those of the last BACKUP_INTERVAL.") +
			fmt.Sprintf("\nLast backup   20261225-100000F_20261225-10%02d00I, from 2026-12-25T10:00:00Z\n", a.asked)
		if a.asked > 0 {
			name := a.asked - 1 + map[bool]int{false: 1}[f.broken("old backup")]
			out += "Your request  " + pick("backup fails", "failed at 2026-12-25T10:01:00Z. The log has the reason.",
				fmt.Sprintf("done at 2026-12-25T10:01:00Z: 20261225-100000F_20261225-10%02d00I", name)) + "\n"
		}
		out += "Changes       0 files wait for S3\nGaps          " + pick("gap", "closed. You cannot restore a moment inside a gap.", "none") + "\n"
	default:
		return hunter, 1
	}
	return fmt.Sprintf("login text\n@reliability begin\n%s@reliability exit=0\n", out), 0
}

func (f *fake) inside(a *fakeApp, script string) (string, int) {
	if strings.Contains(script, "@reliability begin") {
		return f.backups(a, script)
	}
	out := ""
	switch m := wrote.FindStringSubmatch(script); {
	case strings.Contains(script, ExtensionScript):
		out = "installed=5\n"
	case m != nil:
		a.run = m[1]
		if from, _ := strconv.Atoi(m[2]); from == a.rows+1 {
			a.rows, _ = strconv.Atoi(m[3])
		}
		out = "written=" + m[3] + "\n"
	case strings.Contains(script, readyScript):
		out = "ready=42\n"
	case strings.Contains(script, aliveScript):
		out = fmt.Sprintf("alive=%t\n", !f.broken("silent app"))
	case strings.Contains(script, "downtime_us="):
		out = "downtime_us=29000000\n"
		if f.broken("no app after the change") {
			out = "downtime_us=none\n"
		}
		if f.broken("long downtime") {
			out = "downtime_us=120100000\n"
		}
	case strings.Contains(script, FactsScript):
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
		out = fmt.Sprintf("container=%d\nbuild=%s\nversion=%s\nsystem_id=%s\ncatalog=%s\nstarted=%d\nrows=%d\nsum=%s\n", fakeStart.Unix()+int64(60*starts), contentOf(running),
			pick("major", "200001", "190001"), pick("other database", "7", "7400"), pick("catalog", "2", "1"), 1000+starts, a.rows, Sum(a.run, a.rows))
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
