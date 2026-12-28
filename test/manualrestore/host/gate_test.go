package host

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

const tail = " --profile p --output json"

var s3Host = platform.Regions[0].Zone.S3Host()

// bench has a run folder with a ledger, and a gate that knows the account.
type bench struct {
	*testing.T
	*gate
	book *Ledger
}

func newBench(t *testing.T) *bench {
	t.Helper()
	// The usual folder for tests can be below a folder with a .env.
	dir, err := os.MkdirTemp("/tmp", "drill-gate-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	b := &bench{t, newGate(dir, false), newLedger(Config{Profile: "p", Registry: "42", Region: platform.Regions[0].Apps, GB: 2,
		Image: platform.PublicRepository + ":v1@sha256:" + strings.Repeat("ab", 32)}, "0123abcd", false)}
	b.save()
	b.look()
	return b
}

func (b *bench) save() {
	b.Helper()
	if err := b.book.save(b.dir); err != nil {
		b.Fatal(err)
	}
}

// own sets a resource to Owned.
func (b *bench) own(r *Resource, id string) {
	r.State, r.ID = Owned, id
	if r.Kind == platform.App {
		r.Volume, r.Pod = "v-"+id, "pod-"+id
	}
	b.save()
	b.look()
}

// look gives the gate two lists with the own resources and a foreign one.
func (b *bench) look() {
	apps, zones := `[{"id":"foreign1","name":"production","status":"active"}`, `[{"Id":11,"Name":"production","Region":"DE"}`
	for _, r := range b.book.all() {
		if r.ID != "" && r.Kind == platform.App {
			apps += fmt.Sprintf(`,{"id":%q,"name":%q,"status":"active"}`, r.ID, r.Name)
		} else if r.ID != "" {
			zones += fmt.Sprintf(`,{"Id":%s,"Name":%q,"Region":"DE"}`, r.ID, r.Name)
		}
	}
	b.note(strings.Fields("apps list"+tail), Reply{Out: []byte(apps + "]")})
	b.note(strings.Fields("storage zones list"+tail), Reply{Out: []byte(zones + "]")})
}

func (b *bench) want(ok bool, dir, command string) {
	b.Helper()
	if err := b.permit(dir, strings.Fields(command)); (err == nil) != ok {
		b.Errorf("in %q, %q: %v", dir, command, err)
	}
}

func (b *bench) stage(folder string, files map[string]string) string {
	b.Helper()
	dir := filepath.Join(privateDir, folder)
	os.RemoveAll(filepath.Join(b.dir, dir))
	if err := os.MkdirAll(filepath.Join(b.dir, dir), 0o700); err != nil {
		b.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(b.dir, dir, name), []byte(text), 0o600); err != nil {
			b.Fatal(err)
		}
	}
	return dir
}

func (b *bench) settings(r *Resource, env map[string]string) string {
	b.Helper()
	text, err := b.book.Config.app(r.Name, env)
	if err != nil {
		b.Fatal(err)
	}
	return string(text)
}

func TestGateReads(t *testing.T) {
	b := newBench(t)
	b.own(b.book.Source, "a1")
	for _, c := range []string{"--version", "apps list" + tail, "storage zones list" + tail, "apps show --id a1" + tail,
		"api GET /mc/apps/a1" + tail, "apps volumes list --id a1" + tail, "apps endpoints list --id a1" + tail} {
		b.want(true, emptyDir, c)
		b.want(false, privateDir, c)
		b.want(false, emptyDir, c+" --verbose")
	}
	for _, c := range []string{"", "whoami" + tail, "apps list", "apps list --profile other --output json", "apps show --id foreign1" + tail,
		"api GET /mc/apps/foreign1" + tail, "api GET /storagezone/11" + tail, "api DELETE /mc/apps/a1" + tail, "api GET /mc/apps/a1/.." + tail,
		"apps list --api-key x" + tail, "apps volumes remove v-a1 --id a1 --force" + tail, "storage zones credentials 11 --connection s3" + tail} {
		b.want(false, emptyDir, c)
	}
}

