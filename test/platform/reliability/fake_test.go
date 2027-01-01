package reliability

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/BunnyWay/magic-postgres/test/check"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/history"
)

const (
	hunter  = standin.Hunter
	fakeKey = standin.Key
)

// fakeApp is what runs in an app of the account. Its number of starts is Pods.
type fakeApp struct {
	*standin.App
	refuses bool // It has no volume for the database, but a different one.
	ended   int  // The last pod with a clean stop.

	rows, looks    int
	run            string
	closed, backup bool
	waits          bool // The event changes_wait went out in this outage.

	orders int64
	events []string // the list of the receiver
	log    []object

	// Of the track events: the phase, the exit code, the codes in the log, and the first extensions.
	phase, code, seen, installed string
}

// bare tells if the app has no volume for the database.
func (a *fakeApp) bare() bool {
	return !slices.ContainsFunc(a.Volumes, func(v standin.Volume) bool { return v.Name == volumeName })
}

// phases have what the image does in a phase of the track events: the exit code, and then codes
// with the names of their events.
var phases = map[string]string{
	"after-the-crash": "runs MP201", "certificates": "runs MP201", "same-volume": "runs MP201",
	"old-version": "1 MP203:start_refused", "missing-user": "1 MP602:start_failed", "restore-is-off": "1 MP402:start_refused",
	"approval-is-missing": "1 MP420:start_refused", "approval-again": "1 MP420:start_refused",
	"failed-restore": "runs MP406:restore_started", "stopped-restore": "runs MP406:restore_started",
	"restore":       "runs MP406:restore_started MP407:restore_done MP201",
	"alpine-volume": "1 MP220:start_refused",
	"no-settings":   "runs MP202 MP302 MP601 MP201", "own-names": "runs MP201", "sort-order": "1 MP209",
}

// does lets the image have an exit code, and codes with their events.
func (f *fake) does(a *fakeApp, what string) {
	words := strings.Fields(what)
	a.code = words[0]
	for _, w := range words[1:] {
		code, name, event := strings.Cut(w, ":")
		if a.seen += code + " "; event && f.Fault != "no "+name {
			f.event(name, code)
		}
	}
}

func (a *fakeApp) say(text string) {
	a.write("[magic] " + text + ": " + hunter)
}

func (a *fakeApp) write(line string) {
	a.log = append(a.log, object{"time": time.Now().UTC(), "stream": "stdout", "log": line})
}

// fake is the common account with the answers of the containers and the faults of this tool.
type fake struct {
	*standin.Account
	inApp  map[string]*fakeApp // By the ID of the app.
	number int                 // Of the events.
	// drop is like Lose, but for each command.
	drop func(string) bool
	// These replace the containers for the test with the real image.
	exec             func(a *fakeApp, container, script string) (string, int)
	started, stopped func(a *fakeApp)
	log              func(a *fakeApp) []object
	host             string // the public name of the receiver

	past
	reason string // The fact of the next events.
}

func newFake() *fake {
	f := &fake{Account: standin.New(), inApp: map[string]*fakeApp{}, host: "mc-simulated.bunny.example"}
	f.Deployed, f.Ended, f.Console, f.Logs = f.deployed, f.ended, f.console, f.search
	return f
}

// add puts an app into the account that no command of the test creates.
func (f *fake) add(app *standin.App) {
	f.Apps = append(f.Apps, app)
	f.inApp[app.ID] = &fakeApp{App: app}
}

// plant breaks one thing. A table of this tool has a shorter name for one common fault.
func (f *fake) plant(fault string) {
	if f.Fault = fault; fault == "attached" {
		f.Fault = "volume stays attached"
	}
}

// Run is the account with the faults of this tool that are not in a container.
func (f *fake) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	reply, err := f.Account.Run(ctx, dir, args)
	if err != nil {
		return reply, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	call := strings.Join(args, " ")
	if f.drop != nil && f.drop(call) {
		return base.Reply{}, errors.New("no answer")
	}
	if f.Fault == "zone elsewhere" && strings.HasPrefix(call, "storage zones create ") {
		f.Place = "XX"
	} else if f.Fault == "other 404" {
		reply.Out = bytes.Replace(reply.Out, []byte("Not Found"), []byte(hunter), 1)
	}
	return reply, nil
}

