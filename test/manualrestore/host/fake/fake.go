// Package fake is a stand-in for the Bunny CLI and for bunny.net. The driver starts
// it as a real program, but all resources are in the memory of the test. It never
// uses the network, except a socket in its own folder.
//
// The forms of the answers are from the canary, if it recorded them. Everything
// else is invented, so a rehearsal proves nothing about bunny.net.
package fake

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/manualrestore/host/fake/command"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

const (
	// Class is what the stand-in for recover.sh reports.
	Class = "simulated"
	// WriteKey and ReadKey are the invented passwords of each zone.
	WriteKey = "SIMULATED-write-password"
	ReadKey  = command.ReadKey
	// Hunter is in outputs that nobody may show.
	Hunter = command.Hunter

	// System and LastFile identify the database and its newest change file.
	System   = command.System
	LastFile = command.LastFile

	podName = "FAKE_POD"
)

// Shape has invented names. They are not a record of the real CLI.
var Shape = base.Shape{Endpoint: "FAKE_ENDPOINT", Bucket: "FAKE_BUCKET", Secret: "FAKE_SECRET", Region: "FAKE_REGION"}

// Config is a complete configuration with invented values.
var Config = host.Config{Profile: "SIMULATED", Registry: "42", Region: platform.Regions[0].Apps, GB: 2,
	Image: platform.PublicRepository + ":simulated@sha256:" + strings.Repeat("ab", 32)}

// Large returns the smallest specification of a large run: two chunks, so 75 MB. Its
// amounts are invented.
func Large() scale.Spec {
	return scale.Spec{Size: 75e6, Seed: "magic", Disposable: true, Region: string(platform.Regions[0].Apps), Runtime: "magic-containers", Image: Config.Image,
		SourceVolume: 2e9, RestoreVolume: 2e9, VolumeSpeed: 10e6, MaxHours: 1,
		Budget: &scale.Budget{Currency: "USD", Limit: 1,
			Allowance: &scale.Allowance{USD: 1, Source: "Invented for a test"}}}
}

// Full returns the specification with 80 GB. Its amounts are invented. The stand-in
// only shows its numbers, and writes no data.
func Full() scale.Spec {
	s := Large()
	s.Size, s.AllowLarge, s.SourceVolume, s.RestoreVolume, s.MaxHours = scale.FullSize, true, scale.FullVolume, scale.FullVolume, scale.FullHours
	s.Full = true
	return s
}

// App is one app in the memory.
type App struct {
	ID, Name string
	Env      map[string]string
	// Folder is the container, and Volume is what a new container keeps.
	Folder, Volume string
	Stopped        bool
	// Refuses is true for an image that waits for its approval, so no container runs.
	Refuses bool
	// Crashed is true after the crash script.
	Crashed bool
	// lastOrder counts orders that the writer starts before the crash.
	lastOrder int
	config    settings
	// pods is the number of the container, and log has the lines of all containers.
	pods   int
	log    []string
	looks  int
	hidden int
	// busy is what is left of Faults.Busy.
	busy int
}

type zone struct {
	id, name string
	// place is empty for a zone of a different owner.
	place  base.Place
	hidden int
}

type settings struct {
	App struct {
		Name       string   `json:"name"`
		Regions    []string `json:"regions"`
		Containers map[string]struct {
			Image     string            `json:"image"`
			Registry  string            `json:"registry"`
			Env       map[string]string `json:"env"`
			Endpoints *[]string         `json:"endpoints"`
			Volumes   []struct {
				Name string `json:"name"`
				Size int    `json:"size"`
			} `json:"volumes"`
		} `json:"containers"`
	} `json:"app"`
}