func TestGateZone(t *testing.T) {
	b := newBench(t)
	z := b.book.Zone
	create := "storage zones create " + z.Name + " --region " + string(platform.Regions[0].Zone) + " --tier ssd --s3 --no-link --force" + tail
	b.want(false, emptyDir, create) // The ledger has no intent.
	z.State = Creating
	b.save()
	b.want(false, emptyDir, strings.Replace(create, " --no-link", " --pull-zone --no-link", 1))
	b.want(false, emptyDir, strings.Replace(create, z.Name, "other", 1))

	b.seen[platform.Zone] = []platform.Resource{{ID: "12", Name: z.Name}}
	b.want(false, emptyDir, create) // The name is not free.
	b.note(strings.Fields("storage zones list"+tail), Reply{Out: []byte("null")})
	b.want(false, emptyDir, create) // No list.
	b.note(strings.Fields("storage zones list"+tail), Reply{Out: []byte("[]"), Code: 1})
	b.want(false, emptyDir, create) // A failed list.
	b.look()
	b.want(true, emptyDir, create)
	b.want(false, emptyDir, create)
	b.look()
	b.want(false, emptyDir, create) // Only one time.

	remove := "storage zones delete 50 --force" + tail
	b.own(z, "50")
	b.want(false, emptyDir, remove) // Only the cleanup deletes.
	write, read := b.stage(writeDir, map[string]string{".env": ""}), b.stage(readDir, map[string]string{".env": "", "x": ""})
	secret := "storage zones credentials 50 --connection s3 --save-env" + tail
	readOnly := "storage zones credentials 50 --connection s3 --read-only --save-env" + tail
	b.want(false, write, readOnly)
	b.want(false, write, secret+" --show-secret")
	b.want(false, emptyDir, secret)
	b.want(true, write, secret)
	b.want(false, write, secret)
	b.want(false, read, readOnly) // One more file.

	b.closed = true
	b.want(false, emptyDir, create)
	b.want(false, emptyDir, strings.Replace(remove, "50", "11", 1))
	b.want(false, emptyDir, strings.Replace(remove, "50", z.Name, 1))
	b.seen[platform.Zone] = []platform.Resource{{ID: "50", Name: "renamed"}}
	b.want(false, emptyDir, remove)
	b.seen[platform.Zone] = []platform.Resource{{ID: "51", Name: z.Name}}
	b.want(false, emptyDir, remove)
	b.seen[platform.Zone] = nil
	b.want(false, emptyDir, remove) // It is not in the list.
	b.look()
	b.want(true, emptyDir, remove)
	b.want(false, emptyDir, remove) // A second try needs a new look.
}

func TestGateApps(t *testing.T) {
	b := newBench(t)
	source, destination := b.book.Source, b.book.Destination
	b.own(b.book.Zone, "50")
	deploy := "apps deploy --container db" + tail
	good := map[string]string{".env": "SECRET_X=1234567890", settingsFile: b.settings(source, sourceEnv(s3Host, b.book.Zone.Name))}
	dir := b.stage(source.Dir, good)
	b.want(false, dir, deploy)
	source.State = Creating
	b.save()

	for name, files := range map[string]map[string]string{
		"no secrets":    {settingsFile: good[settingsFile]},
		"linked app":    {settingsFile: good[settingsFile], ".env": "", ".bunny": ""},
		"other address": {".env": "", settingsFile: b.settings(source, sourceEnv("evil.example", b.book.Zone.Name))},
		"address, port": {".env": "", settingsFile: b.settings(source, sourceEnv(s3Host+":444", b.book.Zone.Name))},
		"other zone":    {".env": "", settingsFile: b.settings(source, sourceEnv(s3Host, "production"))},
		"other name":    {".env": "", settingsFile: b.settings(destination, sourceEnv(s3Host, b.book.Zone.Name))},
		"endpoint":      {".env": "", settingsFile: strings.Replace(good[settingsFile], `"endpoints": []`, `"endpoints": ["cdn"]`, 1)},
	} {
		b.stage(source.Dir, files)
		if err := b.permit(dir, strings.Fields(deploy)); err == nil {
			t.Errorf("%s: permitted", name)
		}
	}
	b.stage(source.Dir, good)
	for _, name := range []string{".env", ".bunny", settingsFile} { // The CLI would use it.
		file := filepath.Join(b.dir, name)
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		b.want(false, dir, deploy)
		os.Remove(file)
	}
	os.Chmod(filepath.Join(b.dir, dir, ".env"), 0o644)
	b.want(false, dir, deploy)
	b.stage(source.Dir, good)
	b.want(false, emptyDir, deploy)
	b.want(false, dir, deploy+" --allow-split-volumes")
	b.want(true, dir, deploy)
	b.look()
	b.want(false, dir, deploy)
	b.own(source, "a1")

	// The destination needs the stop of the source, and never gets the write password.
	dir = b.stage(destination.Dir, map[string]string{".env": "", settingsFile: b.settings(destination, destinationEnv())})
	destination.State = Creating
	b.save()
	b.want(false, dir, deploy)
	destination.State = Planned
	b.save()
	b.want(false, emptyDir, "apps delete --id a1 --force"+tail)
	b.want(false, emptyDir, "apps undeploy --id foreign1 --force"+tail)
	b.want(true, emptyDir, "apps undeploy --id a1 --force"+tail)
	destination.State = Creating
	b.save()
	b.look()
	b.stage(destination.Dir, map[string]string{".env": "", settingsFile: b.settings(destination, sourceEnv(s3Host, b.book.Zone.Name))})
	b.want(false, dir, deploy)
	b.stage(destination.Dir, map[string]string{".env": "", settingsFile: b.settings(destination, destinationEnv())})
	b.want(true, dir, deploy)
	b.own(destination, "a2")
	b.want(false, emptyDir, "apps undeploy --id a2 --force"+tail)

	b.closed = true
	b.want(true, emptyDir, "apps undeploy --id a2 --force"+tail)
	b.want(false, emptyDir, "apps delete --id a2 --force"+tail) // No new look.
	b.look()
	b.want(true, emptyDir, "apps delete --id a2 --force"+tail)
}

