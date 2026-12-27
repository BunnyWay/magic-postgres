package reliability

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/BunnyWay/magic-postgres/test/check"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

const (
	hunter  = "hunter2-SIMULATED"
	fakeKey = "SIMULATED-write-password"
)

type fakeApp struct {
	id, name, volume string
	region           string
	containers       map[string]fakeContainer
	secrets          map[string]string
	stopped          bool
	starts           int
	refuses          bool // It has no volume for the database, but a different one.

	rows, late, looks int
	run               string
	closed, backup    bool

	orders int64
	events []string // the list of the receiver
	log    []object

	// Of the track events: the phase, the exit code, the codes in the log, and the first extensions.
	phase, code, seen, installed string
}

// phases have what the image does in a phase of the track events: the exit code, and then codes
// with the names of their events.
var phases = map[string]string{
	"after-the-crash": "runs MP201", "certificates": "runs MP201", "same-volume": "runs MP201",
	"old-version": "1 MP203:start_refused", "missing-user": "1 MP602:start_failed", "restore-is-off": "1 MP402:start_refused",
	"approval-is-missing": "1 MP420:start_refused", "approval-again": "1 MP420:start_refused",
	"failed-restore": "runs MP406:restore_started", "stopped-restore": "runs MP406:restore_started",
	"restore":       "runs MP406:restore_started MP407:restore_done MP201",
	"alpine-volume": "1 MP220:start_refused",
	"no-settings":   "runs MP202 MP302 MP601 MP201", "own-names": "runs MP201", "sort-order": "1 MP209",
}

// does lets the image have an exit code, and codes with their events.
func (f *fake) does(a *fakeApp, what string) {
	words := strings.Fields(what)
	a.code = words[0]
	for _, w := range words[1:] {
		code, name, event := strings.Cut(w, ":")
		if a.seen += code + " "; event && f.fault != "no "+name {
			f.event(name, code)
		}
	}
}

func (a *fakeApp) say(text string) {
	a.write("[magic] " + text + ": " + hunter)
}

func (a *fakeApp) write(line string) {
	a.log = append(a.log, object{"time": time.Now().UTC(), "stream": "stdout", "log": line})
}

type fakeContainer struct {
	Image, Registry string
	Env             map[string]string
	Command         []string
	Endpoints       []object
	Volumes         []fakeVolume
}

type fakeVolume struct {
	Name, Mount string
	Size        int
}

// fake is bunny.net in memory. The recorded forms are the ones of the package host.
// It proves nothing about the platform.
type fake struct {
	mu    sync.Mutex
	apps  []*fakeApp
	zones map[string]string
	// places has the region of each new zone, by its name. A zone of an old run is in DE.
	places map[string]string
	number int
	calls  []string
	// regions has the region of each deployment.
	regions []string
	// port is the one of an S3 stand-in, with ":".
	port string
	// fault breaks one thing. lose is a part of a command that works, but has no
	// answer, one time. hook gets each command before it has an effect.
	fault, lose string
	hook        func(string)
	// drop is like lose, but for each command.
	drop func(string) bool
	// These replace the containers for the test with the real image.
	exec             func(a *fakeApp, container, script string) (string, int)
	started, stopped func(a *fakeApp)
	log              func(a *fakeApp) []object
	host             string // the public name of the receiver
}

func newFake() *fake {
	return &fake{apps: []*fakeApp{{id: "foreign1", name: "production-app"}}, zones: map[string]string{"11": "production-zone"}, places: map[string]string{}, host: "mc-simulated.bunny.example"}
}

// s3Host is the address of the zone of the run. No answer is there for a different one.
func (f *fake) s3Host() string {
	for _, region := range f.places {
		return base.Place(region).S3Host()
	}
	return "no zone"
}

func (f *fake) left() (names []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.apps {
		names = append(names, a.name)
	}
	for _, z := range f.zones {
		names = append(names, z)
	}
	slices.Sort(names)
	return names
}