// Faults breaks the stand-in. A key is a part of a command, for example "apps
// deploy". Each counter goes down with each use.
type Faults struct {
	// Lose does the command, and then fails. Drop only fails.
	Lose, Drop map[string]int
	// Cut does a command in a container, but its output ends after the first line, and
	// the code is 0. Thin only removes the second line.
	Cut, Thin map[string]int
	// Linger is how many lists still show the volume of a deleted app.
	Linger int
	// OtherMissing gives a 404 that is not the one for the exact app.
	OtherMissing bool
	// Late is how many lists do not show a new resource.
	Late int
	// Public adds an endpoint, and PullZone a pull zone.
	Public, PullZone bool
	// Attached keeps the volume of a stopped app attached.
	Attached bool
	// Running keeps the instance of a stopped app in its answer.
	Running bool
	// Busy is how many answers show an app with new settings as "progressing", while its container works.
	Busy int
	// OtherImage reports a different digest.
	OtherImage bool
	// Volume shows the volume of each app in a different "region", or with a "second" instance.
	Volume string
	// Renamed gives each new "app" or "zone" a different name after its first list.
	Renamed string
	// Second adds one more app with the name of the first new app, at the next list.
	Second bool
	// Version is the version of the CLI, instead of the known one.
	Version string
	// SameKey gives the write password also as the read-only one.
	SameKey bool
	// MoreEnv is one more line in the .env of the credentials.
	MoreEnv string
	// Recover is the output of recover.sh for a mode, instead of the good one. With
	// "hang", it does not end. With "after", it is the error of after-backup.sql.
	Recover map[string]string
	// Scale breaks one part of the large run. See large.
	Scale string
	// Loss breaks one part of the crash test. See crash and write.
	Loss string
}

// Platform is the account. It already has resources of other people. Change its
// fields only with Set.
type Platform struct {
	// Dir has the program and the socket.
	Dir    string
	Faults Faults
	// Hook gets each command before it has an effect.
	Hook func(call string)
	// Exec replaces the container, for a test with the real image.
	Exec func(a *App, args []string) (out string, code int)
	// Stream replaces the container for the writer of the crash test.
	Stream func(a *App, args []string, out io.Writer) (code int)
	// Deployed and Undeployed are for the same test. Changed gets an app with new
	// settings, and Logs returns the log of its containers.
	Deployed, Undeployed, Changed func(a *App)
	Logs                          func(a *App) []string
	// Port is the one of an S3 stand-in, with ":". Shape has the names in .env.
	Port  string
	Shape base.Shape
	// Class is what the stand-in for recover.sh reports.
	Class string
	// Pace is the time between two orders of the writer.
	Pace time.Duration
	// WaitForOrder waits for the driver to record the last order before the crash.
	WaitForOrder func(int)

	mu       sync.Mutex
	commands sync.WaitGroup
	apps     []*App
	// deleted is only for Linger.
	deleted []*App
	zones   []*zone
	calls   []string
	// parts has the parts of the long scripts, for each folder.
	parts  map[string][]string
	number int
	listen net.Listener
}

type request = command.Request
type response = command.Response

// Start uses this executable for the commands. Its main function must call Main first.
func Start() (*Platform, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return StartWith(self)
}

// Most calls to bash run job.sh, including each check of a job.
// Start the Go program only for the scripts that need a stand-in.
const bash = `#!/bin/sh
case ${1##*/} in
  -c|job.sh|parts.sh) exec /bin/bash "$@" ;;
  *) exec "${0%/*}/../bash" "$@" ;;
esac
`

// StartWith links each command to the executable that implements it.
func StartWith(program string) (*Platform, error) {
	dir, err := os.MkdirTemp("", "drill-fake-")
	if err != nil {
		return nil, err
	}
	p := &Platform{Dir: dir, parts: map[string][]string{}, Shape: Shape, Class: Class, Pace: 3 * time.Millisecond,
		apps: []*App{{ID: "foreign1", Name: "production-app"}}, zones: []*zone{{id: "11", name: "production-zone"}}}
	err = os.Mkdir(filepath.Join(dir, "bin"), 0o700)
	for _, name := range []string{"bunny", "bin/psql", "bin/magic-postgres", "bash", "bin/df"} {
		if err == nil {
			err = os.Symlink(program, filepath.Join(dir, name))
		}
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "bin/bash"), []byte(bash), 0o700)
	}
	if err == nil {
		p.listen, err = net.Listen("unix", filepath.Join(dir, command.Socket))
	}
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	go func() {
		for {
			c, err := p.listen.Accept()
			if err != nil {
				return
			}
			go p.serve(c)
		}
	}()
	return p, nil
}

