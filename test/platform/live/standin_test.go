package live

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/guides"
	"github.com/BunnyWay/magic-postgres/test/platform/quickstart/guidecmd"
)

// The stand-ins return minimal test inputs. Only the live tools produce release evidence.
func TestMain(m *testing.M) {
	name, args := filepath.Base(os.Args[0]), os.Args[1:]
	switch {
	case name == "bunny":
		os.Exit(bunny(args))
	case name == "curl":
		curl(args)
		os.Exit(0)
	case filepath.Base(filepath.Dir(os.Args[0])) == "bin" && os.Getenv("STANDIN") != "":
		os.Exit(tool(name, args))
	case name == "live-process":
		c := Config{Out: os.Stdout, Poll: 50 * time.Millisecond}
		must(0, json.Unmarshal([]byte(args[0]), &c))
		must(0, json.Unmarshal([]byte(args[1]), &platform.Regions))
		if _, err := c.Run(must(List())); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func put(path, text string) {
	must(0, os.MkdirAll(filepath.Dir(path), 0o700))
	must(0, os.WriteFile(path, []byte(text), 0o600))
}

// note adds a line to a file that all stand-ins share.
func note(text string) {
	f := must(os.OpenFile(filepath.Join(os.Getenv("STANDIN"), "calls"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600))
	must(f.WriteString(text + "\n"))
	f.Close()
}

// attemptOf finds TEST-RUN/N in a path of the root folder.
var attemptOf = regexp.MustCompile(`/([a-z0-9-]+)/[0-9]+/(runs|spec\.json)`)

// manifest is the one of the image with this tag on Docker Hub. Each image has its own configuration.
func manifest(tag string) string {
	return fmt.Sprintf(`{"mediaType": "application/vnd.oci.image.manifest.v1+json", "config": {"digest": "sha256:%x"}, "layers": [{}]}`, sha256.Sum256([]byte(tag)))
}

// The tags of the rig. Docker Hub has no others.
const (
	previousTag = "19.0-v1"
	testedTag   = "19.0-v2.rc1"
)

// curl answers a reader without a login. The mode "access" has a fault and the tag of its image.
func curl(args []string) {
	switch url := args[len(args)-1]; {
	case strings.HasPrefix(url, "https://auth.docker.io/"):
		fmt.Print(`{"token": "reader"}`)
	case strings.HasPrefix(url, "https://registry-1.docker.io/"):
		for _, tag := range []string{previousTag, testedTag} {
			if strings.HasSuffix(url, "/v2/bunnyway/magic-postgres/manifests/"+tag) && slices.Contains(args, "Authorization: Bearer reader") && mode("access") != "private image "+tag {
				put(args[slices.Index(args, "-o")+1], manifest(tag)+map[bool]string{true: " "}[mode("access") == "other digest "+tag])
				fmt.Print("200")
				return
			}
		}
		fmt.Print("401")
	default:
		fmt.Print("1.1.1.1")
	}
}

func tool(name string, args []string) int {
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()
	all := strings.Join(args, " ")
	option := func(name string) string {
		if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	key := attemptOf.FindStringSubmatch(all)[1]
	if args[0] == "cleanup" {
		note("cleanup " + key)
		if mode(key) == "left" {
			return 1
		}
		return 0
	}
	begin := map[bool]string{true: "continue", false: "start"}[args[0] == "continue"]
	note(begin + " " + key)
	defer note("end " + key)
	if mode(key) == "refuse" {
		fmt.Fprintln(os.Stderr, "drill: the run does not continue: a different digest")
		return 1
	}

	image, spec, path := option("-image"), map[string]any{}, option("-spec")
	if begin == "continue" {
		path = filepath.Join(option("-dir"), "ledger.json")
	}
	if path != "" {
		must(0, json.Unmarshal(must(os.ReadFile(path)), &spec))
		image, _ = spec["image"].(string)
	}
	region, _ := spec["region"].(string)
	if region = cmp.Or(option("-region"), region); region != "" && mode(key) == "ignores the region" {
		region = "XX"
	}
	put(filepath.Join(os.Getenv("STANDIN"), "deployed", key), region)
	put(filepath.Join(os.Getenv("STANDIN"), "command", key), all+"\n"+string(must(json.Marshal(spec))))
	registry, _ := spec["registry"].(string)
	registry = cmp.Or(option("-registry"), registry)
	previous, _ := spec["rollback"].(string)
	size, _ := spec["size"].(string)
	if target, ok := spec["target"].(map[string]any); ok {
		image, _ = target["image"].(string)
		initial := spec["initial"].(map[string]any)
		if initial["image"] != previous {
			note("wrong previous image: " + key)
			return 1
		}
	}
	if name == "quickstart" || name == "replica" && args[0] != "faults" {
		registry = option("-public-registry")
	}
	if registry != "7" && name != "retention" { // It starts no app.
		note("wrong registry: " + key)
		return 1
	}
	for _, canary := range regexp.MustCompile(`"[^"]+/(summary|acme)\.json"`).FindAllString(string(must(json.Marshal(spec))), -1) {
		must(os.Stat(strings.Trim(canary, `"`))) // The proof of an earlier run.
	}

	dir := option("-dir")
	if dir == "" {
		dir = filepath.Join(option("-root"), option("-group"), "0123abcd")
	}
	put(filepath.Join(dir, "ledger.json"), string(must(json.Marshal(map[string]string{"image": image, "size": size, "registry": registry, "region": region}))))
	time.Sleep(50 * time.Millisecond)
	switch mode(key) {
	case "load", "long load": // Like the drill, it ends with the code 3 after SIGTERM. The long one needs SIGKILL.
		note(fmt.Sprintf("load %d", os.Getpid()))
		<-stop.Done()
		note("stopped " + key)
		if mode(key) == "long load" {
			time.Sleep(time.Minute)
		}
		return stays
	case "fail", "left":
		return 1
	case "wait":
		<-stop.Done()
		note("stopped " + key)
		return 1
	case "slow":
		time.Sleep(time.Second)
	case "digest":
		image = image[:strings.Index(image, "@")] + "@sha256:" + strings.Repeat("b", 64)
	}
	if key, _ := spec["witness_key"].(string); option("-case") == "production" && !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(key) {
		note("wrong key of the second computer: " + key)
		return 1
	}
	if name == "tls" && (args[0] == "run" || option("-case") == "production") { // The second computer must answer.
		put(filepath.Join(dir, "witness", "request.json"), "request")
		for range 300 {
			if text, _ := os.ReadFile(filepath.Join(dir, "witness", "answer.json")); string(text) == "answer" {
				break
			}
			if time.Sleep(100 * time.Millisecond); stop.Err() != nil {
				return 1
			}
		}
		must(os.Stat(filepath.Join(dir, "witness", "answer.json")))
	}
	source := recorded(name, args)
	put(filepath.Join(os.Getenv("STANDIN"), "used", filepath.Base(filepath.Dir(source))), "")
	var sum string
	if name == "replica" {
		_, sum, _ = guidecmd.Replica(option("-repo"))
	} else {
		sum, _ = guides.Sum(option("-repo"))
	}
	if mode(key) == "text" {
		sum = strings.Repeat("0", 64)
	}
	text := strings.NewReplacer("IMAGE", image, "PREVIOUS", previous, "REGISTRY", registry, "README_SUM", sum, "SIZE", strings.Replace(size, "GB", "000000000B", 1)).Replace(string(must(os.ReadFile(source))))
	text = regexp.MustCompile(`\{(-[a-z-]+)\}`).ReplaceAllStringFunc(text, func(s string) string { return option(strings.Trim(s, "{}")) })
	if region != "" {
		text = named(key, text, region, option("-other-region"))
	}
	put(filepath.Join(dir, "evidence", filepath.Base(source)), text)
	return 0
}

// named sets the region in the evidence, as a tool does if it gets one. Most recorded runs did not
// select a region.
func named(key, text, region, other string) string {
	var doc any
	must(0, json.Unmarshal([]byte(text), &doc))
	runs := must(List())
	run := runs[slices.IndexFunc(runs, func(r *Run) bool { return strings.ReplaceAll(r.Key, "/", "-") == key })]
	value := region
	var set func(doc any, path []string) any
	set = func(doc any, path []string) any {
		if len(path) == 0 {
			return value
		}
		if path[0] == "*" {
			return []any{set(nil, path[1:]), set(nil, path[1:])}
		}
		fields, _ := doc.(map[string]any)
		if fields == nil {
			fields = map[string]any{}
		}
		fields[path[0]] = set(fields[path[0]], path[1:])
		return fields
	}
	for _, path := range run.RegionIn {
		value = region
		if path == "other_region" {
			value = other
		}
		if path == "zone_region" {
			zone, _ := platform.Place(region).New()
			value = string(zone)
		}
		doc = set(doc, strings.Split(path, "."))
	}
	return string(must(json.Marshal(doc)))
}

// recorded returns the file in testdata/TOOL-WORD, or in testdata/TOOL. WORD is an option or
// a value of the command. So only the command decides about the evidence, and not the run.
func recorded(tool string, args []string) string {
	folders := []string{}
	for _, word := range args {
		folders = append(folders, tool+"-"+strings.TrimLeft(word, "-"))
	}
	for _, folder := range append(folders, tool) {
		if strings.Contains(folder, "/") {
			continue
		}
		if found, _ := filepath.Glob(filepath.Join(os.Getenv("STANDIN"), "testdata", folder, "*.json")); len(found) == 1 {
			return found[0]
		}
	}
	panic("no evidence in testdata for " + tool)
}

// mode is what a test wants from one run.
func mode(key string) string {
	text, _ := os.ReadFile(filepath.Join(os.Getenv("STANDIN"), "mode-"+key))
	return string(text)
}

// maxConsole is the longest script for "apps console". The CLI permits 1024 bytes, and
// its own marks, the name of the shell, and the quotes need 90 of them at most.
const maxConsole = 1024 - 90

// bunny has only what start.sh needs for the second computer.
func bunny(args []string) int {
	home := os.Getenv("STANDIN")
	apps, id := filepath.Join(home, "witness"), ""
	if i := slices.Index(args, "--id"); i >= 0 {
		id = args[i+1]
	}
	known := func(id string) bool {
		_, err := os.Stat(filepath.Join(apps, id))
		return strings.HasPrefix(id, "mpg-tls-witness-") && err == nil
	}
	switch all := strings.Join(args, " "); {
	case all == "--version":
		fmt.Println(cmp.Or(mode("cli"), platform.HelpVersion) + " linux-x64\nA new version is available")
		if strings.HasSuffix(mode("cli"), " broken") {
			return 1
		}
	case strings.HasPrefix(all, "apps endpoints "):
		fmt.Println("bunny apps endpoints " + args[2] + " --id --container --type --public-port --container-port --ssl anycast --force")
	case strings.HasPrefix(all, "apps deploy "):
		var file struct {
			App struct {
				Name    string   `json:"name"`
				Regions []string `json:"regions"`
			} `json:"app"`
		}
		must(0, json.Unmarshal(must(os.ReadFile("bunny.jsonc")), &file))
		put(filepath.Join(apps, file.App.Name), strings.Join(file.App.Regions, " ")) // The ID is the name.
		run := filepath.Base(filepath.Dir(filepath.Dir(must(os.Getwd()))))           // The folder is RUN/N/witness.
		put(filepath.Join(home, "witnesses", run), strings.Join(file.App.Regions, " "))
		put(".bunny/app.json", `{"id": "`+file.App.Name+`"}`)
		note("deploy witness")
	case strings.HasPrefix(all, "apps show "):
		region := string(must(os.ReadFile(filepath.Join(apps, id))))
		asked := cmp.Or(map[string]string{"permitted elsewhere": "XX"}[mode("witness")], region)
		pods := map[string]string{"": `{"region": "` + region + `", "pods": [{"name": "p1"}]}`, "no region": "",
			"elsewhere": `{"region": "` + region + `", "pods": []}, {"region": "XX", "pods": [{"name": "p1"}]}`}[strings.TrimPrefix(mode("witness"), "permitted elsewhere")]
		fmt.Printf(`{"containerInstances": [{"podId": "p1"}], "regionSettings": {"allowedRegionIds": ["%s"], "requiredRegionIds": ["%s"]}, "overview": {"regions": [%s]}}`, asked, region, pods)
	case strings.HasPrefix(all, "apps registries list "):
		login := map[bool]string{true: `"robot"`, false: "null"}[mode("access") == "registry with a login"]
		fmt.Printf(`[{"id": 7, "hostname": "docker.io", "username": %s, "public": %t}, {"id": 42, "hostname": "ghcr.io", "username": "robot", "public": false}]`, login, login == "null")
	case strings.HasPrefix(all, "apps list "):
		list := []map[string]string{{"id": "foreign", "name": "production"}}
		entries, _ := os.ReadDir(apps)
		for _, e := range entries {
			list = append(list, map[string]string{"id": e.Name(), "name": e.Name()})
		}
		fmt.Println(string(must(json.Marshal(list))))
	case strings.HasPrefix(all, "apps delete ") && known(id):
		must(0, os.Remove(filepath.Join(apps, id)))
		note("delete witness")
	case strings.HasPrefix(all, "api GET /mc/apps/mpg-tls-witness-"):
		if id := filepath.Base(args[2]); known(id) {
			fmt.Println(`{"id": "` + id + `"}`)
			return 0
		}
		fmt.Println(`{"error": {"title": "Not Found"}, "status": 404}`)
		return 1
	case strings.HasPrefix(all, "apps console ") && known(id) && strings.Contains(all, " --pod p1 "):
		if command := args[len(args)-1]; len(command)+3*strings.Count(command, "'") > maxConsole {
			note("too long for the CLI: " + all)
			return 1
		}
		inside := filepath.Join(home, "inside", id)
		must(0, os.MkdirAll(inside, 0o700))
		command := args[len(args)-1]
		if strings.Contains(command, "/root/witness -key /root/key -request") {
			put(filepath.Join(inside, "answer.json"), "answer")
			return 0
		}
		cmd := exec.Command("sh", "-c", strings.ReplaceAll(command, "/root/", inside+"/"))
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if cmd.Run() != nil {
			return 1
		}
	default:
		note("unknown command: " + all)
		return 1
	}
	return 0
}

// rig is one root folder with stand-ins.
type rig struct {
	*testing.T
	Config
	home string
	out  *bytes.Buffer
}

// hub is the image on Docker Hub.
func hub(tag string) string {
	return fmt.Sprintf("bunnyway/magic-postgres:%s@sha256:%x", tag, sha256.Sum256([]byte(manifest(tag))))
}

func newRig(t *testing.T) *rig {
	home := t.TempDir()
	r := &rig{T: t, home: home, out: &bytes.Buffer{}}
	r.Config = Config{Image: hub(testedTag), Previous: hub(previousTag), Commit: strings.Repeat("1", 40),
		Root: filepath.Join(home, "root"), Profile: "test", Registry: "7", PublicRegistry: "7", Parallel: 4, Restore80GB: &Answer{Yes: true, Reason: "The backup changed."},
		CLI: filepath.Join(home, "path", "bunny"), Home: filepath.Join(home, "login"), Repo: must(filepath.Abs("../../..")), Out: r.out, Bin: filepath.Join(home, "bin"), Poll: 50 * time.Millisecond}
	self := must(os.Executable())
	commands := string(must(os.ReadFile("start.sh")))
	for _, run := range must(List()) {
		commands += run.Command + run.Cleanup
	}
	tools := []string{"bunny"}
	for _, m := range regexp.MustCompile(`(?:\{bin\}|\$bin)/([a-z]+)`).FindAllStringSubmatch(commands, -1) {
		tools = append(tools, m[1])
	}
	put(filepath.Join(home, "bin", "x"), "")
	slices.Sort(tools)
	for _, tool := range slices.Compact(tools) {
		must(0, os.Symlink(self, filepath.Join(home, "bin", tool)))
	}
	put(filepath.Join(home, "path", "x"), "")
	must(0, os.Symlink(self, filepath.Join(home, "path", "curl")))
	// Only the folder of -home has the login. Each part of the upload is one call. This test program starts slowly with -race.
	must(0, os.WriteFile(r.CLI, []byte(`#!/bin/bash
export STANDIN='`+home+`'
[ "$HOME" = "$STANDIN/login" ] || { echo "no login in $HOME" >>"$STANDIN/calls"; exit 1; }
export HOME='`+os.Getenv("HOME")+`' PATH='`+os.Getenv("PATH")+`' # The second computer needs go and its cache.
script="${!#}"
[[ "$*" != "apps console --id mpg-tls-witness-"*" printf "* || ${#script} -gt `+strconv.Itoa(maxConsole)+` ]] || exec sh -c "${!#//\/root\//$STANDIN/inside/$4/}"
exec "$STANDIN/bin/bunny" "$@"
`), 0o700))
	must(0, os.CopyFS(filepath.Join(home, "testdata"), os.DirFS("testdata")))
	t.Setenv("STANDIN", home)
	t.Setenv("LIVE_PAUSE", "0.05")
	t.Setenv("GORACE", "atexit_sleep_ms=0") // With -race, each stand-in waits a second at its end.
	t.Setenv("PATH", filepath.Join(home, "path")+":"+os.Getenv("PATH"))
	return r
}

func (r *rig) mode(key, mode string) { put(filepath.Join(r.home, "mode-"+key), mode) }

func (r *rig) start(ctx context.Context) Report {
	r.Helper()
	report, err := r.Start(ctx, must(List()))
	if err != nil {
		r.Fatal(err)
	}
	return report
}

// calls returns what the stand-ins did since the last look.
func (r *rig) calls() []string {
	text, _ := os.ReadFile(filepath.Join(r.home, "calls"))
	os.Remove(filepath.Join(r.home, "calls"))
	return strings.Split(strings.TrimSpace(string(text)), "\n")
}

func (r *rig) want(report Report, verdict string, results map[string]string) {
	r.Helper()
	if got := report.Verdict(); got != verdict {
		r.Errorf("the verdict is %s, and not %s\n%s\n%s", got, verdict, report.Text(), r.out)
	}
	for _, row := range report.Rows {
		if want, ok := results[row.Run.Key]; ok && row.result() != want {
			r.Errorf("%s is %s, and not %s: %s\n%s", row.Run.Key, row.result(), want, row.Note, r.out)
		}
	}
}