func (f *fake) Run(ctx context.Context, dir string, args []string) (host.Reply, error) {
	call := strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, call)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	if ctx.Err() != nil {
		return host.Reply{}, ctx.Err()
	}
	out, code := f.answer(dir, args, call)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lose != "" && strings.Contains(call, f.lose) {
		f.lose = ""
		return host.Reply{}, errors.New("no answer")
	}
	if f.drop != nil && f.drop(call) {
		return host.Reply{}, errors.New("no answer")
	}
	return host.Reply{Out: []byte(out), Code: code}, nil
}

func text(v any) (string, int) {
	b, _ := json.Marshal(v)
	return string(b), 0
}

func (f *fake) answer(dir string, args []string, call string) (string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	is := func(words string) bool { return strings.HasPrefix(call+" ", words+" ") }
	id := ""
	if i := slices.Index(args, "--id"); i >= 0 {
		id = args[i+1]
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
		list, pull := []object{}, []object{}
		if f.fault == "pull zone" {
			pull = append(pull, object{"Id": 1})
		}
		for id, name := range f.zones {
			n, _ := strconv.Atoi(id)
			list = append(list, object{"Id": n, "Name": name, "Region": base.Place(f.places[name]).Code(), "PullZones": pull, "Password": hunter})
		}
		return text(list)
	case is("storage zones create"):
		i := slices.Index(args, "--region")
		if i < 0 || !strings.Contains(call, " --tier ssd ") {
			return hunter, 1
		}
		if f.places[args[3]] = args[i+1]; f.fault == "zone elsewhere" {
			f.places[args[3]] = "XX"
		}
		f.number++
		f.zones[strconv.Itoa(5000+f.number)] = args[3]
		return hunter, 0
	case is("storage zones credentials"):
		s, place := host.Recorded, base.Place(f.places[f.zones[args[3]]])
		os.WriteFile(filepath.Join(dir, ".env"), fmt.Appendf(nil, "%s=%s\n%s=%s\n%s=https://%s\n%s=%s\n",
			s.Bucket, f.zones[args[3]], s.Secret, fakeKey, s.Endpoint, place.S3Host()+f.port, s.Region, place.S3Region()), 0o600)
		return fakeKey, 0
	case is("storage zones delete"):
		if f.fault != "zone stays" {
			delete(f.zones, args[3])
		}
		return "", 0
	case is("apps deploy"):
		return f.deploy(dir)
	case is("api GET") && strings.Contains(args[2], "/logs?"):
		return f.search(args[2])
	case is("api GET"):
		id := strings.TrimPrefix(args[2], "/mc/apps/")
		for _, a := range f.apps {
			if a.id == id {
				return text(object{"id": a.id, "name": a.name, "env": hunter})
			}
		}
		title := "Not Found"
		if f.fault == "other 404" {
			title = hunter
		}
		out, _ := text(object{"error": object{"title": title, "status": 404, "detail": "Application not found", "instance": "/v3/apps/" + id}, "status": 404})
		return out, 1
	case is("apps volumes list"):
		if a == nil {
			return "[]", 0
		}
		attached, instances := 1, []object{{"region": a.region, "status": "attached"}}
		if a.stopped && f.fault != "attached" || a.refuses && f.fault == "no instance" {
			attached, instances = 0, []object{}
		}
		list := []object{}
		for _, v := range a.containers[database].Volumes {
			id := a.volume
			if v.Name != volumeName {
				id = v.Name + "-" + a.id
			}
			instances := instances
			if f.fault == "first volume elsewhere" {
				instances = []object{{"region": "XX", "status": "attached"}}
			}
			if v.Name != volumeName && (f.fault == "volume elsewhere" && a.refuses || f.fault == "second volume elsewhere" && !a.refuses) {
				instances = []object{{"region": "XX", "status": "attached"}}
			}
			if a.volume == "" || v.Name == volumeName || f.fault != "no second volume" {
				list = append(list, object{"id": id, "name": v.Name, "size": v.Size, "attachedInstancesCount": attached, "volumeInstances": instances,
					"mounts": []object{{"containerName": database, "mountPath": v.Mount}}})
			}
		}
		return text(list)
	case a == nil || a.name == "production-app":
		return hunter, 1
	case is("apps endpoints list"):
		if f.fault == "public" {
			return `[{"id":"e1"}]`, 0
		}
		if c, ok := a.containers[receiver]; ok {
			return text([]object{{"id": "e1", "container": receiver, "type": c.Endpoints[0]["type"], "host": f.host, "ssl": false, "ports": "443→8080"}})
		}
		return "[]", 0
	case is("apps show"):
		status, instances, containers := "active", []object{}, []object{}
		if a.stopped {
			status = "inactive"
		} else {
			if a.refuses && f.fault != "ready after the refusal" {
				status = "progressing"
			}
			for range a.containers {
				if a.refuses && f.fault == "no instance" {
					break
				}
				instances = append(instances, object{"podId": a.pod()})
			}
		}
		for name, c := range a.containers {
			_, digest, _ := strings.Cut(c.Image, "@")
			containers = append(containers, object{"name": name, "image": platform.Shown(c.Image), "imageDigest": digest, "imageRegistryId": c.Registry, "env": hunter})
		}
		pods := []object{}
		if len(instances) > 0 {
			pods = append(pods, object{"name": a.pod()})
		}
		allowed, runs := []string{a.region}, a.region
		switch {
		case f.fault == "allowed elsewhere" && a.volume == "":
			allowed = append(allowed, "XX")
		case f.fault == "runs elsewhere" && a.volume == "":
			runs = "XX"
		}
		return text(object{"id": a.id, "name": a.name, "status": status, "containerInstances": instances, "containerTemplates": containers,
			"regionSettings": object{"allowedRegionIds": allowed, "requiredRegionIds": []string{a.region}},
			"overview":       object{"regions": []object{{"region": runs, "pods": pods}}}})
	case is("apps undeploy"):
		if !a.stopped {
			a.say("INFO MP215")
		}
		a.stopped = true
		if f.stopped != nil {
			f.stopped(a)
		}
		return hunter, 0
	case is("apps delete"):
		if f.fault != "app stays" {
			f.apps = slices.DeleteFunc(f.apps, func(x *fakeApp) bool { return x == a })
		}
		return hunter, 0
	case is("apps console"):
		i := slices.Index(args, "--")
		if a.stopped || args[slices.Index(args, "--pod")+1] != a.pod() || i < 0 || len(args) != i+4 {
			return hunter, 1
		}
		container, script, run := args[slices.Index(args, "--container")+1], args[i+3], f.inside
		if len(script)+3*strings.Count(script, "'") >= 4096 { // See maxCommand.
			return "", 1
		}
		if f.exec != nil { // It can need minutes, and other commands run beside it.
			run = func(a *fakeApp, container, script string) (string, int) {
				f.mu.Unlock()
				defer f.mu.Lock()
				return f.exec(a, container, script)
			}
		}
		out, code := run(a, container, script)
		return strings.ReplaceAll(strings.ReplaceAll(out, "\r", ""), "\n", "\r\n"), code
	}
	return hunter, 1
}