// Close removes the folder.
func (p *Platform) Close() {
	p.listen.Close()
	os.RemoveAll(p.Dir)
}

// CLI starts the program. It has an empty home, so no login is in reach.
func (p *Platform) CLI() host.CLI {
	return host.Process{Program: filepath.Join(p.Dir, "bunny"), Home: p.Dir}
}

// Set changes the fields. Hook can use it too.
func (p *Platform) Set(change func(*Platform)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(p)
}

// Calls returns all commands.
func (p *Platform) Calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

// Wait waits for commands that reached Hook before the driver died.
// A start command can end while the job itself continues.
func (p *Platform) Wait() {
	p.commands.Wait()
}

// Left returns the names of everything that exists.
func (p *Platform) Left() (names []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.apps {
		names = append(names, a.Name)
	}
	for _, z := range p.zones {
		names = append(names, z.name)
	}
	return names
}

func (p *Platform) serve(c net.Conn) {
	defer c.Close()
	var q request
	if json.UnmarshalRead(c, &q) != nil {
		return
	}
	early := p.console(q.Args)
	if early != nil {
		json.MarshalWrite(c, *early)
		return
	}
	call := strings.Join(q.Args, " ")
	p.mu.Lock()
	p.commands.Add(1)
	defer p.commands.Done()
	hook := p.Hook
	p.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	r := p.run(q, call, terminal{c})
	json.MarshalWrite(c, r)
}

var (
	safeWord = regexp.MustCompile(`^[\w@%+=:,./-]+$`)
	partForm = regexp.MustCompile(`; printf %s (\S+) >(/tmp/\S+)/(\d+)$`)
	lastForm = regexp.MustCompile(`^s=\$\(cat (/tmp/\S+)/\*.*"([0-9a-f]{64})  -"`)
)

