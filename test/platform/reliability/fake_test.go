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

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
)

const (
	hunter  = "hunter2-SIMULATED"
	fakeKey = "SIMULATED-write-password"
)

type fakeApp struct {
	id, name, volume string
	containers       map[string]fakeContainer
	secrets          map[string]string
	stopped          bool
	starts           int

	rows, late, looks int
	run               string
	closed, backup    bool

	orders int64
	events []string // the list of the receiver
	log    []object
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
	Volumes         []struct {
		Name string
		Size int
	}
}

// fake is bunny.net in memory. The recorded forms are the ones of the package host.
// It proves nothing about the platform.
type fake struct {
	mu       sync.Mutex
	apps     []*fakeApp
	zones    map[string]string
	number   int
	calls    []string
	endpoint string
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
	return &fake{apps: []*fakeApp{{id: "foreign1", name: "production-app"}}, zones: map[string]string{"11": "production-zone"}, endpoint: s3Host, host: "mc-simulated.bunny.example"}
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
			list = append(list, object{"Id": n, "Name": name, "Region": region, "PullZones": pull, "Password": hunter})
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
		if a == nil || a.volume == "" {
			return "[]", 0
		}
		attached, instances := 1, []object{{"region": region, "status": "attached"}}
		if a.stopped && f.fault != "attached" {
			attached, instances = 0, []object{}
		}
		return text([]object{{"id": a.volume, "name": volumeName, "size": a.containers[database].Volumes[0].Size, "attachedInstancesCount": attached, "volumeInstances": instances}})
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
			for range a.containers {
				instances = append(instances, object{"podId": a.pod()})
			}
		}
		for name, c := range a.containers {
			_, digest, _ := strings.Cut(c.Image, "@")
			containers = append(containers, object{"name": name, "imageDigest": digest, "imageRegistryId": c.Registry, "env": hunter})
		}
		return text(object{"id": a.id, "name": a.name, "status": status, "containerInstances": instances, "containerTemplates": containers})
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
	link := filepath.Join(dir, ".bunny")
	if id, err := os.ReadFile(link); err == nil && f.fault != "second app" {
		for _, a := range f.apps {
			if strings.Contains(string(id), `"`+a.id+`"`) {
				a.stopped = false
				a.starts++
				a.write("2026-12-25 10:00:00.000 UTC [7] FATAL:  the database system is starting up")
				a.say("INFO MP201")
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
	var file struct {
		App struct {
			Name       string
			Containers map[string]fakeContainer
		}
	}
	settings, _ := os.ReadFile(filepath.Join(dir, "bunny.jsonc"))
	env, _ := os.ReadFile(filepath.Join(dir, ".env"))
	if json.Unmarshal(settings, &file, json.MatchCaseInsensitiveNames(true)) != nil {
		return hunter, 1
	}
	f.number++
	a := &fakeApp{id: fmt.Sprintf("SIM%d", f.number), name: file.App.Name, containers: file.App.Containers, secrets: map[string]string{}, starts: 1}
	if db, ok := a.containers[database]; ok && len(db.Volumes) > 0 {
		a.volume = "volume-" + a.id
		if f.fault == "warning with a volume" {
			a.say("WARNING MP206")
		} else if f.fault == "volume not clear" {
			a.say("WARNING MP223")
		}
	} else if ok && f.fault != "no warning" {
		a.say("WARNING MP206")
	}
	if a.volume != "" || f.fault != "no start" {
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
	if f.started != nil {
		f.started(a)
	}
	if f.fault != "no link" {
		os.WriteFile(link, []byte(`{"app":"`+a.id+`"}`), 0o600)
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
	case is(eventsScript):
		out = strings.Join(a.events, "")
	case is("test webhook"):
		if f.fault != "no webhook" {
			f.event("webhook_test", "MP701")
		}
	case is(sampleScript):
		out = fmt.Sprintf("waiting=1\noldest_waiting_seconds=7\nmemory_bytes=1000\npostgres_started=%d\n", 1000+a.starts)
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
	case is("/dev/tcp/" + s3Host):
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
		a.closed, out = false, "hosts=normal\n"
	case is("pg_switch_wal"):
		out = "wal=000000010000000000000005\nswitched=true\n"
		if f.fault != "no wait" {
			f.event("changes_wait", "MP311")
		}
	case is("last_archived_wal"):
		out = "archived=000000010000000000000005\n"
		if a.closed || f.fault == "no archive" {
			out = "archived=000000010000000000000004\n"
		}
	case is(backupScript):
		a.backup = true
	case is(statusScript):
		out = "Last backup   20261225-100000F, from 2026-12-25T10:00:00Z\n"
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
	return fmt.Sprintf("login text\n%s\n%s@reliability exit=%d\n", begin, out, code), code
}