func (a *fakeApp) pod() string { return fmt.Sprintf("pod-%s-%d", a.id, a.starts) }

func (f *fake) deploy(dir string) (string, int) {
	link := filepath.Join(dir, ".bunny", "app.json")
	var file struct {
		App struct {
			Name       string
			Regions    []string
			Containers map[string]fakeContainer
		}
	}
	settings, _ := os.ReadFile(filepath.Join(dir, "bunny.jsonc"))
	if json.Unmarshal(settings, &file, json.MatchCaseInsensitiveNames(true)) != nil {
		return hunter, 1
	}
	f.regions = append(f.regions, file.App.Regions...)
	if id, err := os.ReadFile(link); err == nil && f.fault != "second app" {
		var saved struct{ Containers map[string]fakeContainer }
		json.Unmarshal(id, &saved, json.MatchCaseInsensitiveNames(true))
		for _, a := range f.apps {
			if strings.Contains(string(id), `"`+a.id+`"`) {
				a.stopped = false
				a.starts++
				a.write("2026-12-25 10:00:00.000 UTC [7] FATAL:  the database system is starting up")
				a.say("INFO MP201")
				for name, c := range file.App.Containers { // The settings in env never change.
					old := a.containers[name]
					if old.Image != c.Image {
						a.say("INFO MP217")
					}
					old.Image, old.Registry = c.Image, saved.Containers[name].Registry // Not the one of bunny.jsonc.
					a.containers[name] = old
				}
				if f.fault == "new volume" {
					a.volume += "x"
				}
				if f.fault == "lost rows" {
					a.rows--
				}
				if f.started != nil {
					f.started(a)
				}
				return hunter, 0
			}
		}
	}
	env, _ := os.ReadFile(filepath.Join(dir, ".env"))
	f.number++
	a := &fakeApp{id: fmt.Sprintf("SIM%d", f.number), name: file.App.Name, region: file.App.Regions[0], containers: file.App.Containers, secrets: map[string]string{}, starts: 1}
	db, ok := a.containers[database]
	if slices.ContainsFunc(db.Volumes, func(v fakeVolume) bool { return v.Name == volumeName }) {
		a.volume = "volume-" + a.id
		if f.fault == "warning with a volume" {
			a.say("WARNING MP206")
		} else if f.fault == "volume not clear" {
			a.say("WARNING MP223")
		}
	} else if len(db.Volumes) > 0 && f.fault != "start in spite of the folder" {
		a.refuses = true
	} else if ok && f.fault != "no warning" && f.fault != "start in spite of the folder" {
		// A look can begin before a line is visible. So a fault writes only one forbidden code.
		a.say("WARNING MP206")
	}
	if len(db.Volumes) > 1 && f.fault == "two volumes refused" {
		a.refuses = true
	}
	if a.refuses {
		if f.fault == "database before the refusal" {
			a.say("INFO MP202")
		} else if f.fault == "warning before the refusal" {
			a.say("WARNING MP206")
		}
		a.say("REFUSED MP207")
		a.write("[magic] Next: Move the volume to /var/lib/postgresql.")
		if f.fault != "no folder" {
			a.write("[magic] - The volume is at " + cmp.Or(map[string]string{"different folder": "/other"}[f.fault], otherFolder) + ".")
		}
	} else if a.volume != "" || f.fault != "no start" {
		a.say("INFO MP201")
	}
	for line := range strings.Lines(string(env)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		a.secrets[name] = value
	}
	for name, c := range a.containers {
		for k, v := range c.Env {
			if s, ok := a.secrets[v]; ok {
				a.containers[name].Env[k] = s
			}
		}
	}
	f.apps = append(f.apps, a)
	if strings.Contains(strings.Join(a.containers[database].Command, " "), "hosts=closed") {
		a.closed = true
		f.does(a, "runs MP305:start_waits")
	}
	if f.started != nil {
		f.started(a)
	}
	if f.fault != "no link" {
		saved := map[string]any{}
		for name, c := range a.containers {
			saved[name] = object{"id": a.id + "-" + name, "registry": c.Registry}
		}
		text, _ := json.Marshal(object{"id": a.id, "containers": saved})
		os.Mkdir(filepath.Dir(link), 0o700)
		os.WriteFile(link, text, 0o600)
	}
	return hunter, 0
}