func TestGateScripts(t *testing.T) {
	b := newBench(t)
	b.own(b.book.Zone, "50")
	b.own(b.book.Source, "a1")
	run := func(ok bool, id, script string) {
		t.Helper()
		args := append(strings.Fields("apps console --id "+id+" --pod pod-"+id+" --container db --profile p -- bash -c"), framed(script))
		if err := b.permit(emptyDir, args); (err == nil) != ok {
			t.Errorf("%s: %.200q: %v", id, script, err)
		}
	}
	sum, part, name := strings.Repeat("ab", 32), strings.Repeat("A", piece), b.book.Zone.Name
	source := []string{statusScript, backupScript, seedScript, jobScript("status", afterJob), jobScript("output", afterJob), jobScript("stop", afterJob),
		partScript("seed.sql", part, ">"), partScript("after-backup.sql", part, ">>"), sumScript("seed.sql", sum)}
	destination := []string{queryScript, partScript("recover.sh", part, ">>"), sumScript("manifest", sum),
		jobScript("status", "pitr"), jobScript("output", "latest"), jobScript("stop", "latest")}
	own := sumScript(jobName, fmt.Sprintf("%x", sha256.Sum256(jobFile)))
	run(true, "a1", own)
	run(false, "a1", sumScript(jobName, sum)) // A different list of jobs.
	run(false, "a1", jobScript("status", "silent"))
	run(false, "a1", jobScript("run", afterJob))
	start := func(id string, r *Resource, job, script string) {
		t.Helper()
		run(false, id, script) // The ledger has no intent.
		r.Jobs = append(r.Jobs, job)
		b.save()
		run(false, id, script+"; id")
		run(false, id, script+" x")
		run(true, id, script)
		run(false, id, script) // Never again.
	}
	start("a1", b.book.Source, afterJob, startScript(b.book.Config, afterJob))
	for _, s := range source {
		run(true, "a1", s)
		run(false, "a1", s+"; id")
		run(false, "a1", "id; "+s)
		run(false, "foreign1", s)
	}
	for _, s := range append(destination, "id", "", partScript("seed.sql", "$(id)", ">"), partScript("../x", part, ">"),
		partScript("seed.sql", strings.Repeat("A", maxTyped), ">")) {
		run(false, "a1", s)
	}
	b.want(true, emptyDir, "apps undeploy --id a1 --force"+tail)
	run(false, "a1", statusScript)

	b.own(b.book.Destination, "a2")
	for _, s := range destination {
		run(true, "a2", s)
	}
	run(true, "a2", own)
	d := b.book.Destination
	start("a2", d, "pitr", startScript(b.book.Config, "pitr", s3Host, name))
	d.Jobs = append(d.Jobs, "latest")
	b.save()
	for _, s := range append(source, startScript(b.book.Config, "other", s3Host, name), startScript(b.book.Config, "latest", "evil.example", name), startScript(b.book.Config, "latest"),
		startScript(b.book.Config, "latest", s3Host+":444", name), startScript(b.book.Config, "latest", s3Host, "production"), startScript(b.book.Config, "pitr", s3Host, name),
		strings.Replace(startScript(b.book.Config, "latest", s3Host, name), "1440", "9999", 1)) {
		run(false, "a2", s)
	}
	run(true, "a2", startScript(b.book.Config, "latest", s3Host, name))
	b.closed = true
	run(false, "a2", queryScript)
}

