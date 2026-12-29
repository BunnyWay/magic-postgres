package image

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/test/docker"
)

// TestImageSettings compares the built image with the settings. The platform
// reads both parts, and suggests variables and endpoints from them.
func TestImageSettings(t *testing.T) {
	image, _ := build(t)
	out, err := exec.Command("docker", "image", "inspect", "-f", "{{json .Config}}", image).Output()
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Env          []string
		ExposedPorts map[string]any
	}
	if err := json.Unmarshal(out, &config); err != nil {
		t.Fatal(err)
	}
	// The other variables are from the official image.
	others := []string{"PATH", "GOSU_VERSION", "LANG", "PG_MAJOR", "PG_VERSION", "PGDATA"}
	got := slices.DeleteFunc(config.Env, func(line string) bool {
		name, _, _ := strings.Cut(line, "=")
		return slices.Contains(others, name)
	})
	if want := settings.Env(); !slices.Equal(got, want) {
		t.Errorf("ENV is\n%q, want\n%q", got, want)
	}
	if !slices.Contains(got, "ALLOWED_IPS=0.0.0.0/0") {
		t.Error("ENV does not permit everybody")
	}
	if slices.ContainsFunc(got, func(line string) bool { return strings.HasPrefix(line, settings.ACMEDirectory) }) {
		t.Error("ENV has a setting that is only for tests")
	}
	if _, ok := config.ExposedPorts["5432/tcp"]; !ok || len(config.ExposedPorts) != 1 {
		t.Errorf("the ports are %v", config.ExposedPorts)
	}
}

// TestImageLabels reads the labels from the built image. The platform shows them.
func TestImageLabels(t *testing.T) {
	image, _ := build(t)
	out, err := exec.Command("docker", "image", "inspect", "-f", "{{json .Config.Labels}}", image).Output()
	if err != nil {
		t.Fatal(err)
	}
	var labels map[string]string
	if err := json.Unmarshal(out, &labels); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"title":       "Magic Postgres",
		"description": "Tested Postgres 19 for Magic Containers, ready to use. Unofficial bunny.net project. Issues welcome.",
		"source":      "https://github.com/BunnyWay/magic-postgres",
		"licenses":    "MIT",
	} {
		if got := labels["org.opencontainers.image."+name]; got != want {
			t.Errorf("the label %s is %q, want %q", name, got, want)
		}
	}
}

// TestSettingsFromFiles has only files, also for each setting that has a
// default in ENV of the image.
func TestSettingsFromFiles(t *testing.T) {
	s := S3(t)
	t.Parallel()
	files := map[string]string{
		"POSTGRES_USER": "shop", "POSTGRES_PASSWORD": Password, "POSTGRES_DB": "orders",
		"S3_ENDPOINT": fmt.Sprintf("%s:%d", s3Host, s.Port), "S3_BUCKET": s3Zone, "S3_SECRET_KEY": s3Key,
		"BACKUPS": "on", "BACKUP_DAYS": "7", "BACKUP_INTERVAL": "5s", "BACKUP_NAME": "files", "BACKUP_PASSPHRASE": "a-passphrase",
		"AUTO_RESTORE": "off", "POSTGRES_CONFIG": "work_mem = '9MB'",
	}
	o := Options{Volume: docker.Volume(t), S3: s, Env: map[string]string{}, Files: map[string][]byte{}}
	for name, value := range files {
		o.Env[name+"_FILE"], o.Files["/settings/"+name] = "/settings/"+name, []byte(value+"\n")
	}
	// Without these, the test tools set the values.
	for _, name := range []string{"S3_ENDPOINT", "S3_BUCKET", "S3_SECRET_KEY", "BACKUP_NAME"} {
		o.Env[name] = ""
	}
	d := Run(t, o)
	d.User, d.Password, d.Name = "shop", Password, "orders"
	d.Wait()
	if got := d.Query("select current_user || ' ' || current_database() || ' ' || current_setting('work_mem') || ' ' || current_setting('archive_timeout')"); got != "shop orders 9MB 5s" {
		t.Errorf("got %q", got)
	}
	// No program of Postgres gets a variable of ENV, also not an empty one.
	d.Query("create table env (line text)")
	d.Query("copy env from program 'env'")
	env := "\n" + d.Query("select string_agg(line, e'\\n') from env")
	contains(t, env, "\nPATH=")
	for _, setting := range settings.All {
		if strings.Contains(env, "\n"+setting.Name) {
			t.Errorf("Postgres has %s in its environment", setting.Name)
		}
	}
	contains(t, d.Logs(), "Backups: on. The place in S3 is /magic-postgres/files/repo.")
	waitFor(t, d, fullDone, 1, time.Minute)
	expect(t, d, "status", 10*time.Second, "BACKUP_DAYS (7)")
	if config := root(t, d, "cat /run/magic-postgres/backup.conf"); !strings.Contains(config, "a-passphrase") {
		t.Error("the backups are not encrypted")
	}
	d.Stop()

	// The backup exists now, so an empty volume shows AUTO_RESTORE.
	o.Volume = docker.Volume(t)
	contains(t, Refused(t, o), "REFUSED MP402")

	// SORT_ORDER has a default too, but no new database can have another order yet.
	contains(t, Refused(t, Options{Volume: docker.Volume(t), Files: map[string][]byte{"/order": []byte("sv\n")},
		Env: with(normal, "SORT_ORDER_FILE", "/order")}), "REFUSED MP209")
}