var wrote = regexp.MustCompile(`md5\('([0-9a-f]{8}):' .*generate_series\(([0-9]+), ([0-9]+)\)`)

// search is the log of an app.
func (f *fake) search(path string) (string, int) {
	u, _ := url.Parse(path)
	q, id := u.Query(), strings.Split(u.Path, "/")[3]
	i := slices.IndexFunc(f.apps, func(a *fakeApp) bool { return a.id == id })
	if i < 0 || f.fault == "no log" {
		return hunter, 1
	}
	log := f.apps[i].log
	if f.log != nil {
		log = f.log(f.apps[i])
	}
	items := []object{}
	for _, l := range log {
		at, line := l["time"].(time.Time).Format(logTime), l["log"].(string)
		if strings.Contains(line, q.Get("search")) && at >= q.Get("from") && at < q.Get("to") {
			items = append(items, object{"timestamp": l["time"], "message": l})
		}
	}
	return text(object{"items": items})
}

// event reaches the receiver.
func (f *fake) event(name, code string) {
	for _, a := range f.apps {
		if a.containers[receiver].Image != "" {
			f.number++
			now := time.Now().UTC().Format(time.RFC3339)
			body := `{"message":"simulated"}`
			if f.fault == "secret in an event" {
				body = `{"message":"` + a.containers[receiver].Env["HOOK_PATH"] + `"}`
			}
			a.events = append(a.events, fmt.Sprintf("%s %s SIMULATED%d %s %s %x\n", name, code, f.number, now, now, body))
		}
	}
}

