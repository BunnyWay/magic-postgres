// Package standin is the account of the Bunny CLI in memory, for the tests of the live tools.
// It has the recorded forms of the answers, and the common faults. It proves nothing about the
// platform. It knows no test case, and no result that a tool expects.
package standin

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

const (
	// Hunter is a secret in many answers. No tool can show or save it.
	Hunter = "hunter2-SIMULATED"
	// Key is the password of each zone.
	Key = "SIMULATED-write-password"

	profile = "SIMULATED"
)

// Object is a JSON object of an answer.
type Object = map[string]any

// Container is a container in bunny.jsonc.
type Container struct {
	Image, Registry string
	Volumes         []Volume
	Command         []string
	// Env has the names from the file .env. In an App, it has the values.
	Env map[string]string
	// Endpoints are only the plan. App.Endpoints has the answer.
	Endpoints []Object
}

// Volume has an ID only in an App.
type Volume struct {
	ID, Name string
	Size     int
	Mount    string
	// Region is only for a volume that is not in the region of its app.
	Region string
}

// App is one app of the account.
type App struct {
	ID, Name, Region string
	Containers       map[string]Container
	Volumes          []Volume
	// Secrets has the file .env of the first deployment.
	Secrets map[string]string
	// Pods is the number of the present pod. Each deployment, restart, and new setting makes a new one.
	Pods    int
	Stopped bool

	// The tool sets these for an app that is not usual. Status replaces "active". Without a pod, the
	// volumes are free. Allowed has more regions of the settings, and Runs is the region of the pod.
	// Endpoints is the answer for an app with a public name.
	Status    string
	NoPod     bool
	Allowed   []string
	Runs      string
	Endpoints []Object
}

// Pod is the name of the present pod.
func (a *App) Pod() string { return fmt.Sprintf("pod-%s-%d", a.ID, a.Pods) }

func (a *App) runs() bool { return !a.Stopped && !a.NoPod }

// Account is a base.CLI. A tool adds the answers of its containers, and its own faults.
type Account struct {
	// Mu is locked during Deployed, Ended, Console, and Logs. A script that needs time can open it, so
	// that other commands work at the same time.
	Mu sync.Mutex

	number int
	used   map[string]bool // The IDs that were in a command.
	left   map[string]*App // The deleted apps.

	Apps  []*App
	Zones map[string]string // The names by ID.
	// Foreign has the names of the apps and zones that no run can touch.
	Foreign []string
	// Place is the region of all zones. Without a new zone, it is the one of an old run.
	Place base.Place
	// Port is the one of an S3 stand-in, with ":".
	Port string

	// Calls has each command, Regions the region of each deployment, and Deploys their number.
	Calls   []string
	Regions []string
	Deploys int

	// Fault breaks one thing from the deployment number At on. It is a name from Faults, or one
	// that only the tool knows.
	Fault string
	At    int
	// Lose is a part of a command that works, but has no answer, one time.
	Lose string
	// Hook gets each command before it has an effect.
	Hook func(call string)

	// Deployed comes after each deployment. before is the app before a change, or nil for a new
	// app. The tool can change the app, and the files in dir.
	// After a restart, a new setting, or a new endpoint, dir is empty. A new endpoint keeps the pod.
	Deployed func(dir string, a, before *App)
	// Ended comes when the pod of an app ends: at a stop, or before a new pod. It can be nil.
	Ended func(a *App)
	// Console answers a script in a container, and Logs a request for the log.
	Console func(a *App, container, script string) (string, int)
	Logs    func(a *App, path string) (string, int)
}

// New returns an account with one foreign app and one foreign zone.
func New() *Account {
	return &Account{used: map[string]bool{}, left: map[string]*App{},
		Apps: []*App{{ID: "foreign1", Name: "production-app"}}, Zones: map[string]string{"11": "production-zone"},
		Foreign: []string{"production-app", "production-zone"}}
}

// Broken tells if this fault has an effect now.
func (c *Account) Broken(fault string) bool { return c.Fault == fault && c.Deploys >= c.At }

// Left returns the names of all apps and zones that are not foreign, and the foreign ones that
// are gone.
func (c *Account) Left() (own, gone []string) {
	names := slices.Collect(maps.Values(c.Zones))
	for _, a := range c.Apps {
		names = append(names, a.Name)
	}
	not := func(list []string) func(string) bool {
		return func(name string) bool { return slices.Contains(list, name) }
	}
	return slices.DeleteFunc(slices.Clone(names), not(c.Foreign)), slices.DeleteFunc(slices.Clone(c.Foreign), not(names))
}

