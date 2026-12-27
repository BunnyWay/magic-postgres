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

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/crash"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/facts"
)

const (
	hunter  = "hunter2-SIMULATED"
	fakeKey = "SIMULATED-write-password"
)

type object = map[string]any

type fakeApp struct {
	id, name, volume, image, registry string
	region                            string
	starts, rows                      int
	run                               string
	stopped                           bool
	old                               int // This many looks still reach the old container.
	before                            string
	app                               string // The image of the app in the same pod.
	wal, asked                        int
	pods                              int      // A restart of the container keeps the pod.
	lines                             []object // The log.
	crashed                           bool     // The main program is frozen, and Postgres is dead.
	marked, closed                    bool     // The mark for an outage on the volume, and S3 in this container.
	waits                             bool     // The image waits for S3 before it starts Postgres.
}

// fake is bunny.net in memory. It proves nothing about the platform.
type fake struct {
	mu     sync.Mutex
	apps   []*fakeApp
	zones  map[string]string
	number int
	calls  []string
	// regions has the region of each deployment.
	regions []string
	// fault breaks one thing from the deployment number `at` on. lose is a part of a
	// command that works, but has no answer, one time.
	fault, lose string
	at          int
	deploys     int
	hook        func(string)
	// The test with Docker replaces these. started gets the folder of the settings.
	started func(dir string, a *fakeApp)
	exec    func(container, script string) (string, int)
	log     func() []string // The log of each pod.
	// endpoint is the address of S3.
	endpoint string
}

func newFake() *fake {
	return &fake{apps: []*fakeApp{{id: "foreign1", name: "production-app"}}, zones: map[string]string{"11": "production-zone"},
		endpoint: "de-s3.storage.bunnycdn.com"}
}

func (f *fake) broken(fault string) bool { return f.fault == fault && f.deploys >= f.at }