var (
	encoded = regexp.MustCompile(`^.*echo ([A-Za-z0-9+/=]+) \| base64 -d \| gzip -d`)
	batched = regexp.MustCompile(`generate_series\(([0-9]+)::bigint, ([0-9]+)\) n order`)
)

// scripts knows the scripts of the package scale.
func (f *fake) scripts(a *fakeApp, script string) string {
	const at = "2026-12-25T10:00:00.000Z"
	if strings.Contains(script, "drop schema") {
		a.orders = 0
		return "began=" + at + "\nended=" + at + "\ncomplete=yes\n"
	}
	switch names := question.FindAllStringSubmatch(script, -1); {
	case len(names) > 0:
		out := ""
		for _, m := range names {
			out += fmt.Sprintf("answer=%s=%v\n", m[1], m[1] != "vector" || f.fault != "wrong answer")
		}
		return out
	case strings.Contains(script, "'available='"):
		return fmt.Sprintf("available=%d\n", len(check.ExtensionNames()))
	case strings.Contains(script, "commit;"):
		a.installed += script
		return ""
	case strings.Contains(script, "'installed='"):
		_, list, _ := strings.Cut(script, " in (")
		names := strings.Split(list, ", ")
		if first := strings.Trim(names[0], "'"); !strings.Contains(a.installed, "exists "+first) {
			return "installed=0\n"
		}
		return fmt.Sprintf("installed=%d\n", len(names))
	}
	if m := batched.FindStringSubmatch(script); m != nil {
		f.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		f.mu.Lock()
		first, _ := strconv.ParseInt(m[1], 10, 64)
		last, _ := strconv.ParseInt(m[2], 10, 64)
		out := ""
		for n := first; n <= last; n++ {
			out += fmt.Sprintf("confirmed=%d\n", n)
		}
		a.orders = last
		return out
	}
	first := 1
	if f.fault == "lost order" {
		first = 2
	}
	return fmt.Sprintf("began=%s\nserver=1|7400|x\nusage=1 2 3\noutside=0\nindexes=7 0\norders=%d-%d\nwrong=0 0\nended=%[1]s\ncomplete=yes\n", at, first, a.orders)
}

var (
	phaseOf  = regexp.MustCompile(`: >/tmp/log; echo ([a-z-]+) >/tmp/phase`)
	question = regexp.MustCompile(`'answer=([^=]+)=`)
	anyCode  = regexp.MustCompile(`MP[0-9]{3}`)
)

// prints tells if the script has the complete name, and not only as the end of a longer one.
func prints(script, name string) bool {
	parts := strings.Split(script, name)
	return slices.ContainsFunc(parts[:len(parts)-1], func(before string) bool {
		if before == "" || strings.HasSuffix(before, `\n`) {
			return true
		}
		last := rune(before[len(before)-1])
		return last != '_' && !unicode.IsLetter(last) && !unicode.IsDigit(last)
	})
}

// A script makes the end of the names seen_CODE and port_NUMBER.
var value = regexp.MustCompile(`(?m)^(seen_|port_|[a-z0-9_]+=).*\n`)

// printed drops each value that the script does not print, so the stand-in cannot give it.
func printed(script, out string) string {
	return value.ReplaceAllStringFunc(out, func(line string) string {
		if !prints(script, value.FindStringSubmatch(line)[1]) {
			return ""
		}
		return line
	})
}

