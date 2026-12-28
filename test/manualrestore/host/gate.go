package host

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// gate is the strict list of commands, and all commands go through it. It does not
// trust the driver: it reads the ledger from the disk before each command, compares
// each argument, and knows the order.
type gate struct {
	// dir is the folder of the run.
	dir string
	// closed permits only reads, stops, and deletions. The cleanup sets it.
	closed bool
	// seen has the lists after the last change. No change starts without a new one.
	seen map[platform.Kind][]platform.Resource
	// done has the commands that can start only one time.
	done map[string]bool
	// stopping is true after the command that stops the source.
	stopping bool
}

func newGate(dir string, closed bool) *gate {
	return &gate{dir: dir, closed: closed, seen: map[platform.Kind][]platform.Resource{}, done: map[string]bool{}}
}

// resume marks everything that can start only one time, and that perhaps started before the
// death of an earlier driver.
func (g *gate) resume(l *Ledger, sent scale.Journal) {
	for _, r := range l.all() {
		if once := cmp.Or(r.Dir, "zone"); r.State != Planned {
			g.done[once] = true
		}
		for _, job := range r.Jobs {
			g.done[onceJob(r, job)] = true
		}
	}
	for _, once := range l.Sent {
		g.done[once] = true
	}
	for _, o := range sent.Orders {
		g.done["order "+strconv.FormatInt(o.N, 10)] = true
	}
	g.stopping = !sent.Lost.IsZero()
}

// onceJob has the name of the app, because both apps can have the same job.
func onceJob(r *Resource, job string) string { return "job " + r.Name + " " + job }

const refused = "the command is not permitted at this moment of the run"