func (f *fake) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	call := strings.Join(args, " ")
	if f.hook != nil {
		f.hook(call)
	}
	if ctx.Err() != nil {
		return base.Reply{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	out, code := f.answer(dir, args, call)
	if f.lose != "" && strings.Contains(call, f.lose) {
		f.lose = ""
		return base.Reply{}, errors.New("no answer")
	}
	return base.Reply{Out: []byte(out), Code: code}, nil
}

func text(v any) (string, int) {
	b, _ := json.Marshal(v)
	return string(b), 0
}

func (a *fakeApp) pod() string { return fmt.Sprintf("pod-%s-%d", a.id, a.pods) }

// line writes into the log, in the form of a real answer.
func (a *fakeApp) line(pod int, text string) object {
	when := fakeStart.Add(time.Duration(a.starts) * time.Minute)
	return object{"timestamp": when.Add(12 * time.Second), "labels": object{"pod": fmt.Sprintf("pod-%s-%d", a.id, pod)},
		"message": object{"log": text + "\r\n", "time": when.Add(11 * time.Second)}}
}

func (a *fakeApp) say(text string) { a.lines = append(a.lines, a.line(a.pods, text)) }

// start is each start of the container, in a new pod or in the same one.
func (f *fake) start(a *fakeApp) {
	a.starts++
	if a.crashed {
		a.say("LOG:  database system was not properly shut down; automatic recovery in progress")
	}
	if a.starts > 1 && f.fault == "refused start" {
		a.say("[magic] REFUSED MP208: A different container uses the volume.")
	}
	a.crashed, a.closed, a.waits = false, a.marked && !f.broken("open again"), a.marked
	if !a.waits {
		a.say("[magic] INFO MP201: The database accepts connections.")
	} else if !f.broken("no wait") {
		a.say("[magic] WARNING MP305: S3 does not answer.")
	}
}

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
			list = append(list, object{"Id": n, "Name": name, "Region": "DE", "PullZones": []object{}, "Password": hunter})
		}
		return text(list)
	case is("storage zones create"):
		if !strings.Contains(call, " --region DE --tier ssd ") { // Also for apps in a different region.
			return hunter, 1
		}
		f.number++
		f.zones[strconv.Itoa(5000+f.number)] = args[3]
		return hunter, 0
	case is("storage zones credentials"):
		s := base.Recorded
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
			"volumeInstances": []object{{"region": a.region, "status": "attached"}}}}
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
		templates := []object{{"name": database, "image": platform.Shown(a.image), "imageDigest": digest, "imageRegistryId": a.registry, "env": hunter}}
		if _, digest, _ := strings.Cut(a.app, "@"); a.app != "" {
			templates = append(templates, object{"name": client, "image": platform.Shown(a.app), "imageDigest": digest, "imageRegistryId": "7", "env": hunter})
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
	case is("apps console"):
		if args[slices.Index(args, "--pod")+1] != a.pod() {
			return hunter, 1
		}
		if f.exec != nil {
			return f.exec(args[slices.Index(args, "--container")+1], args[len(args)-1])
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
			Regions    []string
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
	f.regions = append(f.regions, file.App.Regions...)
	f.deploys++
	db := file.App.Containers[database]
	link := filepath.Join(dir, ".bunny", "app.json")
	saved, _ := os.ReadFile(link)
	var linked struct {
		Containers map[string]struct{ Registry string }
	}
	json.Unmarshal(saved, &linked, json.MatchCaseInsensitiveNames(true))
	for _, a := range f.apps {
		if !strings.Contains(string(saved), `"`+a.id+`"`) || f.broken("second app") {
			continue
		}
		if !strings.Contains(string(saved), `-1izd"`) || !strings.Contains(string(saved), `"profile"`) {
			return hunter, 1 // The tool must keep the other fields.
		}
		if f.broken("no effect") {
			return hunter, 0
		}
		a.before, a.image, a.old = a.image, db.Image, 2
		// Like the CLI, it reads the registry of an existing container only here.
		if r := linked.Containers[database].Registry; r != "" {
			a.registry = r
		}
		if !a.crashed {
			a.say("[magic] INFO MP215: The database stopped cleanly.")
		}
		a.pods++
		f.start(a)
		if f.broken("new volume") {
			a.volume += "x"
		}
		if f.broken("lost rows") {
			a.rows--
		}
		if f.broken("other registry") {
			a.registry = "8"
		}
		if f.started != nil {
			f.started(dir, a)
		}
		return hunter, 0
	}
	f.number++
	a := &fakeApp{id: fmt.Sprintf("SIM%d", f.number), name: file.App.Name, region: file.App.Regions[0], image: db.Image, registry: db.Registry, pods: 1, app: file.App.Containers[client].Image}
	a.volume = "volume-" + a.id
	f.start(a)
	f.apps = append(f.apps, a)
	if f.fault != "no link" {
		os.Mkdir(filepath.Dir(link), 0o700)
		os.WriteFile(link, []byte(`{"id":"`+a.id+`","profile":"SIMULATED","containers":{"db":{"id":"`+a.id+`-1izd"}}}`), 0o600)
	}
	if f.started != nil {
		f.started(dir, a)
	}
	return hunter, 0
}

// fakeStart is the time of the start number 0. Each next one is a minute later.
var fakeStart = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

// logs answers with the form of a real answer.
func (f *fake) logs(a *fakeApp, path string) (string, int) {
	switch f.fault {
	case "log form":
		return "<html>" + hunter, 0
	case "log error":
		return hunter, 1
	case "log silent":
		return "[]", 0
	}
	list, all := []object{a.line(1, "password "+hunter)}, a.lines
	if f.log != nil {
		all = nil
		for i, pod := range f.log() {
			for l := range strings.Lines(pod) {
				all = append(all, a.line(i+1, l))
			}
		}
	}
	word, _, _ := strings.Cut(path[strings.Index(path, "=")+1:], "&")
	for _, l := range all {
		if strings.Contains(l["message"].(object)["log"].(string), word) {
			list = append(list, l)
		}
	}
	return text(object{"items": list})
}

var wrote = regexp.MustCompile(`md5\('([0-9a-f]{8}):' .*generate_series\(([0-9]+), ([0-9]+)\)`)

// backups answers the scripts of the package reliability, which have other marks.
func (f *fake) backups(a *fakeApp, script string) (string, int) {
	out, stopped := "", f.broken("backups stop")
	switch is := func(s string) bool { return strings.Contains(script, s) }; {
	case is("test-s3-is-closed"):
		a.marked = is("touch /")
	case is("hosts=closed"), is("hosts=normal"):
		a.closed = is("hosts=closed")
		if a.waits && !a.closed {
			a.waits = false
			a.say("[magic] INFO MP201: The database accepts connections.")
		}
	case is("/dev/tcp/"):
		out = map[bool]string{true: "s3=closed\n", false: "s3=open\n"}[a.closed]
	case a.crashed, a.waits:
		return hunter, 1
	case is("repo-ls"):
		out = "expected=3\nin_s3=" + map[bool]string{true: "2\n", false: "3\n"}[f.broken("file missing")]
	case is("pg_current_wal_insert_lsn"):
		out = fmt.Sprintf("wal=%024X\n", a.wal)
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
		out += "Changes       " + map[bool]string{true: "5 files wait too long for S3", false: "0 files wait for S3"}[a.closed] + "\nGaps          " + pick("gap", "closed. You cannot restore a moment inside a gap.", "none") + "\n"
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
	case strings.Contains(script, "kill -STOP"):
		a.crashed = !f.broken("no crash")
		out = "killed=yes\n"
	case strings.Contains(script, crash.EndScript):
		out = "cluster=in_production\nsupervisor=" + map[bool]string{true: "T\nalive=0\n", false: "S\nalive=9\n"}[a.crashed]
	case strings.Contains(script, crash.RestartScript):
		if f.broken("no new start") {
			a.crashed = false
			break
		}
		if f.start(a); f.broken("lost in the crash") {
			a.rows--
		}
	case strings.Contains(script, "/tmp/confirmed"):
		out = "confirmed=7\nlast=1766743200000000\nsum=" + contentOf("7 rows") + "\n"
	case a.crashed, a.waits:
		return fmt.Sprintf("%s\n%s\n@update exit=1\n", begin, hunter), 1
	case strings.Contains(script, "'kept='"):
		kept, rows := 7, "7 rows"
		if f.broken("lost confirmed row") {
			kept, rows = 6, "6 rows"
		}
		if f.broken("other row for a lost one") {
			rows = "6 rows and a different one"
		}
		out = fmt.Sprintf("kept=%d\nsum=%s\n", kept, contentOf(rows))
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
		for _, name := range facts.Extensions {
			out += name + "=" + pick("extension version", "2.0", "1.0") + "\n"
		}
		for name, answer := range facts.Answers {
			out += name + "=" + cmp.Or(pick("extension answer", "1", ""), answer) + "\n"
		}
		out += "indexes=170\n"
	default:
		return fmt.Sprintf("%s\n%s\n@update exit=1\n", begin, hunter), 1
	}
	return fmt.Sprintf("login text\n%s\n%s@update exit=0\n", begin, out), 0
}