func (f *fake) ended(app *standin.App) {
	a := f.inApp[app.ID]
	if a.ended != a.Pods { // A stop can repeat.
		a.say("INFO MP215")
	}
	a.ended = a.Pods
	if f.stopped != nil {
		f.stopped(a)
	}
}

func (f *fake) console(app *standin.App, container, script string) (string, int) {
	a := f.inApp[app.ID]
	if len(script)+3*strings.Count(script, "'") >= 4096 { // See maxCommand.
		return "", 1
	}
	if f.exec != nil { // It can need minutes, and other commands run beside it.
		f.Mu.Unlock()
		defer f.Mu.Lock()
		return f.exec(a, container, script)
	}
	return f.inside(a, container, script)
}

// deployed starts the containers.
func (f *fake) deployed(dir string, app, before *standin.App) {
	if before == nil {
		f.created(dir, app)
		return
	}
	a := f.inApp[app.ID]
	a.write("2026-12-25 10:00:00.000 UTC [7] FATAL:  the database system is starting up")
	a.say("INFO MP201")
	for name, c := range a.Containers {
		if c.Image != before.Containers[name].Image {
			a.say("INFO MP217")
		}
	}
	if f.Fault == "lost rows" {
		a.rows--
	}
	if f.started != nil {
		f.started(a)
	}
}

func (f *fake) created(dir string, app *standin.App) {
	a := &fakeApp{App: app}
	f.inApp[app.ID] = a
	db, ok := a.Containers[database]
	command := strings.Join(db.Command, " ")
	for _, mark := range []string{hasDatabase, hasFiles} {
		if strings.Contains(command, mark) && f.Fault != "volume not filled" {
			a.write(mark)
		}
	}
	if len(db.Endpoints) > 0 {
		ports := "5432\u21925432"
		if f.Fault == "one more port" {
			ports += ", 80\u219280"
		}
		a.Endpoints = []object{{"id": "e1", "container": database, "name": "outside", "type": db.Endpoints[0]["type"], "host": "9.9.9.9:5432", "ssl": nil, "ports": ports}}
	}
	if !a.bare() {
		if code := map[string]string{"late database": "MP202", "late start": "MP201"}[f.Fault]; code != "" {
			for _, other := range f.inApp {
				if other.refuses { // Its status stays progressing.
					other.say("INFO " + code)
				}
			}
		}
		if f.Fault == "warning with a volume" {
			a.say("WARNING MP206")
		} else if f.Fault == "volume not clear" {
			a.say("WARNING MP223")
		}
	} else if strings.Contains(command, hasFiles) {
		f.files(a)
	} else if len(db.Volumes) > 0 && f.Fault != "start in spite of the folder" {
		a.refuses = f.Fault != "no refusal"
	} else if ok && f.Fault != "no warning" && f.Fault != "start in spite of the folder" {
		// A look can begin before a line is visible. So a fault writes only one forbidden code.
		a.say("WARNING MP206")
	}
	if len(db.Volumes) > 1 && f.Fault == "two volumes refused" {
		a.refuses = true
	}
	if a.refuses {
		if f.Fault == "database before the refusal" {
			a.say("INFO MP202")
		} else if f.Fault == "warning before the refusal" {
			a.say("WARNING MP206")
		}
		a.say("REFUSED MP207")
		a.write("[magic] Next: Move the volume to /var/lib/postgresql.")
		if f.Fault != "no folder" {
			a.write("[magic] - The volume is at " + cmp.Or(map[string]string{"different folder": "/other"}[f.Fault], otherFolder) + ".")
		}
		if f.Fault != "ready after the refusal" {
			a.Status = "progressing"
		}
		a.NoPod = f.Fault == "no instance"
	} else if (!a.bare() || f.Fault != "no start") && f.Fault != "no refusal" && !strings.Contains(command, "until [ -e") {
		a.say("INFO MP201")
	}
	if a.bare() && f.Fault == "allowed elsewhere" {
		a.Allowed = []string{"XX"}
	} else if a.bare() && f.Fault == "runs elsewhere" {
		a.Runs = "XX"
	}
	for i, v := range a.Volumes {
		if f.Fault == "first volume elsewhere" || v.Name != volumeName && f.Fault == map[bool]string{true: "volume elsewhere", false: "second volume elsewhere"}[a.refuses] {
			a.Volumes[i].Region = "XX"
		}
	}
	if !a.bare() && f.Fault == "no second volume" {
		a.Volumes = slices.DeleteFunc(a.Volumes, func(v standin.Volume) bool { return v.Name != volumeName })
	}
	if strings.Contains(command, "hosts=closed") {
		a.closed = true
		f.does(a, "runs MP305:start_waits")
	}
	if f.started != nil {
		f.started(a)
	}
	if c, ok := a.Containers[receiver]; ok {
		a.Endpoints = []object{{"id": "e1", "container": receiver, "type": c.Endpoints[0]["type"], "host": f.host, "ssl": false, "ports": "443→8080"}}
	}
	if f.Fault == "no link" {
		os.Remove(filepath.Join(dir, ".bunny", "app.json"))
	}
}