// console has the rules of the CLI 0.25.1 for a command in a container. It keeps the
// parts of a long script, and puts the complete script into args for the last command.
// So Calls, Hook, and Faults see only complete scripts.
func (p *Platform) console(args []string) *response {
	i := slices.Index(args, "--")
	if i < 0 || args[1] != "console" {
		return nil
	}
	line := 76 // What the CLI adds.
	for _, w := range args[i+1:] {
		if strings.ContainsFunc(w, unicode.IsControl) {
			return &response{Err: "The command contains a newline or another control character.", Code: 1}
		}
		if line += 1 + len(w); !safeWord.MatchString(w) {
			line += 2 + 3*strings.Count(w, "'")
		}
	}
	if line > 1024 {
		return &response{Err: "The command is too long", Code: 1}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	script := &args[len(args)-1]
	if m := partForm.FindStringSubmatch(*script); m != nil {
		if n, _ := strconv.Atoi(m[3]); n == len(p.parts[m[2]]) {
			p.parts[m[2]] = append(p.parts[m[2]], m[1])
		}
		return &response{}
	}
	if m := lastForm.FindStringSubmatch(*script); m != nil {
		packed, _ := base64.StdEncoding.DecodeString(strings.Join(p.parts[m[1]], ""))
		delete(p.parts, m[1])
		z, err := gzip.NewReader(bytes.NewReader(packed))
		if err != nil {
			return &response{Code: 97}
		}
		text, _ := io.ReadAll(z)
		if fmt.Sprintf("%x", sha256.Sum256(text)) != m[2] {
			return &response{Code: 97}
		}
		*script = string(text)
	}
	return nil
}

// terminal sends a part of the output at once, and ends each line like a terminal.
type terminal struct{ io.Writer }

func (t terminal) Write(b []byte) (int, error) {
	return len(b), json.MarshalWrite(t.Writer, response{Out: lines(string(b)), More: true})
}

func lines(out string) string {
	return strings.ReplaceAll(strings.ReplaceAll(out, "\r", ""), "\n", "\r\n")
}

// taken uses one fault.
func taken(m map[string]int, call string) bool {
	for name, n := range m {
		if n > 0 && strings.Contains(call, name) {
			m[name]--
			return true
		}
	}
	return false
}

func (p *Platform) run(q request, call string, out io.Writer) response {
	p.mu.Lock()
	p.calls = append(p.calls, call)
	broken := response{Out: "password=" + Hunter, Err: Hunter, Code: 1}
	if taken(p.Faults.Drop, call) {
		p.mu.Unlock()
		return broken
	}
	lose, cut, thin := taken(p.Faults.Lose, call), taken(p.Faults.Cut, call), taken(p.Faults.Thin, call)
	r, later := p.answer(q, out)
	p.mu.Unlock()
	if later != nil {
		r = later() // A command in a container does not stop the others.
	}
	text := strings.SplitAfter(r.Out, "\n")
	switch {
	case lose:
		return broken
	case cut:
		return response{Out: text[0]}
	case thin:
		r.Out = strings.Join(slices.Delete(text, 1, 2), "")
	}
	return r
}

func (p *Platform) answer(q request, stream io.Writer) (r response, later func() response) {
	args := q.Args
	broken := response{Out: "password=" + Hunter, Err: Hunter, Code: 1}
	if len(args) == 1 && args[0] == "--version" {
		return response{Out: cmp.Or(p.Faults.Version, platform.HelpVersion) + " linux-x64\nA new version is available\n"}, nil
	}
	option := func(name string) string {
		if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	has := func(words ...string) bool { return len(args) >= len(words) && slices.Equal(args[:len(words)], words) }
	// The real login is out of reach, and the CLI finds no foreign settings.
	if option("--profile") != Config.Profile || len(q.Env) != 3 || !has("apps", "console") && option("--output") != "json" {
		return broken, nil
	}
	app := func() *App {
		i := slices.IndexFunc(p.apps, func(a *App) bool { return a.ID == option("--id") })
		if i < 0 {
			return nil
		}
		return p.apps[i]
	}
	answer := func(v any) (response, func() response) {
		text, _ := json.Marshal(v)
		return response{Out: string(text) + "\n", Err: "notice " + Hunter}, nil
	}
	type object = map[string]any

	switch {
	case has("apps", "list"):
		if i := slices.IndexFunc(p.apps, func(a *App) bool { return a.Env != nil }); p.Faults.Second && i >= 0 {
			second := *p.apps[i]
			second.ID, p.Faults.Second = "second1", false
			p.apps = append(p.apps, &second)
		}
		list := []object{}
		for _, a := range p.apps {
			if a.hidden--; a.hidden >= 0 {
				continue
			}
			list = append(list, object{"id": a.ID, "name": a.Name, "status": status(a)})
			if p.Faults.Renamed == "app" && a.Env != nil {
				a.Name = "renamed-by-somebody"
			}
		}
		return answer(list)
	case has("storage", "zones", "list"):
		list := []object{}
		for _, z := range p.zones {
			if z.hidden--; z.hidden >= 0 {
				continue
			}
			pull := []object{}
			if p.Faults.PullZone {
				pull = append(pull, object{"Id": 1})
			}
			list = append(list, object{"Id": z.id, "Name": z.name, "Region": z.place.Code(), "PullZones": pull, "Password": WriteKey, "ReadOnlyPassword": ReadKey})
			if p.Faults.Renamed == "zone" && z.id != "11" {
				z.name = "renamed-by-somebody"
			}
		}
		return answer(list)

	case has("storage", "zones", "create"):
		p.number++
		z := &zone{id: fmt.Sprint(5000 + p.number), name: args[3], place: base.Place(option("--region")), hidden: p.Faults.Late}
		if !slices.Contains(args, "--s3") || !slices.Contains(args, "--force") || z.place == "" {
			return broken, nil
		}
		p.zones = append(p.zones, z)
		return answer(object{"Id": z.id, "Password": WriteKey})
	case has("storage", "zones", "credentials"):
		i := slices.IndexFunc(p.zones, func(z *zone) bool { return z.id == args[3] })
		if i < 0 || option("--connection") != "s3" || !slices.Contains(args, "--save-env") {
			return broken, nil
		}
		key := WriteKey
		if slices.Contains(args, "--read-only") && !p.Faults.SameKey {
			key = ReadKey
		}
		text := fmt.Sprintf("%s=%s\n%s=%s\n%s=https://%s\n%s=%s\n", p.Shape.Bucket, p.zones[i].name, p.Shape.Secret, key, p.Shape.Endpoint, p.zones[i].place.S3Host()+p.Port, p.Shape.Region, p.zones[i].place.S3Region())
		if p.Faults.MoreEnv != "" {
			text += p.Faults.MoreEnv + "\n"
		}
		// Like the CLI, this keeps the mode of a file that exists.
		if os.WriteFile(filepath.Join(q.Dir, ".env"), []byte(text), 0o644) != nil {
			return broken, nil
		}
		return response{Out: text}, nil
	case has("storage", "zones", "delete"):
		n := len(p.zones)
		p.zones = slices.DeleteFunc(p.zones, func(z *zone) bool { return z.id == args[3] || z.name == args[3] })
		if len(p.zones) == n {
			return broken, nil
		}
		return answer(object{"Id": args[3]})

	case has("apps", "deploy"):
		a, ok := p.deploy(q.Dir)
		if !ok || option("--container") != "db" {
			return broken, nil
		}
		return answer(object{"id": a.ID, "deployed": true, "image": a.config.App.Containers["db"].Image, "endpoints": []object{}})
	case has("api", "GET"):
		id := strings.TrimPrefix(args[2], "/mc/apps/")
		id, search, logs := strings.Cut(id, "/logs?search=")
		for _, a := range p.apps {
			if a.ID == id && logs {
				word, _, _ := strings.Cut(search, "&")
				lines := a.log
				if p.Logs != nil {
					lines = p.Logs(a)
				}
				items := []object{{"message": Hunter + " " + word}}
				for _, line := range lines {
					if strings.Contains(line, word) {
						items = append(items, object{"message": line, "pod": a.pod()})
					}
				}
				return answer(object{"items": items})
			}
			if a.ID == id {
				return answer(object{"id": a.ID, "name": a.Name, "environment": Hunter})
			}
		}
		no := object{"title": "Not Found", "status": 404, "detail": "Application not found", "instance": "/v3/apps/" + id}
		if p.Faults.OtherMissing {
			no["instance"] = "/v3/" + Hunter
		}
		r, _ = answer(object{"error": no, "status": 404})
		r.Code = 1
		return r, nil
	case has("apps", "volumes", "list"):
		a := app()
		if a == nil {
			i := slices.IndexFunc(p.deleted, func(a *App) bool { return a.ID == option("--id") })
			if p.Faults.Linger--; i < 0 || p.Faults.Linger < 0 {
				return answer([]object{})
			}
			a = p.deleted[i]
		}
		attached, instances := 1, []object{{"region": a.config.App.Regions[0], "status": "attached"}}
		if a.Stopped && !p.Faults.Attached {
			attached, instances = 0, []object{}
		}
		switch p.Faults.Volume {
		case "region":
			instances = []object{{"region": "XX", "status": "attached"}}
		case "second":
			instances = append(instances, object{"region": a.config.App.Regions[0], "status": "attached"})
		}
		v := a.config.App.Containers["db"].Volumes[0]
		return answer([]object{{"id": "volume-" + a.ID, "name": v.Name, "size": v.Size, "attachedInstancesCount": attached, "volumeInstances": instances}})
	}

	a := app()
	if a == nil {
		return broken, nil
	}
	switch {
	case has("apps", "endpoints", "list"):
		if p.Faults.Public {
			return answer([]object{{"id": "e1"}})
		}
		return answer([]object{})
	case has("apps", "show"):
		c := a.config.App.Containers["db"]
		_, digest, _ := strings.Cut(c.Image, "@")
		if p.Faults.OtherImage {
			digest = "sha256:" + strings.Repeat("cd", 32)
		}
		instances := []object{}
		if !a.Stopped && !a.Refuses || p.Faults.Running {
			instances = append(instances, object{"podId": a.pod()})
		}
		shown := status(a)
		if shown == "active" && a.busy > 0 {
			a.busy--
			shown = "progressing"
		}
		return answer(object{"id": a.ID, "name": a.Name, "status": shown, "containerInstances": instances,
			"containerTemplates": []object{{"name": "db", "image": platform.Shown(c.Image), "imageDigest": digest, "imageRegistryId": c.Registry, "environmentVariables": a.Env}}})
	case has("apps", "undeploy"):
		a.Stopped = true
		a.end()
		if p.Undeployed != nil {
			p.Undeployed(a)
		}
		return answer(object{"id": a.ID, "undeployed": true})
	case has("apps", "delete"):
		a.end()
		p.apps = slices.DeleteFunc(p.apps, func(x *App) bool { return x == a })
		p.deleted = append(p.deleted, a)
		return answer(object{"id": a.ID, "deleted": true})
	case has("apps", "env", "push"):
		text, err := os.ReadFile(args[3])
		if err != nil || !filepath.IsAbs(args[3]) || option("--container") != "db" {
			return broken, nil
		}
		for name, value := range env(text) {
			a.Env[name] = value
		}
		p.restart(a)
		a.busy = p.Faults.Busy
		return answer(object{"id": a.ID})
	case has("apps", "env", "set"):
		if len(args) < 5 || option("--container") != "db" {
			return broken, nil
		}
		a.Env[args[3]] = args[4]
		p.restart(a)
		a.busy = p.Faults.Busy
		return answer(object{"id": a.ID})
	case has("apps", "console"):
		i := slices.Index(args, "--")
		if a.Stopped || a.Refuses || i < 0 || option("--pod") != a.pod() {
			return broken, nil
		}
		run := p.Exec
		if run == nil {
			run = p.exec
		}
		if strings.Contains(args[len(args)-1], " -f "+host.Inside+"/stream.sql)") {
			write := p.Stream
			if write == nil {
				write = p.write
			}
			return r, func() response { return response{Code: write(a, args[i+1:], stream)} }
		}
		return r, func() response {
			out, code := run(a, args[i+1:])
			return response{Out: lines(out), Code: code}
		}
	}
	return broken, nil
}

func status(a *App) string {
	switch {
	case a.Stopped:
		return "inactive"
	case a.Refuses:
		return "unhealthy"
	}
	return "active"
}

func (a *App) pod() string { return fmt.Sprintf("pod-%s-%d", a.ID, a.pods) }

// env reads the simple lines NAME=VALUE.
func env(text []byte) map[string]string {
	have := map[string]string{}
	for line := range strings.Lines(string(text)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		have[name] = value
	}
	return have
}

// restart makes a new container on the same volume, like after new settings.
func (p *Platform) restart(a *App) bool {
	a.end()
	a.pods++
	a.Folder = filepath.Join(p.Dir, a.pod())
	if os.Mkdir(a.Folder, 0o700) != nil {
		return false
	}
	if p.Deployed != nil {
		if a.pods > 1 {
			p.Changed(a)
		}
		return true // The real image decides.
	}
	// The image accepts the backups of a different app only with its approval.
	a.Refuses = false
	if from := a.Env["BACKUP_NAME"]; from != "" && from != "drill" {
		approval := a.ID + "/" + from + "/" + strings.Repeat("A", 26)
		switch given := a.Env[applog.ApprovalName]; {
		case p.Faults.Scale == "no refusal":
			a.log = append(a.log, "[magic] INFO MP202: The image creates a database.")
		case given == "":
			a.Refuses = true
			a.log = append(a.log, "[magic] REFUSED MP420: The volume is empty.", "[magic] - The setting is "+applog.ApprovalName+"="+approval)
		case given != approval || p.Faults.Scale == "refused restore":
			a.Refuses = true
			a.log = append(a.log, "[magic] REFUSED MP417: The approval is not valid.")
		default:
			a.log = append(a.log, "[magic] INFO MP406: The restore begins.", "[magic] INFO MP407: The restore is complete.", "[magic] INFO MP201: Ready.")
		}
	}
	return true
}

// deploy reads bunny.jsonc and .env in the folder of the command, like the CLI.
func (p *Platform) deploy(dir string) (*App, bool) {
	text, err := os.ReadFile(filepath.Join(dir, "bunny.jsonc"))
	secrets, err2 := os.ReadFile(filepath.Join(dir, ".env"))
	p.number++
	a := &App{ID: fmt.Sprintf("SIM%d", p.number), Env: map[string]string{}, hidden: p.Faults.Late}
	if err != nil || err2 != nil || json.Unmarshal(text, &a.config) != nil || !platform.NameFirst(text) {
		return nil, false
	}
	c, ok := a.config.App.Containers["db"]
	if !ok || c.Endpoints == nil || len(*c.Endpoints) > 0 || len(c.Volumes) != 1 {
		return nil, false
	}
	have := env(secrets)
	for name, value := range c.Env {
		if secret, ok := have[value]; ok {
			value = secret
		}
		a.Env[name] = value
	}
	a.Name, a.Volume = a.config.App.Name, filepath.Join(p.Dir, "volume-"+a.ID)
	if os.Mkdir(a.Volume, 0o700) != nil || !p.restart(a) {
		return nil, false
	}
	p.apps = append(p.apps, a)
	if p.Deployed != nil {
		p.Deployed(a)
	}
	return a, true
}

// end kills all processes of the app, like the end of a container.
func (a *App) end() {
	if a.Folder == "" {
		return // No container has started yet.
	}
	// List /proc once. A wildcard before /environ also lists every process folder.
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	pod := []byte(podName + "=" + a.Folder)
	for _, dir := range dirs {
		pid, err := strconv.Atoi(filepath.Base(dir))
		if err != nil || pid <= 0 {
			continue
		}
		text, _ := os.ReadFile(dir + "/environ")
		for field := range bytes.SplitSeq(text, []byte{0}) {
			if bytes.Equal(field, pod) {
				syscall.Kill(pid, syscall.SIGKILL)
				break
			}
		}
	}
}

var floors = regexp.MustCompile(`DRILL_FLOOR=[0-9]+ `)

// exec runs the script with the real bash of this computer, in the folder of the
// app. Only psql, magic-postgres, and the bash for recover.sh are stand-ins.
func (p *Platform) exec(a *App, args []string) (string, int) {
	if len(args) != 3 || args[0] != "bash" || args[1] != "-c" {
		return Hunter, 1
	}
	if out, ok := p.crash(a, args[2]); ok {
		return out, 0
	}
	p.mu.Lock()
	fault := p.Faults.Scale
	p.mu.Unlock()
	// The floor is for the volume, and not for the disk of this computer. With the
	// fault, the real job.sh sees too little free space.
	floor := "1 "
	if job, ok := strings.CutPrefix(fault, "low "); ok && strings.Contains(args[2], " start "+job+" ") {
		floor = "999999999999999 "
	}
	script := floors.ReplaceAllString(args[2], "DRILL_FLOOR="+floor)
	cmd := exec.Command("/bin/bash", "-c", strings.ReplaceAll(script, host.Inside, a.Folder))
	cmd.Dir, cmd.Env = a.Folder, []string{"PATH=" + filepath.Join(p.Dir, "bin") + ":/usr/bin:/bin", podName + "=" + a.Folder,
		"DRILL_JOBS=" + filepath.Join(a.Volume, "jobs"), command.VolumeName + "=" + a.Volume, "FAKE_ID=" + a.ID, "PGDATA=/pgdata"}
	for name, value := range a.Env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Env = append(cmd.Env, fmt.Sprintf("FAKE_GB=%d", a.config.App.Containers["db"].Volumes[0].Size))
	p.mu.Lock()
	cmd.Env = append(cmd.Env, "FAKE_CLASS="+p.Class)
	cmd.Env = append(cmd.Env, "FAKE_SCALE="+p.Faults.Scale)
	for mode, text := range p.Faults.Recover {
		cmd.Env = append(cmd.Env, "FAKE_"+mode+"="+text)
	}
	p.mu.Unlock()
	out, _ := cmd.CombinedOutput()
	return string(out), cmd.ProcessState.ExitCode()
}

// crash stands in for the two scripts of the package rpo. They must never run on this
// computer.
func (p *Platform) crash(a *App, script string) (string, bool) {
	end, _ := rpo.CrashScript(System)
	out := ""
	switch {
	case strings.Contains(script, end):
		p.mu.Lock()
		a.Crashed = p.Faults.Loss != "no crash"
		wait, last := p.WaitForOrder, a.lastOrder
		p.mu.Unlock()
		if wait != nil && last > 0 {
			wait(last)
		}
		out = "killed=yes\n"
	case strings.Contains(script, rpo.LookScript):
		p.mu.Lock()
		defer p.mu.Unlock()
		keeper, alive, last := "T", 0, LastFile
		if !a.Crashed {
			keeper, alive = "S", 9
		}
		if a.looks++; a.looks > 1 && p.Faults.Loss == "late upload" {
			last = LastFile[:23] + "A"
		}
		out = fmt.Sprintf("cluster=in_production\nsystem_id=%s\ncheckpoint=0/5000028\ns3_last=%s\nboot=1.2\nsupervisor=%s\nalive=%d\ncomplete=yes\n",
			System, last, keeper, alive)
	default:
		return "", false
	}
	return "@drill begin\n" + out + "@drill exit=0\n", true
}

// write stands in for the writer of the crash test. Each 10 orders go to S3 together,
// so the crash costs some of the newest ones.
func (p *Platform) write(a *App, _ []string, out io.Writer) int {
	fmt.Fprint(out, "login "+Hunter+"\n@drill begin\n")
	p.mu.Lock()
	fault, pace := p.Faults.Loss, p.Pace
	p.mu.Unlock()
	var open []string
	for n := 1; ; n++ {
		p.mu.Lock()
		over := a.Crashed || a.Stopped
		if !over {
			a.lastOrder = n
		}
		p.mu.Unlock()
		if over || fault == "writer ends" && n == 5 {
			if fault == "writer hangs" {
				time.Sleep(time.Minute)
			}
			fmt.Fprint(out, "psql: "+Hunter+"\n@drill exit=2\n")
			return 2
		}
		fmt.Fprintf(out, "sent=%d\n", n)
		if fault != "no answers" {
			fmt.Fprintf(out, "confirmed=%d %s\n", n, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
		}
		if open = append(open, fmt.Sprintln(n)); len(open) == 10 {
			f, err := os.OpenFile(filepath.Join(p.Dir, "orders"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return 3
			}
			f.WriteString(strings.Join(open, ""))
			f.Close()
			open = nil
		}
		time.Sleep(pace)
	}
}

// Main is the stand-in for the programs. It returns false for all other names.
func Main() (code int, ok bool) { return command.Main() }