// TestConnect has what the parts of the base must know about a run. The gate permits each command,
// a local S3 address is only for a rehearsal, and a large run has its own time limits.
func TestConnect(t *testing.T) {
	c := Config{Scale: &scale.Spec{Full: true}}
	d := &Driver{Config: c, Time: Normal, Simulated: true, book: newLedger(c, "0123abcd", true)}
	if d.connect(false); d.shared.Class == base.ClassPlatform {
		t.Error("a rehearsal is a real run for the base")
	}
	d.Simulated = false
	if d.connect(false); d.shared.Class != base.ClassPlatform {
		t.Error("a real run is a rehearsal for the base")
	}
	// Without a ledger in its folder, the gate permits nothing.
	d.Dir = t.TempDir()
	d.connect(false)
	if _, err := d.shared.Call(t.Context(), emptyDir, time.Second, []string{"--version"}, ""); err == nil || err.Error() != "the folder has no ledger" {
		t.Errorf("the base does not ask the gate: %v", err)
	}
	if d.enlarge(nil); d.shared.Time != d.Time || d.Time.Gone != 3*Normal.Gone {
		t.Errorf("the base has the limits %+v, and not %+v", d.shared.Time, d.Time)
	}
}

// TestLaunchSecret has a password that is lost, or is no password. The app must not start with a
// random one.
func TestLaunchSecret(t *testing.T) {
	for _, value := range []string{"", "https://a.example/key"} {
		err := new(Driver).launch(t.Context(), nil, nil, map[string]string{"SECRET_X": value})
		if err == nil || err.Error() != "SECRET_X has no usable value" {
			t.Errorf("%q: %v", value, err)
		}
	}
}

// TestGateLedger shows that a damaged ledger permits nothing.
func TestGateLedger(t *testing.T) {
	for name, change := range map[string]func(*Ledger){
		"other run":     func(l *Ledger) { l.Run = "production" },
		"other name":    func(l *Ledger) { l.Zone.Name = "production" },
		"option as ID":  func(l *Ledger) { l.Source.State, l.Source.ID = Owned, "--force" },
		"name as ID":    func(l *Ledger) { l.Zone.State, l.Zone.ID = Owned, "production" },
		"path as pod":   func(l *Ledger) { l.Source.State, l.Source.ID, l.Source.Pod = Owned, "a1", "../x" },
		"no ID":         func(l *Ledger) { l.Zone.State = Owned },
		"other volume":  func(l *Ledger) { l.Source.State, l.Source.ID, l.Source.Other = Owned, "a1", "v-2" },
		"ID too early":  func(l *Ledger) { l.Zone.State, l.Zone.ID = Creating, "50" },
		"unknown state": func(l *Ledger) { l.Zone.State = "ready" },
		"foreign image": func(l *Ledger) { l.Config.Image = "docker.io/x/y:1@sha256:" + strings.Repeat("ab", 32) },
		"job too early": func(l *Ledger) { l.Source.Jobs = []string{afterJob} },
		"unknown job":   func(l *Ledger) { l.Source.State, l.Source.ID, l.Source.Jobs = Owned, "a1", []string{"pitr"} },
		"job twice": func(l *Ledger) {
			l.Destination.State, l.Destination.ID, l.Destination.Jobs = Owned, "a2", []string{"pitr", "pitr"}
		},
		"too much space":        func(l *Ledger) { l.Config.GB = 80 },
		"sent by a small drill": func(l *Ledger) { l.Sent = []string{backupsDir} },
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.want(true, emptyDir, "--version")
			change(b.book)
			b.save()
			b.want(false, emptyDir, "--version")
		})
	}
}