// Run is one command of the CLI.
func (c *Account) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	call := strings.Join(args, " ")
	if c.Hook != nil {
		c.Hook(call)
	}
	if ctx.Err() != nil {
		return base.Reply{}, ctx.Err()
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	c.Calls = append(c.Calls, call)
	out, code := c.answer(dir, args, call)
	if c.Lose != "" && strings.Contains(call, c.Lose) {
		c.Lose = ""
		return base.Reply{}, errors.New("no answer")
	}
	return base.Reply{Out: []byte(out), Code: code}, nil
}

// Text returns an answer in JSON.
func Text(v any) (string, int) {
	b, _ := json.Marshal(v)
	return string(b), 0
}

func (c *Account) answer(dir string, args []string, call string) (string, int) {
	is := func(words string) bool { return strings.HasPrefix(call+" ", words+" ") }
	id := ""
	if i := slices.Index(args, "--id"); i >= 0 {
		id = args[i+1]
	} else if is("api GET") {
		id, _, _ = strings.Cut(strings.TrimPrefix(args[2], "/mc/apps/"), "/")
	} else if is("storage zones credentials") || is("storage zones delete") {
		id = args[3]
	}
	c.used[id] = true
	var a *App
	if i := slices.IndexFunc(c.Apps, func(a *App) bool { return a.ID == id }); i >= 0 {
		a = c.Apps[i]
	}
	// shown is a name in a list. The run must know the ID before it can see that the name is wrong.
	shown := func(fault, id, name string) string {
		if c.Broken(fault) && c.used[id] && !slices.Contains(c.Foreign, name) {
			return name + "-other"
		}
		return name
	}
	switch {
	case is("--version"):
		if c.Broken("other version") {
			return "0.0.1 linux-x64\n", 0
		}
		return platform.HelpVersion + " linux-x64\n", 0
	case is("apps list"):
		list := []Object{}
		for _, a := range c.Apps {
			list = append(list, Object{"id": a.ID, "name": shown("other name of the app", a.ID, a.Name), "status": "active"})
		}
		return Text(list)
	case is("storage zones list"):
		list := []Object{}
		for _, id := range slices.Sorted(maps.Keys(c.Zones)) {
			name, pull := c.Zones[id], []Object{}
			// The foreign zones are always the opposite of the zone of the run. So a tool that reads
			// the wrong zone fails with the fault, or without it.
			if slices.Contains(c.Foreign, name) != c.Broken("pull zone") {
				pull = append(pull, Object{"Id": 1})
			}
			n, _ := strconv.Atoi(id)
			list = append(list, Object{"Id": n, "Name": shown("other name of the zone", id, name), "Region": c.Place.Code(), "PullZones": pull, "Password": Hunter})
		}
		return Text(list)
	case is("storage zones create"):
		i := slices.Index(args, "--region")
		if i < 0 || !strings.Contains(call, " --tier ssd ") {
			return Hunter, 1
		}
		c.Place = base.Place(args[i+1])
		c.number++
		c.Zones[strconv.Itoa(5000+c.number)] = args[3]
		if c.Broken("foreign names") {
			c.Zones["9012"] = args[3] + "-2" // The list has it after the zone of the run.
			c.Foreign = append(c.Foreign, c.Zones["9012"])
		}
		return Hunter, 0
	case is("storage zones credentials"):
		s := base.Recorded
		os.WriteFile(filepath.Join(dir, ".env"), fmt.Appendf(nil, "%s=%s\n%s=%s\n%s=https://%s\n%s=%s\n",
			s.Bucket, c.Zones[id], s.Secret, Key, s.Endpoint, c.Place.S3Host()+c.Port, s.Region, c.Place.S3Region()), 0o600)
		return Key, 0
	case is("storage zones delete"):
		if !c.Broken("zone stays") {
			delete(c.Zones, id)
		}
		return "", 0
	case is("apps deploy"):
		return c.deploy(dir)
	case is("apps volumes list") && a == nil:
		if a := c.left[id]; a != nil && c.Broken("volume stays") {
			return volumes(a, a.Volumes, false)
		}
		return "[]", 0
	case is("api GET") && a == nil:
		instance := "/v3/apps/" + id
		if c.Broken("404 for a different app") {
			instance = "/v3/apps/other"
		}
		out, _ := Text(Object{"error": Object{"title": "Not Found", "status": 404, "instance": instance}, "status": 404})
		return out, platform.NotFoundCode
	case a == nil || slices.Contains(c.Foreign, a.Name):
		return Hunter, 1
	case is("api GET") && strings.Contains(args[2], "/logs?"):
		return c.Logs(a, args[2])
	case is("api GET"):
		return Text(Object{"id": a.ID, "name": a.Name, "env": Hunter})
	case is("apps volumes list"):
		list := a.Volumes
		if c.Broken("second volume") && len(list) > 0 {
			second := list[0]
			second.ID = "other"
			list = append(slices.Clone(list), second)
		}
		return volumes(a, list, a.runs() || a.Stopped && c.Broken("volume stays attached"))
	case is("apps endpoints list"):
		if c.Broken("public") {
			return `[{"id":"e1"}]`, 0
		}
		return Text(append([]Object{}, a.Endpoints...))
	case is("apps show"):
		status, instances, pods, containers := cmp.Or(a.Status, "active"), []Object{}, []Object{}, []Object{}
		if a.Stopped {
			status = "inactive"
		}
		if a.runs() {
			pods = append(pods, Object{"name": a.Pod()})
			for range max(len(a.Containers), 1) { // All containers of an instance have the same pod.
				instances = append(instances, Object{"podId": a.Pod()})
			}
		}
		for name, x := range a.Containers {
			_, digest, _ := strings.Cut(x.Image, "@")
			containers = append(containers, Object{"name": name, "image": platform.Shown(x.Image), "imageDigest": digest, "imageRegistryId": x.Registry, "env": Hunter})
		}
		return Text(Object{"id": a.ID, "name": a.Name, "status": status, "containerInstances": instances, "containerTemplates": containers,
			"regionSettings": Object{"allowedRegionIds": append([]string{a.Region}, a.Allowed...), "requiredRegionIds": []string{a.Region}},
			"overview":       Object{"regions": []Object{{"region": cmp.Or(a.Runs, a.Region), "pods": pods}}}})
	case is("apps undeploy"):
		a.Stopped = true
		c.ended(a)
		return Hunter, 0
	case is("apps env set"), is("apps env remove"), is("apps env push"), is("apps restart"):
		c.ended(a)
		before := *a
		if !is("apps restart") {
			name := args[slices.Index(args, "--container")+1]
			x := a.Containers[name]
			switch x.Env = maps.Clone(x.Env); {
			case is("apps env set"):
				x.Env[args[3]] = args[4]
			case is("apps env push"): // The other settings stay.
				text, _ := os.ReadFile(args[3])
				maps.Copy(x.Env, ReadEnv(string(text)))
			default:
				delete(x.Env, args[3])
			}
			a.Containers = maps.Clone(a.Containers)
			a.Containers[name] = x
		}
		a.Pods++
		c.Deployed("", a, &before)
		return Hunter, 0
	case is("apps endpoints add"):
		option := func(name string) string { return args[slices.Index(args, name)+1] }
		before := *a
		c.number++
		// Without the address: the tool can add it in Deployed.
		a.Endpoints = append(slices.Clone(a.Endpoints), Object{"id": fmt.Sprintf("endpoint-%d", c.number), "container": option("--container"), "name": option("--type"),
			"type": option("--type"), "host": "", "ssl": nil, "ports": option("--public-port") + "\u2192" + option("--container-port")})
		c.Deployed("", a, &before)
		// The recorded answer. It has no ID and no address.
		in, _ := strconv.Atoi(option("--container-port"))
		out, _ := strconv.Atoi(option("--public-port"))
		return Text(Object{"type": option("--type"), "containerPort": in, "publicPort": out})
	case is("apps endpoints remove"):
		a.Endpoints = slices.DeleteFunc(slices.Clone(a.Endpoints), func(e Object) bool { return e["id"] == args[3] })
		return Hunter, 0
	case is("apps delete"):
		if !c.Broken("app stays") {
			c.Apps = slices.DeleteFunc(c.Apps, func(x *App) bool { return x == a })
			c.left[id] = a
		}
		return Hunter, 0
	case is("apps console"):
		// The script is the third word after "--".
		if !a.runs() || args[slices.Index(args, "--pod")+1] != a.Pod() || len(args) != slices.Index(args, "--")+4 {
			return Hunter, 1
		}
		out, code := c.Console(a, args[slices.Index(args, "--container")+1], args[len(args)-1])
		names, lines := slices.Sorted(maps.Keys(a.Secrets)), slices.Collect(strings.Lines(out))
		if c.Broken("secret in an answer") && len(names) > 0 && len(lines) > 0 {
			out = strings.Join(slices.Insert(lines, len(lines)-1, "leaked="+a.Secrets[names[0]]+"\n"), "")
		}
		return strings.ReplaceAll(strings.ReplaceAll(out, "\r", ""), "\n", "\r\n"), code
	}
	return Hunter, 1
}

