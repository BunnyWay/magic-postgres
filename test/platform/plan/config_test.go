package plan

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// releaseImage is the image in the templates. Its tag changes with each release.
var releaseImage = regexp.MustCompile(`bunnyway/magic-postgres:[^"]+`)

// filled returns a template of this repository, with invented values.
func filled(t *testing.T, path string, r *rig, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "..", "..", "templates", path))
	if err != nil {
		t.Fatal(err)
	}
	spec := r.run().Spec
	return strings.NewReplacer(
		"REPLACE_APP_NAME", name, "REPLACE_REGION", spec.Region,
		"REPLACE_DOCKERHUB_REGISTRY_ID", "11", "REPLACE_APP_REGISTRY_ID", "12",
		"REPLACE_S3_ENDPOINT", "https://s3.example.com",
		"REPLACE_STORAGE_ZONE", r.run().ID+"-backup", `"REPLACE_SIZE_GB"`, "5",
		"REPLACE_ALLOWED_IPS", "192.0.2.1", "REPLACE_APP_IMAGE", "ghcr.io/example/app",
		"REPLACE_APP_TAG", "v2", "REPLACE_APP_DIGEST", strings.Repeat("ab", 32),
	).Replace(releaseImage.ReplaceAllLiteralString(string(text), spec.Image))
}

// configured has a zone, and a plan for an app.
func configured(t *testing.T, template Template) (r *rig, name string) {
	t.Helper()
	r = start(t, template)
	r.empty()
	zone, err := r.Plan(platform.Zone, "backup")
	r.ok(err)
	_, err = r.Begin(platform.Zone, zone)
	r.ok(err)
	r.ok(r.list(platform.Zone, "", true, platform.Resource{ID: "z1", Name: zone}))
	name, err = r.Plan(platform.App, "db")
	r.ok(err)
	return r, name
}

// TestTemplates shows that the templates of this repository fit the plan of a
// run, and that a wrong value never does.
func TestTemplates(t *testing.T) {
	for template, path := range map[Template]string{
		Sidecar: "sidecar/app.template.jsonc", Standalone: "standalone/external.template.jsonc", Scale: "standalone/app.template.jsonc",
	} {
		t.Run(string(template), func(t *testing.T) {
			r, name := configured(t, template)
			good := filled(t, path, r, name)
			r.ok(r.CheckConfig(name, []byte(good)))
			r.refused(r.CheckConfig("production", []byte(good)), "plan")
			run := r.run().ID
			for what, c := range map[string][3]string{
				"other name":       {`"name": "` + name, `"name": "production`, "name"},
				"other region":     {`["DE"]`, `["NY"]`, "region"},
				"two regions":      {`["DE"]`, `["DE", "NY"]`, "region"},
				"two instances":    {`"max": 1`, `"max": 2`, "instance"},
				"other tag":        {"magic-postgres:19.0-v2.rc1@", "magic-postgres:19.0-v2.rc2@", "image"},
				"no digest":        {"magic-postgres:19.0-v2.rc1@sha256:0123456789abcdef", "magic-postgres:19.0-v2.rc1", "image"},
				"no registry":      {`"registry": "11"`, `"registry": ""`, "registry"},
				"larger volume":    {`"size": 5`, `"size": 6`, "volume"},
				"size as text":     {`"size": 5`, `"size": "5"`, "form"},
				"other mount":      {`"/var/lib/postgresql"`, `"/data"`, "volume"},
				"second volume":    {`"volumes": [`, `"volumes": [{"name": "b", "mount": "/b", "size": 1},`, "volume"},
				"zone of others":   {`"S3_BUCKET": "` + run + `-backup"`, `"S3_BUCKET": "production"`, "S3_BUCKET"},
				"placeholder":      {`"https://s3.example.com"`, `"REPLACE_S3_ENDPOINT"`, "REPLACE"},
				"password in file": {`"SECRET_POSTGRES_PASSWORD"`, `"hunter2"`, "POSTGRES_PASSWORD"},
				"unknown field":    {`"scaling"`, `"command": "x", "scaling"`, "form"},
				"wrong case":       {`"scaling"`, `"Scaling"`, "form"},
				"field twice":      {`"scaling"`, `"name": "x", "scaling"`, "form"},
				"other version":    {`"2026-05-11"`, `"2027-01-01"`, "version"},
			} {
				bad := strings.Replace(good, c[0], c[1], 1)
				if bad == good {
					t.Fatalf("%s: the template does not have %q", what, c[0])
				}
				err := r.CheckConfig(name, []byte(bad))
				if err == nil || !strings.Contains(err.Error(), c[2]) {
					t.Errorf("%s: want an error with %q, got %v", what, c[2], err)
				}
				if err != nil && strings.Contains(err.Error(), "hunter2") {
					t.Errorf("%s: the error shows a value", what)
				}
			}
		})
	}
	t.Run("public port", func(t *testing.T) {
		r, name := configured(t, Sidecar)
		r.refused(r.CheckConfig(name, []byte(filled(t, "standalone/external.template.jsonc", r, name))), "public")
		r, name = configured(t, Standalone)
		text := filled(t, "standalone/external.template.jsonc", r, name)
		r.refused(r.CheckConfig(name, []byte(strings.Replace(text, "192.0.2.1", "0.0.0.0/0", 1))), "ALLOWED_IPS")
		r.refused(r.CheckConfig(name, []byte(strings.Replace(text, `, { "public": 80, "container": 80 }`, "", 1))), "two public ports")
		r.refused(r.CheckConfig(name, []byte(filled(t, "standalone/app.template.jsonc", r, name))), "public")
	})
	t.Run("no zone", func(t *testing.T) {
		r := start(t, Scale)
		name, err := r.Plan(platform.App, "db")
		r.ok(err)
		r.refused(r.CheckConfig(name, []byte(filled(t, "standalone/app.template.jsonc", r, name))), "S3_BUCKET")
	})
}