// permit returns an error if the command must not start in this folder now.
func (g *gate) permit(dir string, args []string) error {
	l, err := loadLedger(g.dir)
	if err != nil {
		return fatal{Err: err}
	}
	is := func(in, words string, more ...string) bool {
		want := append(strings.Fields(words), more...)
		return dir == in && slices.Equal(args, append(want, "--profile", l.Config.Profile, "--output", "json"))
	}
	if dir == emptyDir && slices.Equal(args, []string{"--version"}) || is(emptyDir, "apps list") || is(emptyDir, "storage zones list") {
		return nil
	}

	for _, r := range []*Resource{l.Source, l.Destination} {
		// The driver cannot stop or delete the destination before the cleanup.
		mayStop := g.closed || r == l.Source && l.Destination.State == Planned
		// The crash test also deletes the source early, but only after the crash.
		mayDelete := g.closed
		if l.Config.Loss != nil && !g.closed {
			mayStop = mayStop && g.done[crashed]
			mayDelete = mayStop
		}
		// The large run deletes it after the proof of the last upload.
		if l.Config.Scale != nil && !g.closed {
			mayStop = mayStop && slices.Contains(r.Jobs, archivedJob)
			mayDelete = mayStop
		}
		switch {
		case r.State != Owned:
		case is(emptyDir, "apps show --id", r.ID), is(emptyDir, "apps volumes list --id", r.ID),
			is(emptyDir, "apps endpoints list --id", r.ID), is(emptyDir, "api GET", "/mc/apps/"+r.ID):
			return nil
		case is(emptyDir, "apps undeploy --id", r.ID, "--force") && mayStop:
			err := g.change(r, "")
			g.stopping = g.stopping || err == nil
			return err
		case is(emptyDir, "apps delete --id", r.ID, "--force") && mayDelete:
			return g.change(r, "")
		case dir == emptyDir && !g.closed && r.Pod != "" && (r == l.Destination || !g.stopping) && inContainer(l, r, args):
			return g.launch(l, r, args[len(args)-1])
		case l.Config.Scale == nil || g.closed || dir != emptyDir:
		case r == l.Source && slices.Equal(args, pushArgs(g.dir, l.Config.Profile, r)) && slices.Equal(r.Jobs, []string{loadPartsJob}) && l.Destination.State == Planned:
			return g.push(l)
		case r == l.Destination && slices.ContainsFunc(logWords, func(word string) bool { return slices.Equal(args, logArgs(l.Config.Profile, r, word)) }):
			return nil
		case r == l.Destination && len(args) > 4 && !g.done[applog.ApprovalName] && slices.Contains(l.Sent, applog.ApprovalName) && slices.Equal(args, approveArgs(l.Config.Profile, r, args[4])):
			code, ok := strings.CutPrefix(args[4], r.ID+"/"+l.Source.ID+"/")
			if !ok || !approvalCode.MatchString(code) {
				return stop("the approval is not for this app and this source")
			}
			if err := g.change(r, ""); err != nil {
				return err
			}
			g.done[applog.ApprovalName] = true
			return nil
		}
	}
	zone := l.Zone
	if is(emptyDir, "storage zones delete", zone.ID, "--force") && zone.State == Owned && g.closed {
		return g.change(zone, "")
	}
	if g.closed {
		return stop(refused)
	}
	// The stand-in does not look above. A deletion has an exact ID, so it does not
	// need this.
	if err := noSettings(g.dir); err != nil && !l.Simulated {
		return err
	}

	folder := func(name string) string { return filepath.Join(privateDir, name) }
	deploy := "apps deploy --container " + container
	// In the crash test and the large run, the source must be gone, and not only stopped.
	over := l.Source.State == Owned && g.stopping
	if l.Config.Loss != nil || l.Config.Scale != nil {
		over = l.Source.State == Gone
	}
	planned, owned := l.Source.State == Planned && l.Destination.State == Planned, zone.State == Owned
	switch {
	case is(emptyDir, "storage zones create", zone.Name, "--region", string(zone.Region), "--tier", base.Tier, "--s3", "--no-link", "--force") &&
		zone.State == Creating && planned:
		return g.change(zone, "zone")
	case is(folder(writeDir), "storage zones credentials", zone.ID, "--connection", "s3", "--save-env") && owned && planned:
		return g.password(writeDir)
	case is(folder(readDir), "storage zones credentials", zone.ID, "--connection", "s3", "--read-only", "--save-env") && owned && planned:
		return g.password(readDir)
	case is(folder(l.Source.Dir), deploy) && owned && l.Source.State == Creating && l.Destination.State == Planned:
		return g.deploy(l, l.Source)
	case is(folder(l.Destination.Dir), deploy) && owned && over && l.Destination.State == Creating:
		return g.deploy(l, l.Destination)
	}
	return stop(refused)
}

// change permits one change of this resource. The last list must be newer than the
// last change. A creation has a word for once, and needs a free name. All others
// need the exact ID and name.
func (g *gate) change(r *Resource, once string) error {
	list, known := g.seen[r.Kind]
	if !known {
		return stop(r.Name + ": no complete list directly before the change")
	}
	same := 0
	for _, x := range list {
		switch {
		case x.Name == r.Name && x.ID == r.ID:
			same++
		case x.Name == r.Name, x.ID == r.ID, x.Name == r.ID:
			return stop(r.Name + ": the list has a different resource with this ID or this name")
		}
	}
	if once != "" && (same != 0 || r.ID != "" || g.done[once]) || once == "" && same != 1 {
		return stop(r.Name + ": the list does not permit this change")
	}
	if once != "" {
		g.done[once] = true
	}
	clear(g.seen)
	return nil
}

// launch permits each order and each start of a job only one time, and only if the ledger has it. All
// other scripts pass.
func (g *gate) launch(l *Ledger, r *Resource, framedScript string) error {
	if l.Config.Loss != nil {
		once := ""
		if end, err := rpo.CrashScript(l.SystemID); err == nil && framedScript == framed(end) {
			once = crashed
		} else if framedScript == framed(writerScript) {
			once = "writer"
		}
		if once != "" && g.done[once] {
			return stop("the " + once + " must not start again")
		}
		g.done[once] = once != ""
	}
	if m := usedOrder.FindStringSubmatch(framedScript); m != nil {
		if g.done["order "+m[1]] {
			return stop("the order " + m[1] + " was sent before")
		}
		g.done["order "+m[1]] = true
	}
	m := usedStart.FindStringSubmatch(framedScript)
	if m == nil {
		return nil
	}
	once := onceJob(r, m[1])
	if len(r.Jobs) == 0 || r.Jobs[len(r.Jobs)-1] != m[1] || g.done[once] {
		return stop("the job " + m[1] + " must not start now")
	}
	g.done[once] = true
	return nil
}