// inside knows only the scripts of the tracks.
func (f *fake) inside(a *fakeApp, container, script string) (string, int) {
	out, code := "", 0
	is := func(s string) bool { return strings.Contains(script, s) }
	if m := encoded.FindStringSubmatch(script); m != nil {
		b, _ := base64.StdEncoding.DecodeString(m[1])
		z, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return hunter, 1
		}
		b, _ = io.ReadAll(z)
		return fmt.Sprintf("%s\n%s@reliability exit=0\n", begin, f.scripts(a, string(b))), 0
	}
	switch m := wrote.FindStringSubmatch(script); {
	case phaseOf.MatchString(script):
		a.phase = phaseOf.FindStringSubmatch(script)[1]
		if phases[a.phase] == "" {
			return hunter, 1
		}
		if a.seen = ""; strings.HasPrefix(a.phase, "no-") || a.phase == "own-names" {
			a.rows = 0
		}
		f.does(a, phases[a.phase])
		out = "phase=" + a.phase + "\n"
	case is("echo code=runs"):
		out = "code=" + cmp.Or(a.code, runs) + "\n"
		for _, m := range anyCode.FindAllString(script, -1) {
			if strings.Contains(a.seen, m) && !strings.Contains(out, strings.ToLower(m)) {
				out += "seen_" + strings.ToLower(m) + "=yes\n"
			}
		}
	case is(breakScript):
		f.does(a, "1 MP408:restore_failed")
		out = "broken=yes\n"
	case is(haltScript):
		f.does(a, "0 MP412:restore_stopped")
		out = "asked=yes\n"
	case is(stopScript):
		if a.code == runs {
			a.code = "0"
		}
		out = "asked=yes\n"
	case is(crashScript):
		f.does(a, "1 MP212:database_stopped")
		out = "crashed=yes\n"
	case is("filler; fi"):
		a.say("WARNING MP316")
		if f.fault == "two warnings" {
			a.say("WARNING MP316")
		}
		f.does(a, "runs MP316:volume_almost_full MP314:changes_dropped")
		out = "total_mb=973\nfree_mb=182\n"
	case is(intervalScript):
		out = cmp.Or(map[string]string{"slow interval": "interval=30\n"}[f.fault], "interval=5\n")
	case is(orderScript):
		out = cmp.Or(map[string]string{"open order": "database=open\n"}[f.fault], "database=closed\n")
	case is(freeScript):
		out = "filler=gone\n"
	case is(loadScript):
		out = "load=90\n"
	case is(wrongPair):
		f.does(a, "runs MP607:certificate_failed MP606:outside_closed")
		out = "pair=wrong\n"
	case is(rightPair):
		f.does(a, "runs MP608:certificate_new")
		out = "pair=right\n"
	case is(generatedScript):
		out = cmp.Or(map[string]string{"open password": "login=good\nwrong=open\n"}[f.fault], "login=good\nwrong=denied\n")
	case is(namesScript):
		out = "user=shop\ndatabase=orders\n"
	case is(normalScript):
		out = "port_5432=19\nport_5433=18\nport_5434=19\n"
	case is(textScript):
		out = "words=1000\n"
	case is(shapeScript):
		out = cmp.Or(map[string]string{"new files": "segment_mb=1\nwork_mem=9MB\nindexes=5\nfound=1\n"}[f.fault], "segment_mb=16\nwork_mem=9MB\nindexes=5\nfound=1\n")
	case is(makeShop):
		out = "made=yes\n"
	case is(importShop):
		out = "imported=yes\n"
	case is(exportShop):
		out = "exported=yes\n"
	case is(sumSQL):
		out = "sum=0123abcd\n"
		if f.fault == "different copy" && is(normal19) {
			out = "sum=0123abce\n"
		}
	case is(lowScript):
		out = "low=yes\n"
	case is(eventsScript):
		out = strings.Join(a.events, "")
	case is("test webhook"):
		if f.fault != "no webhook" {
			f.event("webhook_test", "MP701")
		}
	case is(sampleScript):
		out = fmt.Sprintf("waiting=1\noldest_waiting_seconds=7\ndatabase_bytes=2000\nvolume_used_bytes=3000\nvolume_size_bytes=4000\nvolume_files=5\n"+
			"memory_bytes=1000\nmemory_programs_bytes=900\ncontainer_started=%d\npostgres_started=%[1]d\n", 1000+a.starts)
	case is(archiveScript): // Also a part of sampleScript.
		out = "waiting=0\noldest_waiting_seconds=0\n"
	case is(storedScript):
		out = "s3_bytes=4096\ns3_files=3\n"
	case m != nil:
		a.run = m[1]
		if from, _ := strconv.Atoi(m[2]); from == a.rows+1 {
			a.rows, _ = strconv.Atoi(m[3])
		}
		out = "written=" + m[3] + "\n"
	case is(readyScript):
		out = "ready=42\n"
	case is(factsScript):
		out = fmt.Sprintf("system_id=7400\nstarted=%d\nrows=%d\nsum=%s\n", 1000+a.starts, a.rows, sum(a.run, a.rows))
	case is(identityScript): // Also a part of factsScript.
		out = "system_id=7400\n"
	case is(restartScript):
		if f.fault != "no restart" {
			a.starts++
		}
		return "", 137 // The connection ends with the container.
	case is(refuseScript):
		out = cmp.Or(map[string]string{"no refusal": "refusal=none\ncode=0\n"}[f.fault], "refusal=MP208\ncode=1\n")
	case is("/dev/tcp/" + f.s3Host()):
		out = "s3=open\n"
		if a.closed {
			out = "s3=closed\n"
		}
	case is("hosts=closed"):
		a.closed, a.looks = f.fault != "hosts", 0
		a.write("[magic] WARNING MP311: Some changes wait too long for S3.")
		if f.fault == "error in the log" {
			a.write("2026-12-25 10:00:00.000 UTC [7] ERROR:  simulated")
		} else if f.fault == "secret in the log" {
			a.write("ERROR " + a.secrets["SECRET_S3_SECRET_KEY"])
		}
		out = "hosts=closed\n"
	case is("hosts=normal"):
		if a.closed && f.fault != "no arrival" {
			f.event("changes_arrive", "MP312")
		}
		if a.closed && a.phase == "" && a.code == runs && !strings.Contains(a.seen, starts) {
			f.does(a, "runs MP201:database_ready")
		}
		a.closed, out = false, "hosts=normal\n"
	case is("pg_switch_wal"):
		out = "wal=000000010000000000000005\nswitched=true\n"
		if f.fault != "no wait" {
			f.event("changes_wait", "MP311")
		}
		if strings.Contains(a.seen, "MP314") && !a.closed {
			f.does(a, "runs MP313:changes_missing MP308:backup_done MP315:gap_closed")
		}
	case is("last_archived_wal"):
		out = "archived=000000010000000000000005\n"
		if a.closed || f.fault == "no archive" {
			out = "archived=000000010000000000000004\n"
		}
	case is(backupScript):
		if a.backup = true; a.closed {
			f.event("backup_failed", "MP309")
		}
	case is(statusScript):
		out = "Protection    Protected.\nLast backup   20261225-100000F, from 2026-12-25T10:00:00Z\n"
		if a.backup {
			out += "Your request  done at 2026-12-25T10:01:00Z: 20261225-100100F\n"
		}
		if a.looks++; a.closed && a.looks > 2 {
			out += "Changes       2 files wait too long for S3, the oldest since 2026-12-25T10:00:00Z\n"
		} else {
			out += "Changes       0 files wait for S3\n"
		}
		out += cmp.Or(map[string]string{"gap": "Gaps          closed. You cannot restore a moment inside a gap.\n"}[f.fault], "Gaps          none\n")
	case is("login=denied"):
		out = cmp.Or(map[string]string{"open login": "login=open\n"}[f.fault], "login=denied\n")
	case is(goodLogin):
		if container != client {
			return hunter, 1
		}
		out = "system_id=7400\n"
	case is(addressScript):
		out = cmp.Or(map[string]string{"open address": "address=open\n"}[f.fault], "address=closed\n")
	default:
		out, code = hunter+"\n", 1
	}
	return fmt.Sprintf("login text\n%s\n%s@reliability exit=%d\n", begin, printed(script, out), code), code
}