// TestBeginNeedsConfig shows that a real app never starts without a checked
// file, and that the command has exactly this file.
func TestBeginNeedsConfig(t *testing.T) {
	r, name := configured(t, Sidecar)
	r.ok(r.list(platform.App, "", true))
	good := []byte(filled(t, "sidecar/app.template.jsonc", r, name))
	for want, file := range map[string]string{
		"needs the completed template": "",
		"form of a template":           "{}{}",
		"instance":                     strings.Replace(string(good), `"max": 1`, `"max": 2`, 1),
		"volume":                       strings.Replace(string(good), `"size": 5`, `"size": 4`, 1),
	} {
		_, err := r.Session.Begin(platform.App, name, []byte(file))
		r.refused(err, want)
		r.state(platform.App, name, Planned)
	}
	// An earlier check does not replace the one at the creation.
	r.ok(r.CheckConfig(name, good))
	_, err := r.Session.Begin(platform.App, name, nil)
	r.refused(err, "needs the completed template")

	c, err := r.Session.Begin(platform.App, name, good)
	r.ok(err)
	if string(c.File()) != string(good) {
		t.Error("the command has a different file")
	}
	c.File()[0] = 'x'
	if string(c.File()) != string(good) {
		t.Error("a caller can change the file")
	}
	if e := r.entry(platform.App, name); e.State != Sent || e.Config != fmt.Sprintf("sha256:%x", sha256.Sum256(good)) {
		t.Errorf("wrong entry %+v", e)
	}

	r = start(t, Sidecar)
	r.empty()
	zone, err := r.Plan(platform.Zone, "backup")
	r.ok(err)
	_, err = r.Session.Begin(platform.Zone, zone, good)
	r.refused(err, "only an app")
	_, err = r.Session.Begin(platform.Zone, zone, nil)
	r.ok(err)
}

// TestSimulatedConfig shows that only a simulation creates an app without a
// file, and that the entry says so. A wrong file is wrong there too.
func TestSimulatedConfig(t *testing.T) {
	c := &clock{now: day}
	s, err := Folder{Dir: t.TempDir(), Now: c.Now}.Start(testSpec(Sidecar), testSpend(1), true)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{Session: s, t: t, clock: c}
	r.ok(r.RecordImage(ImageCheck{At: c.Now(), Digest: testSpec(Sidecar).Digest(), Source: "test"}))
	r.empty()
	name, err := r.Plan(platform.App, "db")
	r.ok(err)
	_, err = r.Session.Begin(platform.App, name, []byte("{}"))
	r.refused(err, "config")
	_, err = r.Session.Begin(platform.App, name, nil)
	r.ok(err)
	if e := r.entry(platform.App, name); !strings.HasPrefix(e.Config, "SIMULATED") {
		t.Errorf("the entry does not say that nobody checked a file: %+v", e)
	}
}