func (g *gate) password(folder string) error {
	if g.done[folder] {
		return stop(refused)
	}
	g.done[folder] = true
	return staged(filepath.Join(g.dir, privateDir, folder), ".env")
}

// deploy also compares each byte of bunny.jsonc with the ledger, so an endpoint, a
// different image, or the write password for the destination is not possible.
func (g *gate) deploy(l *Ledger, r *Resource) error {
	path := filepath.Join(g.dir, privateDir, r.Dir)
	if err := staged(path, ".env", settingsFile); err != nil {
		return err
	}
	text, err := os.ReadFile(filepath.Join(path, settingsFile))
	if err != nil {
		return stop("bunny.jsonc is not readable")
	}
	large := l.Config.Scale != nil
	env := destinationEnv()
	switch {
	case r == l.Source && large:
		env = loadEnv()
	case r == l.Source || large:
		endpoint := l.Zone.Region.S3Host()
		var have appFile
		if l.Simulated && json.Unmarshal(text, &have) == nil {
			endpoint = have.App.Containers[container].Env["S3_ENDPOINT"]
		}
		if !l.s3(endpoint) {
			return stop("the S3 address is not the one of the region")
		}
		if env = sourceEnv(endpoint, l.Zone.Name); large {
			env = copyEnv(endpoint, l.Zone.Name, l.Source.ID)
		}
	}
	want, err := l.Config.app(r.Name, env)
	if err != nil || !bytes.Equal(text, want) {
		return stop("bunny.jsonc is not the one of the ledger")
	}
	return g.change(r, r.Dir)
}

// push permits the settings of the backups one time, and only for the zone of the run.
func (g *gate) push(l *Ledger) error {
	path := filepath.Join(g.dir, privateDir, backupsDir)
	if err := staged(path, backupsFile); err != nil {
		return err
	}
	text, err := os.ReadFile(filepath.Join(path, backupsFile))
	if err != nil {
		return stop("the file with the settings of the backups is not readable")
	}
	v, err := parseEnv(string(text))
	if err != nil || len(v) != 5 || v["BACKUPS"] != "on" || v["S3_BUCKET"] != l.Zone.Name || !l.s3(v["S3_ENDPOINT"]) ||
		!usable.MatchString(v["S3_SECRET_KEY"]) || !usable.MatchString(v["BACKUP_PASSPHRASE"]) || g.done[backupsDir] || !slices.Contains(l.Sent, backupsDir) {
		return stop("these are not the settings of the backups for this run")
	}
	if err := g.change(l.Source, ""); err != nil {
		return err
	}
	g.done[backupsDir] = true
	return nil
}

// The next commands are only for the large run.

func pushArgs(dir, profile string, r *Resource) []string {
	return []string{"apps", "env", "push", filepath.Join(dir, privateDir, backupsDir, backupsFile), "--id", r.ID, "--container", container, "--profile", profile, "--output", "json"}
}

func approveArgs(profile string, r *Resource, value string) []string {
	return []string{"apps", "env", "set", applog.ApprovalName, value, "--id", r.ID, "--container", container, "--profile", profile, "--output", "json"}
}

func logArgs(profile string, r *Resource, word string) []string {
	return []string{"api", "GET", fmt.Sprintf("/mc/apps/%s/logs?search=%s&limit=%d", r.ID, word, applog.Limit), "--profile", profile, "--output", "json"}
}