// TestGateScale shows that the large run permits only its own commands, in their order.
func TestGateScale(t *testing.T) {
	b := newBench(t)
	c := b.book.Config
	b.book.Config = ScaleConfig(c.Profile, c.Registry, scale.Spec{Size: 75e6, Seed: "magic", Disposable: true, Region: string(platform.Regions[0].Apps), Runtime: runtime, Image: c.Image,
		SourceVolume: 2e9, RestoreVolume: 2e9, VolumeSpeed: 10e6, MaxHours: 1, Budget: &scale.Budget{Currency: "USD", Limit: 1, Allowance: &scale.Allowance{USD: 1, Source: "test"}}})
	source, destination, zone := b.book.Source, b.book.Destination, b.book.Zone
	b.own(zone, "50")
	run := func(ok bool, r *Resource, script string) {
		t.Helper()
		args := []string{"apps", "console", "--id", r.ID, "--pod", r.Pod, "--container", container, "--profile", "p", "--", "bash", "-c", framed(script)}
		if err := b.permit(emptyDir, args); (err == nil) != ok {
			t.Errorf("%.90s: %v", script, err)
		}
	}
	args := func(ok bool, list []string) {
		t.Helper()
		if err := b.permit(emptyDir, list); (err == nil) != ok {
			t.Errorf("%q: %v", list, err)
		}
	}
	const deploy = "apps deploy --container db" + tail
	// The source starts without a setting for S3.
	source.State = Creating
	b.save()
	b.want(false, b.stage(source.Dir, map[string]string{".env": "", settingsFile: b.settings(source, sourceEnv(s3Host, zone.Name))}), deploy)
	b.want(true, b.stage(source.Dir, map[string]string{".env": "", settingsFile: b.settings(source, loadEnv())}), deploy)
	b.own(source, "a1")

	lines := map[string]string{"BACKUPS": "on", "BACKUP_PASSPHRASE": "12345678", "S3_BUCKET": zone.Name, "S3_ENDPOINT": s3Host, "S3_SECRET_KEY": "12345678"}
	push := func(ok bool, name, value string) {
		t.Helper()
		text := ""
		for n, v := range lines {
			if n == name {
				v = value
			}
			text += n + "=" + v + "\n"
		}
		b.stage(backupsDir, map[string]string{backupsFile: text})
		b.look()
		args(ok, pushArgs(b.gate.dir, "p", source))
	}
	push(false, "", "") // Before the load.
	const undeploy, remove = "apps undeploy --id a1 --force" + tail, "apps delete --id a1 --force" + tail
	for _, r := range []*Resource{source, destination} {
		if r == destination {
			b.look()
			b.want(true, emptyDir, undeploy)
			b.look()
			b.want(true, emptyDir, remove)
			b.look()
			destination.State = Creating
			b.save()
			env := copyEnv(s3Host, zone.Name, "a1")
			folder := b.stage(destination.Dir, map[string]string{".env": "", settingsFile: b.settings(destination, env)})
			b.want(false, folder, deploy) // The source is not gone.
			source.State = Gone
			b.save()
			b.want(false, b.stage(destination.Dir, map[string]string{".env": "", settingsFile: b.settings(destination, copyEnv(s3Host, zone.Name, "a9"))}), deploy)
			b.want(true, b.stage(destination.Dir, map[string]string{".env": "", settingsFile: b.settings(destination, env)}), deploy)
			b.own(destination, "a2")
		}
		files, err := b.book.Config.scaleFiles(r == source)
		if err != nil {
			t.Fatal(err)
		}
		for name, text := range files {
			run(true, r, sumScript(name, fmt.Sprintf("%x", sha256.Sum256(text))))
			run(false, r, sumScript(name, fmt.Sprintf("%x", sha256.Sum256(append(text, ' ')))))
		}
		for _, job := range b.book.jobs(r) {
			start := startScript(b.book.Config, job)
			run(false, r, start) // Not in the ledger.
			r.Jobs = append(r.Jobs, job)
			b.save()
			run(false, r, strings.TrimPrefix(start, "DRILL_FLOOR=120000000 "))
			run(true, r, start)
			run(false, r, start)
			if job == loadPartsJob {
				b.book.Sent = []string{backupsDir}
				b.save()
				push(false, "S3_BUCKET", "other")
				push(false, "S3_ENDPOINT", "evil.example")
				push(false, "BACKUPS", "off")
				b.book.Sent = nil
				b.save()
				push(false, "", "") // Not in the ledger.
				b.book.Sent = []string{backupsDir}
				b.save()
				push(true, "", "")
				push(false, "", "")
			}
			if job != archivedJob && r == source {
				b.look()
				b.want(false, emptyDir, undeploy)
				b.want(false, emptyDir, remove)
			}
		}
		run(true, r, RoomScript)
		run(true, r, statusScript)
		run(false, r, backupScript)
		run(r == destination, r, firstScript)
		run(r == source, r, orderScript("7"))
		for _, wrong := range []string{orderScript("7"), orderScript("0"), orderScript("99999"), orderScript("8; id"), orderScript("8") + " ", orderScript("8 -c x")} {
			run(false, r, wrong)
		}
		run(r == source, r, jobScript("status", tailJob))
		run(false, r, jobScript("status", "latest"))
		run(true, r, partOutputScript(checkPartsJob, 9))
		for _, wrong := range []string{partOutputScript(checkPartsJob, 100), partOutputScript(loadPartsJob, 0), jobScript("part", checkPartsJob), partOutputScript(checkPartsJob, 1) + "; id"} {
			run(false, r, wrong)
		}
		args(r == destination, logArgs("p", r, codeNeeded))
		args(false, logArgs("p", r, "password"))
	}
	code := strings.Repeat("A", 26)
	args(false, approveArgs("p", source, "a1/a1/"+code))
	b.look()
	args(false, approveArgs("p", destination, "a2/a1/"+code)) // Not in the ledger.
	b.book.Sent = append(b.book.Sent, applog.ApprovalName)
	b.save()
	for _, value := range []string{"a1/a1/" + code, "a2/a2/" + code, "a2/a1/" + code + "A", "a2/a1/" + code + "\n", "x"} {
		b.look()
		args(false, approveArgs("p", destination, value))
	}
	b.look()
	args(true, approveArgs("p", destination, "a2/a1/"+code))
	b.look()
	args(false, approveArgs("p", destination, "a2/a1/"+code))
	b.want(false, emptyDir, "apps undeploy --id a2 --force"+tail)
	b.want(false, emptyDir, "storage zones delete 50 --force"+tail)

	// The gate of a new driver knows only the ledger and the journal.
	b.gate = newGate(b.gate.dir, false)
	b.gate.resume(b.book, scale.Journal{Orders: []scale.Order{{N: 7}}, Lost: time.Now()})
	run(true, destination, jobScript("status", checkPartsJob))
	run(false, destination, startScript(b.book.Config, checkPartsJob))
	b.look()
	args(false, approveArgs("p", destination, "a2/a1/"+code))
	b.want(false, b.stage(destination.Dir, map[string]string{".env": "", settingsFile: b.settings(destination, copyEnv(s3Host, zone.Name, "a1"))}), deploy)
	source.State = Owned
	b.save()
	b.gate = newGate(b.gate.dir, false)
	b.gate.resume(b.book, scale.Journal{Orders: []scale.Order{{N: 7}}})
	run(true, source, jobScript("status", loadPartsJob))
	run(true, source, orderScript("8"))
	run(false, source, orderScript("7"))
	for _, job := range source.Jobs {
		run(false, source, startScript(b.book.Config, job))
	}
	destination.State, destination.ID, destination.Volume, destination.Pod, destination.Jobs = Planned, "", "", "", nil
	b.book.Sent = b.book.Sent[:1]
	source.Jobs = source.Jobs[:1]
	b.save()
	push(false, "", "")
	b.want(false, b.stage(source.Dir, map[string]string{".env": "", settingsFile: b.settings(source, loadEnv())}), deploy)
}