// files is a start with other files at otherFolder.
func (f *fake) files(a *fakeApp) {
	if f.Fault == "files refused" {
		a.refuses = true
		return
	}
	if f.Fault != "no warning" {
		a.say("WARNING MP206")
	}
	if f.Fault != "no folder" {
		a.write("[magic] - The folder " + cmp.Or(map[string]string{"different folder": "/other"}[f.Fault], otherFolder) + " can be a volume. The database does not use it.")
	}
	if f.Fault == "not ready" {
		a.Status = "progressing"
	}
}

// state is what the image gives a client in the app.
func (f *fake) state(a *fakeApp, script string) string {
	open, require := len(a.Endpoints) > 0, strings.Contains(script, "PGSSLMODE=require")
	if f.Fault == "no state" {
		return ""
	} else if f.Fault == "policy of the other case" {
		open = !open
	} else if f.Fault == "unknown state" {
		return "state=unknown\n"
	}
	switch {
	case f.Fault == "always without TLS" || !open && !require:
		return "state=" + withoutTLS + "\n"
	case open && require:
		return "state=" + withTLS + "\n"
	case open:
		return "state=" + needsTLS + "\n"
	}
	return "state=" + hasNoTLS + "\n"
}

var wrote = regexp.MustCompile(`md5\('([0-9a-f]{8}):' .*generate_series\(([0-9]+), ([0-9]+)\)`)

// search is the log of an app.
func (f *fake) search(app *standin.App, path string) (string, int) {
	u, _ := url.Parse(path)
	q, a := u.Query(), f.inApp[app.ID]
	if f.Fault == "no log" {
		return hunter, 1
	}
	log := a.log
	if f.log != nil {
		log = f.log(a)
	}
	items := []object{}
	for _, l := range log {
		at, line := l["time"].(time.Time).Format(logTime), l["log"].(string)
		if strings.Contains(line, q.Get("search")) && at >= q.Get("from") && at < q.Get("to") {
			items = append(items, object{"timestamp": l["time"], "message": l})
		}
	}
	return standin.Text(object{"items": items})
}

// event reaches the receiver.
func (f *fake) event(name, code string) {
	for _, app := range f.Apps {
		if a := f.inApp[app.ID]; app.Containers[receiver].Image != "" {
			f.number++
			now := time.Now().UTC().Format(time.RFC3339)
			body := `{"message":"simulated"}`
			if f.reason != "" {
				body = `{"message":"simulated","facts":{"reason":"` + f.reason + `"}}`
			}
			if f.Fault == "secret in an event" {
				body = `{"message":"` + a.Containers[receiver].Env["HOOK_PATH"] + `"}`
			}
			a.events = append(a.events, fmt.Sprintf("%s %s SIMULATED%d %s %s %x\n", name, code, f.number, now, now, body))
		}
	}
}

