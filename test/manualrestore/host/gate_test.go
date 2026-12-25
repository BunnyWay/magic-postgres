package host

import (
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

const tail = " --profile p --output json"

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
	b := &bench{t, newGate(dir, false), newLedger(Config{Profile: "p", Registry: "1249", GB: 2,
		Image: platform.Repository + ":v1@sha256:" + strings.Repeat("ab", 32)}, "0123abcd", false)}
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
	create := "storage zones create " + z.Name + " --region DE --tier ssd --s3 --no-link --force" + tail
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
		args := append(strings.Fields("apps exec --id "+id+" --pod pod-"+id+" --container db --profile p -- bash -c"), framed(script))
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

// TestGateLedger shows that a damaged ledger permits nothing.
func TestGateLedger(t *testing.T) {
	for name, change := range map[string]func(*Ledger){
		"other run":     func(l *Ledger) { l.Run = "production" },
		"other name":    func(l *Ledger) { l.Zone.Name = "production" },
		"option as ID":  func(l *Ledger) { l.Source.State, l.Source.ID = Owned, "--force" },
		"name as ID":    func(l *Ledger) { l.Zone.State, l.Zone.ID = Owned, "production" },
		"path as pod":   func(l *Ledger) { l.Source.State, l.Source.ID, l.Source.Pod = Owned, "a1", "../x" },
		"no ID":         func(l *Ledger) { l.Zone.State = Owned },
		"ID too early":  func(l *Ledger) { l.Zone.State, l.Zone.ID = Creating, "50" },
		"unknown state": func(l *Ledger) { l.Zone.State = "ready" },
		"foreign image": func(l *Ledger) { l.Config.Image = "docker.io/x/y:1@sha256:" + strings.Repeat("ab", 32) },
		"job too early": func(l *Ledger) { l.Source.Jobs = []string{afterJob} },
		"unknown job":   func(l *Ledger) { l.Source.State, l.Source.ID, l.Source.Jobs = Owned, "a1", []string{"pitr"} },
		"job twice": func(l *Ledger) {
			l.Destination.State, l.Destination.ID, l.Destination.Jobs = Owned, "a2", []string{"pitr", "pitr"}
		},
		"too much space": func(l *Ledger) { l.Config.GB = 80 },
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

// TestGateScale shows that the large run permits only its own files and orders.
func TestGateScale(t *testing.T) {
	b := newBench(t)
	spent := 0.0
	c := b.book.Config
	b.book.Config = ScaleConfig(c.Profile, c.Registry, scale.Spec{Size: 75e6, Seed: "magic", Disposable: true, Region: region, Runtime: runtime, Image: c.Image,
		SourceVolume: 2e9, RestoreVolume: 2e9, VolumeSpeed: 10e6, MaxHours: 1, Budget: &scale.Budget{Currency: "USD", Limit: 1, Spent: &spent,
			SpentBasis: scale.SpentAllocated, SpentSource: "test", Allowance: &scale.Allowance{USD: 1, Source: "test"}}})
	source, destination := b.book.Source, b.book.Destination
	b.own(source, "a1")
	run := func(ok bool, r *Resource, script string) {
		t.Helper()
		args := []string{"apps", "exec", "--id", r.ID, "--pod", r.Pod, "--container", container, "--profile", "p", "--", "bash", "-c", framed(script)}
		if err := b.permit(emptyDir, args); (err == nil) != ok {
			t.Errorf("%.90s: %v", script, err)
		}
	}
	for _, r := range []*Resource{source, destination} {
		if r == destination {
			for _, job := range []string{loadJob, archivedJob, afterJob, tailJob, checkSourceJob} {
				source.Jobs = append(source.Jobs, job)
			}
			b.save()
			b.want(true, emptyDir, "apps undeploy --id a1 --force"+tail)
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
		run(false, r, startScript(b.book.Config, watchJob)) // Not in the ledger.
		r.Jobs = append(r.Jobs, watchJob)
		b.save()
		run(true, r, startScript(b.book.Config, watchJob))
		run(false, r, startScript(b.book.Config, watchJob))
		run(true, r, jobScript("peak", watchJob))
		run(false, r, jobScript("peak", loadJob))
		run(r == source, r, orderScript("7"))
		for _, wrong := range []string{orderScript("7"), orderScript("0"), orderScript("99999"), orderScript("8; id"), orderScript("8") + " ", orderScript("8 -c x")} {
			run(false, r, wrong)
		}
		run(r == destination, r, jobScript("status", checkCopyJob))
		run(false, r, jobScript("status", "pitr"))
	}
}

// TestGateLoss: the source ends one time, by the exact script, and only then it can be
// deleted. The destination comes only after the source is gone.
func TestGateLoss(t *testing.T) {
	b := newBench(t)
	c, outside := b.book.Config, 1.0
	b.book.Config = LossConfig(rpo.Spec{Class: rpo.Platform, Profile: c.Profile, Registry: c.Registry, Image: c.Image, Minutes: 60, Cleanup: 60, Allowance: 5, Outside: &outside})
	b.book = newLedger(b.book.Config, b.book.Config.Loss.Run, false)
	source, destination := b.book.Source, b.book.Destination
	b.own(b.book.Zone, "50")
	b.own(source, "a1")
	run := func(ok bool, r *Resource, script string) {
		t.Helper()
		args := []string{"apps", "exec", "--id", r.ID, "--pod", r.Pod, "--container", container, "--profile", "p", "--", "bash", "-c", framed(script)}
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
	run(false, source, jobScript("peak", watchJob))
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

// TestScaleSize uses the numbers of the real 10 GB run, but loads nothing.
func TestScaleSize(t *testing.T) {
	c := Config{GB: 30, Scale: &scale.Spec{Size: 10e9, Seed: "magic"}}
	l, head, waiting := c.split()
	if l.Chunks != 298 || head != 284 || waiting != 2000 {
		t.Errorf("%d chunks, %d before the backup, %d files", l.Chunks, head, waiting)
	}
	// The longest output of a job has one line for each chunk, and the orders.
	line := "chunk=297 17000:-" + strings.Repeat("9", 24) + " 300:-" + strings.Repeat("9", 24) + " 16500:-" + strings.Repeat("9", 24) + "\n"
	if n := l.Chunks*len(line) + 4<<10; n > maxJobOutput {
		t.Errorf("the output can have %d bytes, and the limit is %d", n, maxJobOutput)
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
	// The jobs must fit into the limit of job.sh, and end before the job that watches.
	for job, limit := range scaleLimits {
		if limit > scaleLimits[watchJob] || limit < time.Hour {
			t.Errorf("%s: %v", job, limit)
		}
	}
	if scaleLimits[watchJob] < maxScaleHours*time.Hour || scaleLimits[watchJob].Seconds() > 50400 {
		t.Errorf("the watch ends too early, or job.sh refuses it")
	}
}

// fullConfig has the 80 GB specification of the repository, with a signature.
func fullConfig(t *testing.T) Config {
	t.Helper()
	text, err := os.ReadFile("scale-80gb.json")
	if err != nil {
		t.Fatal(err)
	}
	var s scale.Spec
	if err := json.Unmarshal(text, &s, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	c := ScaleConfig("p", "1249", s)
	if err := c.Check(); err == nil || strings.Count(err.Error(), "\n- ") != 1 || !strings.Contains(err.Error(), "signed_off") {
		t.Errorf("only the signature must be missing: %v", err)
	}
	s.Full.SignedOff = "test"
	if err := c.Check(); err != nil {
		t.Fatal(err)
	}
	return c
}

// TestFullSize calculates with the measured numbers of the 10 GB run.
func TestFullSize(t *testing.T) {
	c := fullConfig(t)
	l, head, waiting := c.split()
	if l.Chunks != 2388 || head != 2348 || waiting != 512 {
		t.Errorf("%d chunks, %d before the backup, %d files", l.Chunks, head, waiting)
	}
	line := len("chunk=2387 17000:-300:-16500:-  \n") + 3*24
	if n := l.Chunks*line + 4<<10; n > maxFullOutput || n < maxJobOutput || partLines*line > 28<<10 || n/(partLines*line) > 99 {
		t.Errorf("the output can have %d bytes", n)
	}
	const factor = 2388.0 / 298
	for job, seconds := range map[string]float64{loadJob: 3505.328 / 284 * 2348, archivedJob: 60, tailJob: 194.871 / 14 * 40,
		checkSourceJob: 897.086 * factor, "latest": 1750 * factor, checkCopyJob: 897.086 * factor} {
		if limit := c.limit(job).Seconds(); limit < 1.7*seconds || limit > 50400 {
			t.Errorf("%s: %v seconds are expected, and the limit is %v", job, seconds, limit)
		}
	}
	if c.backupLimit().Seconds() < 1.7*816*factor || c.limit(watchJob).Seconds() < c.Scale.MaxHours*3600 || c.limit(watchJob).Seconds() > 136800 {
		t.Error("the limit of the backup or of the watch is wrong")
	}
	if c.Scale.MaxHours+fullCleanup.Hours() > c.Scale.Full.LifetimeHours {
		t.Error("the cleanup can end after the signed lifetime")
	}
}

// TestRecoverRule compares the rules of the real recover.sh with the bounds, and with
// the empty volume of the live preflight.
func TestRecoverRule(t *testing.T) {
	script, err := os.ReadFile("../recover.sh")
	if err != nil {
		t.Fatal(err)
	}
	c := fullConfig(t)
	r := c.Scale.Room()
	const measured = 92779204608
	n, err := recoverWants(script, r)
	if err != nil || n != 91756328424 || n < r.Copy || n > measured {
		t.Errorf("%d %v", n, err)
	}
	// Both ways to calculate must use the same data after the backup. A step of 1 is
	// from the rounding.
	if diff := r.Backup + boundedTail + boundedChanges + 256<<20 + scale.FullFloor - r.Copy; diff < -1 || diff > 1 {
		t.Errorf("the parts and the bound have a difference of %d", diff)
	}
	if err := c.Fits(script); err != nil {
		t.Error(err)
	}
	text := string(script)
	for name, wrong := range map[string]string{
		"nothing":        "",
		"no usual rule":  strings.Replace(text, usualRule, "\n", 1),
		"smaller factor": strings.Replace(text, "size * 2 +", "size +", 1),
		"no bounds":      strings.Replace(text, boundedRule(r), "\n", 1),
		"two bounds":     text + boundedRule(r),
		"smaller floor":  strings.Replace(text, "bound_floor=6000000000", "bound_floor=600000000", 1),
	} {
		if c.Fits([]byte(wrong)) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

// TestGateFull permits a start only with the floor, and only the known parts.
func TestGateFull(t *testing.T) {
	b := newBench(t)
	b.book.Config = fullConfig(t)
	source := b.book.Source
	b.own(source, "a1")
	source.Jobs = []string{watchJob}
	b.save()
	run := func(ok bool, script string) {
		t.Helper()
		args := []string{"apps", "exec", "--id", "a1", "--pod", source.Pod, "--container", container, "--profile", "p", "--", "bash", "-c", framed(script)}
		if err := b.permit(emptyDir, args); (err == nil) != ok {
			t.Errorf("%.90s: %v", script, err)
		}
	}
	good := startScript(b.book.Config, watchJob)
	run(false, strings.TrimPrefix(good, "DRILL_FLOOR=6000000000 "))
	run(false, strings.Replace(good, "6000000000", "1", 1))
	run(true, good)
	run(false, good)
	run(true, jobScript("room", watchJob))
	run(false, jobScript("room", loadJob))
	if strings.Contains(good, "DRILL_BOUNDED") {
		t.Error("the bounded copy is only for latest")
	}
	run(true, partOutputScript(tailJob, 9))
	for _, wrong := range []string{partOutputScript(tailJob, 100), partOutputScript(checkCopyJob, 0), partOutputScript(loadJob, 0), jobScript("part", tailJob), partOutputScript(tailJob, 1) + "; id"} {
		run(false, wrong)
	}
}
