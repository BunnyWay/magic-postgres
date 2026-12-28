package recoveryguard

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
)

const (
	hunter  = "hunter2-SIMULATED"
	fakeKey = "SIMULATED-write-password"
)

type object = map[string]any

type fakeContainer struct {
	Image, Registry string
	Command         []string
	Env             map[string]string
}

type fakeApp struct {
	id, name, volume string
	region           string
	db               fakeContainer
	stopped, closed  bool
	entries, tickets int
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
	// place is the region of the zone of the run. Without a value, it is the one of an old run.
	place base.Place
	// port is the one of an S3 stand-in, with ":".
	port string
	// old and new are the numbers of files in the two places in S3.
	old, new int
	// fault breaks one thing. lose is a part of a command that works, but has no
	// answer, one time. hook gets each command before it has an effect.
	fault, lose string
	hook        func(string)
	// The test with the real image replaces these.
	exec             func(a *fakeApp, script string) (string, int)
	started, stopped func(a *fakeApp)
	// logs has the complete log of an app. Without it, a request gets no log.
	logs func(a *fakeApp) string
}

func newFake() *fake {
	return &fake{apps: []*fakeApp{{id: "foreign1", name: "production-app"}}, zones: map[string]string{"11": "production-zone"}}
}

func (f *fake) left() (names []string) {
	for _, a := range f.apps {
		names = append(names, a.name)
	}
	for _, z := range f.zones {
		names = append(names, z)
	}
	slices.Sort(names)
	return names
}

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
		list, pull := []object{}, []object{}
		if f.fault == "pull zone" {
			pull = append(pull, object{"Id": 1})
		}
		for id, name := range f.zones {
			n, _ := strconv.Atoi(id)
			list = append(list, object{"Id": n, "Name": name, "Region": f.place.Code(), "PullZones": pull, "Password": hunter})
		}
		return text(list)
	case is("storage zones create"):
		i := slices.Index(args, "--region")
		if i < 0 || !strings.Contains(call, " --tier ssd ") {
			return hunter, 1
		}
		f.place = base.Place(args[i+1])
		f.number++
		f.zones[strconv.Itoa(5000+f.number)] = args[3]
		return hunter, 0
	case is("storage zones credentials"):
		s := base.Recorded
		os.WriteFile(filepath.Join(dir, ".env"), fmt.Appendf(nil, "%s=%s\n%s=%s\n%s=https://%s\n%s=%s\n",
			s.Bucket, f.zones[args[3]], s.Secret, fakeKey, s.Endpoint, f.place.S3Host()+f.port, s.Region, f.place.S3Region()), 0o600)
		return fakeKey, 0
	case is("storage zones delete"):
		if f.fault != "zone stays" {
			delete(f.zones, args[3])
		}
		return "", 0
	case is("apps deploy"):
		return f.deploy(dir)
	case is("api GET") && a == nil:
		out, _ := text(object{"error": object{"title": "Not Found", "status": 404, "instance": "/v3/apps/" + id}, "status": 404})
		return out, 1
	case is("apps volumes list") && a == nil:
		return "[]", 0
	case a == nil || a.name == "production-app":
		return hunter, 1
	case is("api GET") && strings.Contains(args[2], "/logs?") && f.logs != nil:
		_, word, _ := strings.Cut(args[2], "search=")
		word, _, _ = strings.Cut(word, "&")
		word, _ = url.PathUnescape(word)
		found := []object{}
		for line := range strings.Lines(f.logs(a)) {
			if strings.Contains(line, word) {
				found = append(found, object{"message": line, "secret": hunter})
			}
		}
		return text(object{"items": found[:min(len(found), applog.Limit)]})
	case is("apps env set"), is("apps env remove"), is("apps restart"):
		// The platform gives the volume to a new container.
		f.stopped(a)
		if is("apps env set") {
			a.db.Env[args[3]] = args[4]
		} else if is("apps env remove") {
			delete(a.db.Env, args[3])
		}
		f.started(a)
		return hunter, 0
	case is("api GET"):
		return text(object{"id": a.id, "name": a.name, "env": hunter})
	case is("apps volumes list"):
		attached, instances := 1, []object{{"region": a.region, "status": "attached"}}
		if a.stopped && f.fault != "attached" {
			attached, instances = 0, []object{}
		}
		return text([]object{{"id": a.volume, "name": volumeName, "size": volumeGB, "attachedInstancesCount": attached, "volumeInstances": instances}})
	case is("apps endpoints list"):
		if f.fault == "public" {
			return `[{"id":"e1"}]`, 0
		}
		return "[]", 0
	case is("apps show"):
		status, instances, pods := "active", []object{{"podId": "pod-" + a.id}}, []object{{"name": "pod-" + a.id}}
		if a.stopped {
			status, instances, pods = "inactive", []object{}, []object{}
		}
		_, digest, _ := strings.Cut(a.db.Image, "@")
		return text(object{"id": a.id, "name": a.name, "status": status, "containerInstances": instances,
			"containerTemplates": []object{{"name": database, "image": platform.Shown(a.db.Image), "imageDigest": digest, "imageRegistryId": a.db.Registry, "env": hunter}},
			"regionSettings":     object{"allowedRegionIds": []string{a.region}, "requiredRegionIds": []string{a.region}},
			"overview":           object{"regions": []object{{"region": a.region, "pods": pods}}}})
	case is("apps undeploy"):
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
		if a.stopped || args[slices.Index(args, "--pod")+1] != "pod-"+a.id {
			return hunter, 1
		}
		run := f.exec
		if run == nil {
			run = f.inside
		}
		out, code := run(a, args[len(args)-1])
		return strings.ReplaceAll(strings.ReplaceAll(out, "\r", ""), "\n", "\r\n"), code
	}
	return hunter, 1
}