// TestGateLoss: the source ends one time, by the exact script, and only then it can be
// deleted. The destination comes only after the source is gone.
func TestGateLoss(t *testing.T) {
	b := newBench(t)
	c := b.book.Config
	b.book.Config = LossConfig(rpo.Spec{Class: rpo.Platform, Profile: c.Profile, Registry: c.Registry, Image: c.Image, Minutes: 60, Cleanup: 60, Allowance: 5})
	b.book = newLedger(b.book.Config, b.book.Config.Loss.Run, false)
	source, destination := b.book.Source, b.book.Destination
	b.own(b.book.Zone, "50")
	b.own(source, "a1")
	run := func(ok bool, r *Resource, script string) {
		t.Helper()
		args := []string{"apps", "console", "--id", r.ID, "--pod", r.Pod, "--container", container, "--profile", "p", "--", "bash", "-c", framed(script)}
		if err := b.permit(emptyDir, args); (err == nil) != ok {
			t.Errorf("%.90q: %v", script, err)
		}
	}
	files := func(r *Resource) {
		t.Helper()
		list, err := b.book.Config.lossFiles(r == source)
		if err != nil {
			t.Fatal(err)
		}
		for name, text := range list {
			run(true, r, sumScript(name, fmt.Sprintf("%x", sha256.Sum256(text))))
			run(false, r, sumScript(name, fmt.Sprintf("%x", sha256.Sum256(append(text, ' ')))))
		}
	}
	files(source)
	// The writer of a slow run has its own exact file.
	slow := *b.book.Config.Loss
	slow.PauseMS = 3000
	list, err := Config{Loss: &slow}.lossFiles(true)
	if err != nil || string(list[streamName]) != scale.StreamScript(200, 3*time.Second) {
		t.Fatal(err, string(list[streamName]))
	}
	stream := sumScript(streamName, fmt.Sprintf("%x", sha256.Sum256(list[streamName])))
	run(false, source, stream)
	b.book.Config.Loss.PauseMS = slow.PauseMS
	b.save()
	run(true, source, stream)
	end, err := rpo.CrashScript("7500000000000000001")
	other, err2 := rpo.CrashScript("7500000000000000002")
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	run(false, source, end) // The ledger does not know the database.
	b.book.SystemID = "7500000000000000001"
	b.save()
	run(false, source, other)
	run(false, source, end+"id")
	run(false, source, writerScript+" -c x")
	run(false, source, orderScript("1"))
	run(false, source, RoomScript)
	run(true, source, writerScript)
	run(false, source, writerScript)
	run(true, source, rpo.LookScript)
	run(false, source, rpo.LookScript+"id")
	const undeploy, remove = "apps undeploy --id a1 --force" + tail, "apps delete --id a1 --force" + tail
	b.want(false, emptyDir, undeploy)
	b.want(false, emptyDir, remove)
	run(true, source, end)
	run(false, source, end)
	run(true, source, rpo.LookScript)
	b.want(true, emptyDir, undeploy)
	b.look()
	b.want(true, emptyDir, remove)
	b.look()
	run(false, source, rpo.LookScript)

	// A stopped source is not enough for the destination.
	destination.State = Creating
	b.save()
	folder := b.stage(destination.Dir, map[string]string{".env": "", settingsFile: b.settings(destination, destinationEnv())})
	b.want(false, folder, "apps deploy --container db"+tail)
	source.State = Gone
	b.save()
	b.want(true, folder, "apps deploy --container db"+tail)
	b.own(destination, "a2")
	files(destination)
	for _, script := range []string{writerScript, rpo.LookScript, end, statusScript, backupScript} {
		run(false, destination, script)
	}
	b.want(false, emptyDir, "apps undeploy --id a2 --force"+tail)
	b.want(false, emptyDir, "apps delete --id a2 --force"+tail)
	b.want(false, emptyDir, "storage zones delete 50 --force"+tail)
}

