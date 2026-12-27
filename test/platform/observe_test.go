package platform

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func answer(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("testdata", "answers", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

var (
	digest = strings.Repeat("0123456789abcdef", 4)
	other  = strings.Repeat("ab", 32)
)

func target() Target {
	return Target{
		Profile: "magic-test", App: "app1", Name: "run-db", Region: "DE",
		Containers: []TargetContainer{{Container, PublicRepository + ":v1@sha256:" + digest, "42"}},
		Volume:     TargetVolume{Name: "postgres-data", GB: 1},
	}
}

func seen() Live {
	l := Live{target(), time.Now().Add(-time.Hour)}
	l.Volume.ID, l.Pod = "volume1", "pod-1"
	return l
}

// refuses checks the reason, and that it has no value from an answer.
func refuses(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: want an error with %q, got %v", name, want, err)
		return
	}
	if _, ok := err.(Plain); !ok {
		t.Errorf("%s: the runner hides this reason: %v", name, err)
	}
	for _, private := range []string{"hunter2", "production", "foreign", "192.0.2", "strange", other} {
		if strings.Contains(err.Error(), private) {
			t.Errorf("%s: the error shows %q: %v", name, private, err)
		}
	}
}

// TestExactReads fixes the arguments of the reads of one app, because no help
// exists for two of them. The method is always GET.
func TestExactReads(t *testing.T) {
	for op, want := range map[Op]string{
		ShowApp:       "apps show --id id1",
		GetApp:        "api GET /mc/apps/id1",
		ListVolumes:   "apps volumes list --id app1",
		ListEndpoints: "apps endpoints list --id app1",
	} {
		c, err := testSpec().Command(op, testTarget)
		if got := strings.Join(c.Args(), " "); err != nil || got != want+" --profile magic-test --output json" {
			t.Errorf("%q, %v", got, err)
		}
		if op.changes() || len(op.Gaps()) == 0 {
			t.Errorf("%s: changes=%v, gaps=%q", op, op.changes(), op.Gaps())
		}
		for _, bad := range []string{"", "--force", "a/b", "../user", "a?b", "a#b", "%2e", "a b", "a\n"} {
			if c, err := testSpec().Command(op, Resource{ID: bad, App: bad}); err == nil {
				t.Errorf("%s accepts %q: %q", op, bad, c.Args())
			}
		}
	}
}

func TestCompare(t *testing.T) {
	good := Answers{[]byte(answer(t, "show")), []byte(answer(t, "get")), []byte(answer(t, "volumes")), []byte(answer(t, "endpoints"))}
	got, err := target().Compare(good)
	if err != nil || got.Volume.ID != "volume1" || got.Pod != "pod-1" {
		t.Fatalf("%+v, %v", got, err)
	}
	if again, err := got.Compare(good); err != nil || again.Pod != got.Pod {
		t.Errorf("the complete target does not fit: %v", err)
	}
	text, err := json.Marshal(Live{got, time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"hunter2", "PASSWORD", "192.0.2", "foreign", "template1"} {
		if strings.Contains(string(text), private) {
			t.Errorf("the record has %q: %s", private, text)
		}
	}
	var back Live
	if err := jsonv2.Unmarshal(text, &back, jsonv2.RejectUnknownMembers(true)); err != nil || back.Check(time.Now()) != nil {
		t.Errorf("the record is not readable: %+v, %v", back, err)
	}

	const pod = `"podId": "pod-1"`
	for name, c := range map[string]struct{ in, old, new, want string }{
		"other ID":           {"show", `"id": "app1"`, `"id": "strange"`, "the app does not have this ID"},
		"other name":         {"show", `"run-db"`, `"strange"`, "the app does not have this ID"},
		"name in capitals":   {"show", `"run-db"`, `"Run-DB"`, "the app does not have this ID"},
		"not active":         {"show", `"active"`, `"progressing"`, "not active"},
		"other digest":       {"show", digest, other, "digest"},
		"other image":        {"show", "bunnyway/magic-postgres@", "bunnyway/other@", "name of the image"},
		"no digest":          {"show", "imageDigest", "digest", "digest"},
		"digest in capitals": {"show", digest, strings.ToUpper(digest), "digest"},
		"other registry":     {"show", `"42"`, `"43"`, "registry"},
		"other container":    {"show", `"name": "db"`, `"name": "strange"`, "container db"},
		"one more container": {"show", `"containerTemplates": [`, `"containerTemplates": [{"name": "strange"},`, "number of containers"},
		"no pod":             {"show", `"podId"`, `"pod"`, "one pod"},
		"no instances":       {"show", `"containerInstances"`, `"instances"`, "one pod"},
		"two pods":           {"show", pod, pod + `}, {"podId": "strange"`, "one pod"},
		"pod is an option":   {"show", pod, `"podId": "--strange"`, "one pod"},
		"registry a number":  {"show", `"42"`, `42`, "known form"},
		"field twice":        {"show", `"id": "app1"`, `"id": "app1", "id": "strange"`, "known form"},
		"text after it":      {"show", answer(t, "show"), answer(t, "show") + "strange", "known form"},
		"error":              {"show", answer(t, "show"), `{"error": "hunter2", "status": 404}`, "known form"},

		"no control":      {"get", answer(t, "get"), "{}", "exact read"},
		"other control":   {"get", `"id": "app1"`, `"id": "strange"`, "exact read"},
		"control is null": {"get", answer(t, "get"), "null", "exact read"},

		"other volume name":  {"volumes", `"postgres-data"`, `"strange"`, "different name"},
		"no volume ID":       {"volumes", `"volume1"`, `""`, "different ID"},
		"other size":         {"volumes", `"size": 1`, `"size": 1.5`, "different size"},
		"no size":            {"volumes", `"size"`, `"bytes"`, "different size"},
		"not attached":       {"volumes", `"attachedInstancesCount": 1`, `"attachedInstancesCount": 0`, "not attached"},
		"no count":           {"volumes", "attachedInstancesCount", "count", "not attached"},
		"two instances":      {"volumes", `"volumeInstances": [`, `"volumeInstances": [{"region": "DE", "status": "attached"},`, "not attached"},
		"other region":       {"volumes", `"DE"`, `"NY"`, "not attached"},
		"other state":        {"volumes", `"attached"`, `"detached"`, "not attached"},
		"no volume":          {"volumes", answer(t, "volumes"), "[]", "exactly one volume"},
		"two volumes":        {"volumes", "[\n  {", `[{"id": "strange"}, {`, "exactly one volume"},
		"volumes are null":   {"volumes", answer(t, "volumes"), "null", "not a list"},
		"volumes with pages": {"volumes", answer(t, "volumes"), `{"items": []}`, "known form"},

		"endpoint":           {"endpoints", "[]", `[{"host": "strange"}]`, "public endpoint"},
		"unknown endpoint":   {"endpoints", "[]", "[null]", "public endpoint"},
		"endpoints are null": {"endpoints", "[]", "null", "not a list"},
		"no endpoints":       {"endpoints", "[]", "", "known form"},
	} {
		a := good
		into := map[string]*[]byte{"show": &a.Show, "get": &a.Get, "volumes": &a.Volumes, "endpoints": &a.Endpoints}[c.in]
		text := strings.Replace(string(*into), c.old, c.new, 1)
		if text == string(*into) {
			t.Fatalf("%s: the test changes nothing", name)
		}
		*into = []byte(text)
		got, err := target().Compare(a)
		refuses(t, name, err, c.want)
		if got.App != "" {
			t.Errorf("%s: a result with an error: %+v", name, got)
		}
		// An app that starts can have a different state, but no other difference.
		err = target().CompareStarting(a)
		if slices.Contains([]string{"not active", "no pod", "no instances", "pod is an option", "not attached", "other state"}, name) {
			if err != nil {
				t.Errorf("%s: refused for an app that starts: %v", name, err)
			}
			continue
		}
		if name == "two pods" {
			c.want = "more than one pod"
		}
		refuses(t, name+", starting", err, c.want)
	}

	// Two containers of one instance share the pod.
	a, sidecar := good, target()
	sidecar.Containers = append(sidecar.Containers, TargetContainer{"app", "ghcr.io/example/app:v2@sha256:" + other, "12"})
	a.Show = []byte(strings.NewReplacer(pod, pod+`}, {`+pod, `"containerTemplates": [`,
		`"containerTemplates": [{"name": "app", "image": "example/app@sha256:`+other+`", "imageRegistryId": "12", "imageDigest": "sha256:`+other+`"},`).Replace(string(a.Show)))
	if _, err := sidecar.Compare(a); err != nil {
		t.Errorf("sidecar: %v", err)
	}

	// A known ID never changes without an error.
	for want, change := range map[string]func(*Target){
		"different pod": func(x *Target) { x.Pod = "pod-0" },
		"different ID":  func(x *Target) { x.Volume.ID = "volume0" },
	} {
		x := target()
		change(&x)
		_, err := x.Compare(good)
		refuses(t, want, err, want)
	}
}

func TestTargetRefuses(t *testing.T) {
	image := target().Containers[0].Image
	for name, change := range map[string]func(*Target){
		"nothing":        func(x *Target) { *x = Target{} },
		"no profile":     func(x *Target) { x.Profile = "" },
		"no app":         func(x *Target) { x.App = "" },
		"path as app":    func(x *Target) { x.App = "strange/volumes" },
		"option as app":  func(x *Target) { x.App = "--strange" },
		"no name":        func(x *Target) { x.Name = "" },
		"no region":      func(x *Target) { x.Region = "" },
		"no volume":      func(x *Target) { x.Volume = TargetVolume{} },
		"large volume":   func(x *Target) { x.Volume.GB = 101 },
		"strange volume": func(x *Target) { x.Volume.ID = "strange b" },
		"strange pod":    func(x *Target) { x.Pod = "strange;b" },
		"no container":   func(x *Target) { x.Containers = nil },
		"no database":    func(x *Target) { x.Containers[0].Name = "app" },
		"twice":          func(x *Target) { x.Containers = append(x.Containers, x.Containers[0]) },
		"no registry":    func(x *Target) { x.Containers[0].Registry = "" },
		"only a tag":     func(x *Target) { x.Containers[0].Image = PublicRepository + ":v1" },
		"other package": func(x *Target) {
			x.Containers[0].Image = strings.Replace(image, PublicRepository, "docker.io/strange/db", 1)
		},
	} {
		x := target()
		change(&x)
		refuses(t, name, x.Check(), "target: ")
	}
}

// TestAbsent shows that only three good answers together prove a cleanup, and
// that a failure is never a proof.
func TestAbsent(t *testing.T) {
	good := Remains{Apps: []byte(answer(t, "apps")), Volumes: []byte("[]"), Get: []byte(answer(t, "missing")), Code: NotFoundCode}
	if err := seen().Absent(good, time.Now()); err != nil {
		t.Fatal(err)
	}
	get := func(code int, text string) Remains {
		r := good
		r.Code, r.Get = code, []byte(text)
		return r
	}
	apps := func(text string) Remains {
		r := good
		r.Apps = []byte(text)
		return r
	}
	volumes := func(text string) Remains {
		r := good
		r.Volumes = []byte(text)
		return r
	}
	const failed = "no proof that it is gone"
	for name, c := range map[string]struct {
		Remains
		want string
	}{
		"app exists":          {get(0, answer(t, "get")), "still exists"},
		"not found, code 0":   {get(0, answer(t, "missing")), "still exists"},
		"other code":          {get(2, answer(t, "missing")), failed},
		"killed":              {get(-1, answer(t, "missing")), failed},
		"no output":           {get(1, ""), failed},
		"no login":            {get(1, `{"error": "hunter2", "status": 401}`), failed},
		"forbidden":           {get(1, `{"error": {"title": "hunter2"}, "status": 403}`), failed},
		"server error":        {get(1, `{"error": {"title": "hunter2", "status": 500}, "status": 500}`), failed},
		"no profile":          {get(1, `{"error": "hunter2", "hint": "hunter2"}`), failed},
		"wrong path or proxy": {get(1, `{"error": "404 Not Found", "status": 404}`), failed},
		"different status":    {get(1, `{"error": {"status": 503}, "status": 404}`), failed},
		"different app":       {get(1, `{"error": {"id": "strange"}, "status": 404}`), failed},
		"status as text":      {get(1, `{"error": {}, "status": "404"}`), failed},
		"no status":           {get(1, `{"error": {}}`), failed},
		"no error":            {get(1, `{"status": 404}`), failed},
		"one more field":      {get(1, `{"error": {}, "status": 404, "x": 1}`), failed},
		"two values":          {get(1, answer(t, "missing")+"{}"), failed},

		"list has the ID":    {apps(`[{"id": "app1", "name": "strange", "status": "x"}]`), "the list still has"},
		"list has the name":  {apps(`[{"id": "strange", "name": "run-db", "status": "x"}]`), "the list still has"},
		"no list":            {apps(""), "JSON list"},
		"list with an error": {apps(answer(t, "missing")), "JSON list"},

		"volume exists":        {volumes(answer(t, "volumes")), "the volume of the run still exists"},
		"different volume":     {volumes(`[{"id": "strange"}]`), "different volume"},
		"unknown volume":       {volumes(`[null]`), "different volume"},
		"no volumes":           {volumes(""), "known form"},
		"volumes are null":     {volumes("null"), "not a list"},
		"volumes are an error": {volumes(answer(t, "missing")), "known form"},
	} {
		refuses(t, name, seen().Absent(c.Remains, time.Now()), c.want)
	}

	// Without an earlier observation, a wrong account looks like a cleanup.
	for name, change := range map[string]func(*Live){
		"no volume": func(l *Live) { l.Volume.ID = "" },
		"no pod":    func(l *Live) { l.Pod = "" },
		"no time":   func(l *Live) { l.At = time.Time{} },
		"future":    func(l *Live) { l.At = time.Now().Add(time.Hour) },
	} {
		l := seen()
		change(&l)
		refuses(t, name, l.Absent(good, time.Now()), "earlier observation")
	}
	refuses(t, "nothing", Live{}.Absent(good, time.Now()), "target: ")
}