// note saves the answer of a list. Each other answer is not interesting here.
func (g *gate) note(args []string, reply Reply) {
	for kind, op := range map[platform.Kind]platform.Op{platform.App: platform.ListApps, platform.Zone: platform.ListZones} {
		if !strings.HasPrefix(strings.Join(args, " "), string(op)+" ") {
			continue
		}
		delete(g.seen, kind)
		if list, err := platform.ParseList(op, reply.Out); err == nil && reply.Code == 0 {
			g.seen[kind] = list
		}
	}
}

// staged proves that the folder has exactly these private files.
func staged(path string, names ...string) error {
	files, err := os.ReadDir(path)
	if err != nil || len(files) != len(names) {
		return stop("a private folder does not have exactly the planned files")
	}
	for i, f := range files { // ReadDir sorts them.
		info, err := f.Info()
		if err != nil || f.Name() != names[i] || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			return stop("a private folder has a file that is not planned, or is not private")
		}
	}
	return nil
}

// noSettings refuses files of the CLI in the folder of the run, and in all folders
// above. The CLI looks there too: with a .bunny, a deployment changes that app, and
// a .env with the same names gets the password.
func noSettings(dir string) error {
	for up := dir; ; up = filepath.Dir(up) {
		for _, name := range []string{".env", ".bunny", settingsFile} {
			if _, err := os.Lstat(filepath.Join(up, name)); !os.IsNotExist(err) {
				return stop("the folder of the run, or one above it, has " + name + ". The CLI would use it")
			}
		}
		if up == filepath.Dir(up) {
			return nil
		}
	}
}

// s3 tells if this is the only permitted S3 address. The local stand-in has a port.
func (l *Ledger) s3(endpoint string) bool {
	zone := l.Zone.Region
	return endpoint == zone.S3Host() || l.Simulated && zone.S3Port(endpoint)
}

// maxTyped is the limit for one script. The CLI accepts less, so Process sends a long
// script in parts. This limit keeps the number of the parts small.
const maxTyped = 4000

// inContainer permits only the scripts of the drill, each one only in its own app.
func inContainer(l *Ledger, r *Resource, args []string) bool {
	head := []string{"apps", "console", "--id", r.ID, "--pod", r.Pod, "--container", container, "--profile", l.Config.Profile, "--", "bash", "-c"}
	if len(args) != len(head)+1 || !slices.Equal(args[:len(head)], head) || typed(args[len(head)-2:]) > maxTyped {
		return false
	}
	before, after, _ := strings.Cut(framed("\x00"), "\x00")
	script, ok := strings.CutPrefix(args[len(head)], before)
	script, ok2 := strings.CutSuffix(script, after)
	if !ok || !ok2 {
		return false
	}

	names, fixed := []string{jobName, "seed.sql", "after-backup.sql"}, []string{statusScript, backupScript, seedScript}
	jobs := l.jobs(r)
	if r == l.Destination {
		names, fixed = []string{jobName, "recover.sh", "manifest"}, []string{queryScript}
	}
	if l.Config.Scale != nil {
		names, fixed = []string{jobName}, []string{statusScript, RoomScript, queryScript}
		if r == l.Destination {
			fixed[2] = firstScript
		}
	}
	// These files come only from this program, so their content must be exact.
	exact := map[string][]byte{jobName: jobFile}
	if l.Config.Scale != nil {
		files, err := l.Config.scaleFiles(r == l.Source)
		if err != nil {
			return false
		}
		for name, text := range files {
			names, exact[name] = append(names, name), text
		}
		if m := usedPartOf.FindStringSubmatch(script); m != nil && slices.Contains(jobs, m[1]) {
			n, _ := strconv.Atoi(m[2])
			fixed = append(fixed, partOutputScript(m[1], n))
		}
		if m := usedOrder.FindStringSubmatch(script); m != nil && r == l.Source {
			fixed = append(fixed, orderScript(m[1]))
		}
	}
	if l.Config.Loss != nil {
		files, err := l.Config.lossFiles(r == l.Source)
		if err != nil {
			return false
		}
		for name, text := range files {
			names, exact[name] = append(names, name), text
		}
		if r == l.Source {
			fixed = append(fixed, writerScript, rpo.LookScript)
			if end, err := rpo.CrashScript(l.SystemID); err == nil {
				fixed = append(fixed, end)
			}
		}
	}
	for _, job := range jobs {
		var more []string
		if slices.Contains(modes, job) {
			endpoint := l.Zone.Region.S3Host()
			if m := usedEndpoint.FindStringSubmatch(script); m != nil && l.s3(m[1]) {
				endpoint = m[1]
			}
			more = []string{endpoint, l.Zone.Name}
		}
		fixed = append(fixed, startScript(l.Config, job, more...))
		fixed = append(fixed, jobScript("status", job), jobScript("output", job), jobScript("stop", job))
	}
	return slices.Contains(fixed, script) || slices.ContainsFunc(names, func(name string) bool {
		if m := usedPart.FindStringSubmatch(script); m != nil {
			return script == partScript(name, m[1], m[2])
		}
		m := usedSum.FindStringSubmatch(script)
		return m != nil && script == sumScript(name, m[1]) && (exact[name] == nil || m[1] == fmt.Sprintf("%x", sha256.Sum256(exact[name])))
	})
}