// fullConfig is the example of the repository with the numbers of 80 GB.
func fullConfig(t *testing.T) Config {
	t.Helper()
	text, err := os.ReadFile("scale.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var s scale.Spec
	if err := json.Unmarshal(text, &s, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	s.Full, s.Size, s.SourceVolume, s.RestoreVolume, s.MaxHours = true, scale.FullSize, scale.FullVolume, scale.FullVolume, scale.FullHours
	s.Region = string(platform.Regions[0].Apps)
	s.Image = platform.PublicRepository + ":test@sha256:" + strings.Repeat("ab", 32)
	s.Budget.Limit, s.Budget.Allowance = 270, &scale.Allowance{USD: 270, Source: "test"}
	c := ScaleConfig("p", "42", s)
	if err := c.Check(); err != nil {
		t.Fatal(err)
	}
	return c
}

// TestSpace has times without a look. The free space is always large, and never an excuse.
func TestSpace(t *testing.T) {
	good := sample{volume: 100e9, used: 1e9, free: 92e9, now: 2000, began: 1000, last: 1999, looks: 9, pause: 3, most: 1e9, least: 92e9}
	for name, c := range map[string]struct {
		change func(*sample)
		pause  int64
	}{
		"no command arrived for an hour": {func(v *sample) { v.now, v.last = v.now+3600, v.last+3600 }, 3},
		"the program stood still":        {func(v *sample) { v.pause = 141 }, 141},
		"the program ended":              {func(v *sample) { v.now += 200 }, 201},
		"a new container, soon":          {func(v *sample) { v.now, v.began, v.last = 2101, 2100, 2101 }, 101},
		"a new container, late":          {func(v *sample) { v.now, v.began, v.last = 2141, 2140, 2141 }, 141},
	} {
		s := Space{LeastFree: 92e9, Ended: time.Unix(990, 0)}
		if err := s.add(good); err != nil || s.Pause != 10 {
			t.Fatalf("%v %+v", err, s)
		}
		s.Pause = 0
		v := good
		c.change(&v)
		err := s.add(v)
		if _, final := errors.AsType[fatal](err); final != (c.pause > maxPause) || s.Pause != c.pause {
			t.Errorf("%s: %v %+v", name, err, s)
		}
	}
}

// TestRoomScript proves that the looks continue without the driver, and only in one program.
func TestRoomScript(t *testing.T) {
	SkipSlow(t)
	t.Parallel()
	dir := t.TempDir()
	script := strings.NewReplacer(Inside, dir, "/var/lib/postgresql", dir).Replace(RoomScript)
	look := func() sample {
		t.Helper()
		out, err := exec.Command("/bin/bash", "-c", "set -euo pipefail; "+script).Output()
		v, bad := parseSample(string(out))
		if err != nil || bad != nil {
			t.Fatalf("%v %v %q", err, bad, out)
		}
		return v
	}
	first := look()
	time.Sleep(5 * time.Second)
	if v := look(); v.began != first.began || v.looks < first.looks+2 || v.volume != first.volume || v.most < first.most || v.least > first.least || v.now-v.last > 3 {
		t.Errorf("%+v, and then %+v", first, v)
	}
	if err := os.Rename(dir+"/room", dir+"/gone"); err != nil { // Its folder is the only thing that keeps it.
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	files, _ := filepath.Glob("/proc/[0-9]*/environ")
	for _, f := range files {
		if text, _ := os.ReadFile(f); strings.Contains(string(text), "d="+dir+"/room\x00") {
			t.Errorf("the program did not end: %s", f)
		}
	}
}

// TestScaleSize calculates with the measured numbers of the runs with recover.sh, and one
// connection. With them, the image needs the same time at most.
func TestScaleSize(t *testing.T) {
	small := Config{GB: 30, Scale: &scale.Spec{Size: 10e9, Seed: "magic", SourceVolume: 30e9, RestoreVolume: 30e9}}
	if l, head, waiting := small.split(); l.Chunks != 298 || head != 284 || waiting != 2000 {
		t.Errorf("%d chunks, %d before the backup, %d files", l.Chunks, head, waiting)
	}
	c := fullConfig(t)
	l, head, waiting := c.split()
	if l.Chunks != 2388 || head != 2348 || waiting != 512 {
		t.Errorf("%d chunks, %d before the backup, %d files", l.Chunks, head, waiting)
	}
	line := len("chunk=2387 17000:-300:-16500:-  \n") + 3*24
	if n := l.Chunks*line + 4<<10; n > maxFullOutput || n < maxJobOutput || partLines*line > 28<<10 || n/(partLines*line) > 99 || 298*line+4<<10 > maxJobOutput {
		t.Errorf("the output can have %d bytes", n)
	}
	for _, source := range []bool{true, false} {
		files, err := c.scaleFiles(source)
		if err != nil {
			t.Fatal(err)
		}
		for name, text := range files {
			if len(text) > 8<<10 {
				t.Errorf("%s has %d bytes, so its copy needs many commands", name, len(text))
			}
		}
	}
	for _, m := range []struct {
		c    Config
		step string
		took float64
	}{
		{small, loadPartsJob, 3505}, {small, scheduled, 816}, {small, tailJob, 195}, {small, checkPartsJob, 897}, {small, approved, 1750},
		{c, loadPartsJob, 27566}, {c, scheduled, 7736}, {c, tailJob, 526}, {c, checkPartsJob, 8300}, {c, approved, 8087 + 463},
	} {
		if limit := m.c.limit(m.step).Seconds(); limit < 1.5*m.took || limit > 50400 {
			t.Errorf("%s took %v seconds, and the limit is %v", m.step, m.took, limit)
		}
	}
	if hours := c.Scale.MaxHours + c.cleanupLimit().Hours(); hours >= 24 {
		t.Errorf("%v hours, but the run must be shorter than the test of 24 hours", hours)
	}
}