func (f *fake) deploy(dir string) (string, int) {
	link := filepath.Join(dir, ".bunny", "app.json")
	saved, _ := os.ReadFile(link)
	for _, a := range f.apps {
		if strings.Contains(string(saved), `"`+a.id+`"`) && f.fault != "second app" {
			a.stopped = false
			if f.started != nil {
				f.started(a)
			}
			return hunter, 0
		}
	}
	var file struct {
		App struct {
			Name       string
			Regions    []string
			Containers map[string]fakeContainer
		}
	}
	settings, _ := os.ReadFile(filepath.Join(dir, "bunny.jsonc"))
	secrets, _ := os.ReadFile(filepath.Join(dir, ".env"))
	if json.Unmarshal(settings, &file, json.MatchCaseInsensitiveNames(true)) != nil {
		return hunter, 1
	}
	f.regions = append(f.regions, file.App.Regions...)
	f.number++
	a := &fakeApp{id: fmt.Sprintf("SIM%d", f.number), name: file.App.Name, region: file.App.Regions[0], db: file.App.Containers[database]}
	a.volume = "volume-" + a.id
	if f.fault == "same volume" {
		a.volume = "volume-1"
	}
	for line := range strings.Lines(string(secrets)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		for k, v := range a.db.Env {
			if v == name {
				a.db.Env[k] = value
			}
		}
	}
	f.apps = append(f.apps, a)
	os.Mkdir(filepath.Dir(link), 0o700)
	os.WriteFile(link, []byte(`{"id": "`+a.id+`"}`), 0o600)
	if a.db.Command == nil {
		f.old = 9
	} else if f.fault == "not empty" {
		a.entries = 1
	}
	if f.started != nil {
		f.started(a)
	}
	return hunter, 0
}

// inside knows only the scripts of this package. The form of the outputs is the one of
// the real image: see TestRealImage.
func (f *fake) inside(a *fakeApp, script string) (string, int) {
	is := func(s string) bool { return strings.Contains(script, s) }
	pick := func(fault, bad, good string) string {
		if f.fault == fault {
			return bad
		}
		return good
	}
	out := ""
	switch {
	case is(statusScript):
		out = pick("no backup", "", "Last backup   20261225-100000F, from 2026-12-25T10:00:00Z\n") + "Changes       0 files wait for S3\nGaps          none\n"
	case is(heldScript):
		out = pick("not idle", "held=no\n", "held=yes\n")
	case is("hosts=closed"):
		a.closed, out = true, "hosts=closed\n"
	case is("hosts=normal"):
		a.closed, out = false, "hosts=normal\n"
	case is("repo-ls"):
		if f.fault == "noisy S3" {
			f.old++
		}
		db, ticket := "no", "no"
		if a.entries > 1 {
			db = "yes"
		}
		if a.tickets > 0 {
			ticket = "yes"
		}
		out = fmt.Sprintf("volume=attached\nentries=%d\ndatabase=%s\nticket=%s\nfiles=%d\nsum=s%d.%d\nold_files=%d\nold_sum=s%d\nbackups=1\n",
			a.entries, db, ticket, f.old+f.new, f.old, f.new, f.old, f.old)
	case is("magic-postgres postgres"):
		create := func() string {
			a.entries, f.new = 900, 4
			return "code=0\nended=asked\nopened=yes\nrefused=none\nmessages=MP201.MP202.MP215\npostgres=0\n"
		}
		refuse := func(code string) string {
			return "code=1\nended=itself\nopened=" + pick("port", "yes", "no") + "\nrefused=" + code + "\nmessages=" + code + "\npostgres=" + pick("left process", "1", "0") + "\n"
		}
		switch {
		case is("BACKUP_NAME="):
			if out = create(); f.fault == "blind" {
				f.new = 0
			}
			if f.fault == "old place" {
				f.old++
			}
		case a.closed:
			out = "code=0\nended=asked\nopened=no\nrefused=none\nmessages=MP215.MP305\npostgres=0\n"
			if f.fault == "creates in an outage" {
				out = strings.Replace(create(), "opened=yes", "opened=no", 1)
			}
		case is("S3_SECRET_KEY=not-the-key"):
			out = refuse(pick("wrong reason", "MP401", "MP304"))
		default:
			a.tickets = 1
			switch out = refuse("MP401"); f.fault {
			case "creates":
				create()
			case "writes to S3":
				f.new = 1
			case "changes the backup":
				f.old++
			case "other refusal":
				out = refuse("MP307")
			}
		}
	default:
		return fmt.Sprintf("%s\n%s\n@guard exit=1\n", begin, hunter), 1
	}
	return fmt.Sprintf("login text\n%s\n%s@guard exit=0\n", begin, out), 0
}