// late sends one event for each outage, also if more change files wait.
func (f *fake) late(a *fakeApp) {
	if !a.waits && f.Fault != "no wait" {
		a.waits = true
		f.event("changes_wait", "MP311")
	}
}

var (
	encoded = regexp.MustCompile(`^.*echo ([A-Za-z0-9+/=]+) \| base64 -d \| gzip -d`)
	batched = regexp.MustCompile(`generate_series\(([0-9]+)::bigint, ([0-9]+)\) n order`)
)

// scripts knows the scripts of the package scale.
func (f *fake) scripts(a *fakeApp, script string) string {
	const at = "2026-12-25T10:00:00.000Z"
	if strings.Contains(script, "drop schema") {
		a.orders = 0
		return "began=" + at + "\nended=" + at + "\ncomplete=yes\n"
	}
	switch names := question.FindAllStringSubmatch(script, -1); {
	case len(names) > 0:
		out := ""
		for _, m := range names {
			out += fmt.Sprintf("answer=%s=%v\n", m[1], m[1] != "vector" || f.Fault != "wrong answer")
		}
		return out
	case strings.Contains(script, "'available='"):
		return fmt.Sprintf("available=%d\n", len(check.ExtensionNames()))
	case strings.Contains(script, "commit;"):
		a.installed += script
		return ""
	case strings.Contains(script, "'installed='"):
		_, list, _ := strings.Cut(script, " in (")
		names := strings.Split(list, ", ")
		if first := strings.Trim(names[0], "'"); !strings.Contains(a.installed, "exists "+first) {
			return "installed=0\n"
		}
		return fmt.Sprintf("installed=%d\n", len(names))
	}
	if m := batched.FindStringSubmatch(script); m != nil {
		f.Mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		f.Mu.Lock()
		first, _ := strconv.ParseInt(m[1], 10, 64)
		last, _ := strconv.ParseInt(m[2], 10, 64)
		out := ""
		for n := first; n <= last; n++ {
			out += fmt.Sprintf("confirmed=%d\n", n)
		}
		a.orders = last
		if a.closed { // With new rows, archive_timeout of the image ends the change file.
			f.late(a)
		}
		return out
	}
	first := 1
	if f.Fault == "lost order" {
		first = 2
	}
	return fmt.Sprintf("began=%s\nserver=1|7400|x\nusage=1 2 3\noutside=0\nindexes=7 0\norders=%d-%d\nwrong=0 0\nended=%[1]s\ncomplete=yes\n", at, first, a.orders)
}

var (
	phaseOf  = regexp.MustCompile(`: >/tmp/log; echo ([a-z-]+) >/tmp/phase`)
	question = regexp.MustCompile(`'answer=([^=]+)=`)
	anyCode  = regexp.MustCompile(`MP[0-9]{3}`)
)

// prints tells if the script has the complete name, and not only as the end of a longer one.
func prints(script, name string) bool {
	parts := strings.Split(script, name)
	return slices.ContainsFunc(parts[:len(parts)-1], func(before string) bool {
		if before == "" || strings.HasSuffix(before, `\n`) {
			return true
		}
		last := rune(before[len(before)-1])
		return last != '_' && !unicode.IsLetter(last) && !unicode.IsDigit(last)
	})
}

// A script makes the end of the names seen_CODE and port_NUMBER.
var value = regexp.MustCompile(`(?m)^(seen_|port_|[a-z0-9_]+=).*\n`)

// printed drops each value that the script does not print, so the stand-in cannot give it.
func printed(script, out string) string {
	return value.ReplaceAllStringFunc(out, func(line string) string {
		if !prints(script, value.FindStringSubmatch(line)[1]) {
			return ""
		}
		return line
	})
}