// envLine is a line of a file .env. A value between quotes can have several lines.
var envLine = regexp.MustCompile(`(?m)^([A-Za-z0-9_]+)=(?:"([^"\\]+)"|(.*))$`)

// ReadEnv returns the values of a file .env.
func ReadEnv(text string) map[string]string {
	values := map[string]string{}
	for _, m := range envLine.FindAllStringSubmatch(text, -1) {
		values[m[1]] = m[2] + strings.TrimSpace(m[3])
	}
	return values
}

func (c *Account) ended(a *App) {
	if c.Ended != nil {
		c.Ended(a)
	}
}

func volumes(a *App, list []Volume, attached bool) (string, int) {
	out := []Object{}
	for _, v := range list {
		n, instances, mounts := 0, []Object{}, []Object{}
		if attached {
			n, instances = 1, append(instances, Object{"region": cmp.Or(v.Region, a.Region), "status": "attached"})
		}
		for _, name := range slices.Sorted(maps.Keys(a.Containers)) {
			for _, x := range a.Containers[name].Volumes {
				if x.Name == v.Name {
					mounts = append(mounts, Object{"containerName": name, "mountPath": x.Mount})
				}
			}
		}
		out = append(out, Object{"id": v.ID, "name": v.Name, "size": v.Size, "attachedInstancesCount": n, "volumeInstances": instances, "mounts": mounts})
	}
	return Text(out)
}