var (
	usedEndpoint = regexp.MustCompile(` ([a-z0-9-]+[.][a-z0-9.:-]+) `)
	usedOrder    = regexp.MustCompile(` -v n=([1-9][0-9]{0,3}) `)
	usedStart    = regexp.MustCompile(`/job\.sh start ([a-z-]+) `)
	usedPartOf   = regexp.MustCompile(`/job\.sh part (tail|check-parts) ([0-9]{1,2})\z`)
	approvalCode = regexp.MustCompile(`^[A-Z2-7]{26}\z`)
	usedPart     = regexp.MustCompile(` printf %s ([A-Za-z0-9+/=]+) (>>?) `)
	usedSum      = regexp.MustCompile(` echo '([0-9a-f]{64})  `)
)

// The scripts. The driver and the gate use the same ones.

const (
	statusScript = "magic-postgres status"
	backupScript = "magic-postgres backup now"
	seedScript   = "psql -X -P pager=off -U postgres -d postgres -f " + Inside + "/seed.sql"
	queryScript  = "psql -X -Atq -P pager=off -U postgres -d postgres -c 'select 42'"
	// firstScript answers only from the restored database, and never from a temporary one.
	firstScript = `psql -X -Atq -P pager=off -U postgres -d postgres -c "select 42 where current_setting('data_directory') = '$PGDATA' and not pg_is_in_recovery()"`
)

func partScript(name, part, to string) string {
	return fmt.Sprintf("umask 077; mkdir -p %[1]s; printf %%s %[2]s %[3]s %[1]s/%[4]s.b64", Inside, part, to, name)
}

func sumScript(name, sum string) string {
	return fmt.Sprintf("umask 077; base64 -d %[1]s.b64 | gzip -d > %[1]s; rm %[1]s.b64; echo '%[2]s  %[1]s' | sha256sum -c --status", Inside+"/"+name, sum)
}

func orderScript(n string) string {
	return "psql -X -U postgres -d postgres -v n=" + n + " -f " + Inside + "/order.sql"
}

// jobScript is a short look at a job, or its stop.
func jobScript(do, job string) string {
	return "bash " + Inside + "/" + jobName + " " + do + " " + job
}

// startScript has the address and the zone only for a restore.
func startScript(c Config, job string, more ...string) string {
	start := jobScript("start", job)
	if c.Scale != nil { // The job inherits it.
		start = fmt.Sprintf("DRILL_FLOOR=%d %s", int64(c.Scale.Floor()), start)
	}
	return strings.Join(append([]string{start, fmt.Sprint(int(c.limit(job).Seconds()))}, more...), " ")
}

// partOutputScript reads some lines of a long output.
func partOutputScript(job string, n int) string {
	return fmt.Sprintf("%s %d", jobScript("part", job), n)
}