// inside knows only the scripts of the tracks.
func (f *fake) inside(a *fakeApp, container, script string) (string, int) {
	out, code := "", 0
	is := func(s string) bool { return strings.Contains(script, s) }
	if m := encoded.FindStringSubmatch(script); m != nil {
		b, _ := base64.StdEncoding.DecodeString(m[1])
		z, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return hunter, 1
		}
		b, _ = io.ReadAll(z)
		return fmt.Sprintf("%s\n%s@reliability exit=0\n", begin, f.scripts(a, string(b))), 0
	}
	switch m := wrote.FindStringSubmatch(script); {
	case is("repo-get " + history.VolumeKey):
		if out = "volume=filled\n"; !f.old(a, script) {
			out, code = hunter+"\n", 1
		}
	case phaseOf.MatchString(script):
		a.phase = phaseOf.FindStringSubmatch(script)[1]
		if phases[a.phase] == "" {
			return hunter, 1
		}
		if a.seen = ""; strings.HasPrefix(a.phase, "no-") || a.phase == "own-names" {
			a.rows = 0
		}
		f.does(a, phases[a.phase])
		out = "phase=" + a.phase + "\n"
	case is("echo code=runs"):
		out = "code=" + cmp.Or(a.code, runs) + "\n"
		for _, m := range anyCode.FindAllString(script, -1) {
			if strings.Contains(a.seen, m) && !strings.Contains(out, strings.ToLower(m)) {
				out += "seen_" + strings.ToLower(m) + "=yes\n"
			}
		}
	case is(breakScript):
		f.does(a, "1 MP408:restore_failed")
		out = "broken=yes\n"
	case is(haltScript):
		f.does(a, "0 MP412:restore_stopped")
		out = "asked=yes\n"
	case is(stopScript):
		if a.code == runs {
			a.code = "0"
		}
		out = "asked=yes\n"
	case is(crashScript):
		f.does(a, "1 MP212:database_stopped")
		out = "crashed=yes\n"
	case is("filler; fi"):
		a.say("WARNING MP316")
		if f.Fault == "two warnings" {
			a.say("WARNING MP316")
		}
		f.does(a, "runs MP316:volume_almost_full MP314:changes_dropped")
		out = "total_mb=973\nfree_mb=182\n"
	case is(intervalScript):
		out = cmp.Or(map[string]string{"slow interval": "interval=30\n"}[f.Fault], "interval=5\n")
	case is(orderScript):
		out = cmp.Or(map[string]string{"open order": "database=open\n"}[f.Fault], "database=closed\n")
	case is(freeScript):
		out = "filler=gone\n"
	case is(loadScript):
		out = "load=90\n"
	case is(wrongPair):
		f.does(a, "runs MP607:certificate_failed MP606:outside_closed")
		out = "pair=wrong\n"
	case is(rightPair):
		f.does(a, "runs MP608:certificate_new")
		out = "pair=right\n"
	case is(generatedScript):
		out = cmp.Or(map[string]string{"open password": "login=good\nwrong=open\n"}[f.Fault], "login=good\nwrong=denied\n")
	case is(namesScript):
		out = "user=shop\ndatabase=orders\n"
	case is(normalScript):
		out = "port_5432=19\nport_5433=18\nport_5434=19\n"
	case is(textScript):
		out = "words=1000\n"
	case is(shapeScript):
		out = cmp.Or(map[string]string{"new files": "segment_mb=1\nwork_mem=9MB\nindexes=5\nfound=1\n"}[f.Fault], "segment_mb=16\nwork_mem=9MB\nindexes=5\nfound=1\n")
	case is(makeShop):
		out = "made=yes\n"
	case is(importShop):
		out = "imported=yes\n"
	case is(exportShop):
		out = "exported=yes\n"
	case is(sumSQL):
		out = "sum=0123abcd\n"
		if f.Fault == "different copy" && is(normal19) {
			out = "sum=0123abce\n"
		}
	case is(lowScript):
		out = "low=yes\n"
	case is(eventsScript):
		out = strings.Join(a.events, "")
	case is("test webhook"):
		if f.Fault != "no webhook" {
			f.event("webhook_test", "MP701")
		}
	case is(sampleScript):
		out = fmt.Sprintf("waiting=1\noldest_waiting_seconds=7\ndatabase_bytes=2000\nvolume_used_bytes=3000\nvolume_size_bytes=4000\nvolume_files=5\n"+
			"memory_bytes=1000\nmemory_programs_bytes=900\ncontainer_started=%d\npostgres_started=%[1]d\n", 1000+a.Pods)
	case is(archiveScript): // Also a part of sampleScript.
		out = "waiting=0\noldest_waiting_seconds=0\n"
	case is(storedScript):
		out = "s3_bytes=4096\ns3_files=3\n"
	case m != nil:
		a.run = m[1]
		if from, _ := strconv.Atoi(m[2]); from == a.rows+1 {
			a.rows, _ = strconv.Atoi(m[3])
		}
		out = "written=" + m[3] + "\n"
	case is(readyScript):
		out = "ready=42\n"
	case is(factsScript):
		out = fmt.Sprintf("system_id=7400\nstarted=%d\nrows=%d\nsum=%s\n", 1000+a.Pods, a.rows, sum(a.run, a.rows))
	case is(identityScript): // Also a part of factsScript.
		out = "system_id=7400\n"
	case is(restartScript):
		if f.Fault != "no restart" {
			a.Pods++
		}
		return "", 137 // The connection ends with the container.
	case is(refuseScript):
		out = cmp.Or(map[string]string{"no refusal": "refusal=none\ncode=0\n"}[f.Fault], "refusal=MP208\ncode=1\n")
	case is("/dev/tcp/" + f.Place.S3Host()):
		out = "s3=open\n"
		if a.closed {
			out = "s3=closed\n"
		}
	case is("hosts=closed"):
		a.closed, a.looks, a.waits = f.Fault != "hosts", 0, false
		a.write("[magic] WARNING MP311: Some changes wait too long for S3.")
		if f.Fault == "error in the log" {
			a.write("2026-12-25 10:00:00.000 UTC [7] ERROR:  simulated")
		} else if f.Fault == "secret in the log" {
			a.write("ERROR " + a.Secrets["SECRET_S3_SECRET_KEY"])
		}
		out = "hosts=closed\n"
	case is("hosts=normal"):
		if a.closed && f.Fault != "no arrival" {
			f.event("changes_arrive", "MP312")
		}
		if a.closed && a.phase == "" && a.code == runs && !strings.Contains(a.seen, starts) {
			f.does(a, "runs MP201:database_ready")
		}
		a.closed, out = false, "hosts=normal\n"
	case is("pg_switch_wal"):
		out = "wal=000000010000000000000005\nswitched=true\n"
		f.late(a)
		if strings.Contains(a.seen, "MP314") && !a.closed {
			f.does(a, "runs MP313:changes_missing MP308:backup_done MP315:gap_closed")
		}
	case is("last_archived_wal"):
		out = "archived=000000010000000000000005\n"
		if a.closed || f.Fault == "no archive" {
			out = "archived=000000010000000000000004\n"
		}
	case is(backupScript):
		if a.backup = true; a.closed {
			f.event("backup_failed", "MP309")
		}
	case is(statusScript):
		out = "Protection    Protected.\nLast backup   20261225-100000F, from 2026-12-25T10:00:00Z\n"
		if a.backup {
			out += "Your request  done at 2026-12-25T10:01:00Z: 20261225-100100F\n"
		}
		if a.looks++; a.closed && a.looks > 2 {
			out += "Changes       2 files wait too long for S3, the oldest since 2026-12-25T10:00:00Z\n"
		} else {
			out += "Changes       0 files wait for S3\n"
		}
		out += cmp.Or(map[string]string{"gap": "Gaps          closed. You cannot restore a moment inside a gap.\n"}[f.Fault], "Gaps          none\n")
	case is("login=denied"):
		out = cmp.Or(map[string]string{"open login": "login=open\n"}[f.Fault], "login=denied\n")
	case is("PGSSLMODE="):
		if container != client {
			return hunter, 1
		}
		out = f.state(a, script)
	case is(goodLogin):
		if container != client {
			return hunter, 1
		}
		out = "system_id=7400\n"
	case is(addressScript):
		out = cmp.Or(map[string]string{"open address": "address=open\n"}[f.Fault], "address=closed\n")
	default:
		out, code = hunter+"\n", 1
	}
	return fmt.Sprintf("login text\n%s\n%s@reliability exit=%d\n", begin, printed(script, out), code), code
}