// link is the file that the CLI saves in the folder of the settings. For an app that exists, the
// CLI reads the ID and the registries only there.
type link struct {
	ID         string               `json:"id"`
	Profile    string               `json:"profile"`
	Containers map[string]container `json:"containers"`
}

type container struct {
	ID       string `json:"id"`
	Registry string `json:"registry"`
}

func (c *Account) deploy(dir string) (string, int) {
	var file struct {
		App struct {
			Name       string
			Regions    []string
			Containers map[string]Container
		}
	}
	settings, _ := os.ReadFile(filepath.Join(dir, "bunny.jsonc"))
	if !platform.NameFirst(settings) {
		return Hunter, platform.GuardCode
	}
	if json.Unmarshal(settings, &file, json.MatchCaseInsensitiveNames(true)) != nil {
		return Hunter, 1
	}
	c.Regions = append(c.Regions, file.App.Regions...)
	c.Deploys++
	path := filepath.Join(dir, ".bunny", "app.json")
	text, _ := os.ReadFile(path)
	var saved link
	json.Unmarshal(text, &saved)
	for _, a := range c.Apps {
		if a.ID != saved.ID || c.Broken("second app") {
			continue
		}
		for name := range a.Containers { // A tool can write into the file, but it must keep the other fields.
			if saved.Containers[name].ID != a.ID+"-"+name || saved.Profile != profile {
				return Hunter, 1
			}
		}
		before := *a
		a.Containers = maps.Clone(a.Containers)
		for name, x := range file.App.Containers {
			now := a.Containers[name]
			now.Image, now.Registry = x.Image, saved.Containers[name].Registry // Not the one of bunny.jsonc.
			a.Containers[name] = now
		}
		a.Stopped = false
		a.Pods++
		if c.Broken("new volume") {
			a.Volumes = slices.Clone(a.Volumes)
			a.Volumes[0].ID += "x"
		}
		c.Deployed(dir, a, &before)
		return Hunter, 0
	}
	c.number++
	a := &App{ID: fmt.Sprintf("SIM%d", c.number), Name: file.App.Name, Region: file.App.Regions[0], Containers: file.App.Containers,
		Secrets: map[string]string{}, Pods: 1}
	saved = link{a.ID, profile, map[string]container{}}
	for _, name := range slices.Sorted(maps.Keys(a.Containers)) {
		saved.Containers[name] = container{a.ID + "-" + name, a.Containers[name].Registry}
		for _, v := range a.Containers[name].Volumes {
			v.ID = v.Name + "-" + a.ID
			if !slices.ContainsFunc(a.Volumes, func(x Volume) bool { return x.ID == v.ID }) { // Containers can share it.
				a.Volumes = append(a.Volumes, v)
			}
		}
	}
	secrets, _ := os.ReadFile(filepath.Join(dir, ".env"))
	maps.Copy(a.Secrets, ReadEnv(string(secrets)))
	for _, x := range a.Containers {
		for name, value := range x.Env {
			if secret, ok := a.Secrets[value]; ok {
				x.Env[name] = secret
			}
		}
	}
	c.Apps = append(c.Apps, a)
	if c.Broken("foreign names") {
		c.Apps = append(c.Apps, &App{ID: "foreign2-" + a.ID, Name: a.Name + "-2"})
		c.Foreign = append(c.Foreign, a.Name+"-2")
	}
	text, _ = json.Marshal(saved)
	os.Mkdir(filepath.Dir(path), 0o700)
	os.WriteFile(path, text, 0o600)
	c.Deployed(dir, a, nil)
	return Hunter, 0
}
