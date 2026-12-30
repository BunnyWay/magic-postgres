package update

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/crash"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/facts"
)

const (
	hunter  = standin.Hunter
	fakeKey = standin.Key
)

type object = standin.Object

// fakeApp is what runs in an app of the account.
type fakeApp struct {
	*standin.App
	starts, rows   int
	run            string
	old            int // This many looks still reach the old container.
	before         string
	wal, asked     int
	lines          []object // The log.
	crashed        bool     // The main program is frozen, and Postgres is dead.
	marked, closed bool     // The mark for an outage on the volume, and S3 in this container.
	paused         bool
	allowed        bool
	waits          bool // The image waits for S3 before it starts Postgres.
	moment         string
}

func (a *fakeApp) image(container string) string { return a.Containers[container].Image }

// fake is the common account with the answers of the containers and the faults of this tool.
type fake struct {
	*standin.Account
	inApp map[string]*fakeApp // By the ID of the app.
	// The test with Docker replaces these. started gets the folder of the settings.
	started func(dir string, a *fakeApp)
	exec    func(container, script string) (string, int)
	log     func() []string // The log of each pod.
}

func newFake() *fake {
	f := &fake{Account: standin.New(), inApp: map[string]*fakeApp{}}
	f.Deployed, f.Console, f.Logs = f.deployed, f.console, f.logs
	return f
}

// line writes into the log, in the form of a real answer.
func (a *fakeApp) line(pod int, text string) object {
	when := fakeStart.Add(time.Duration(a.starts) * time.Minute)
	return object{"timestamp": when.Add(12 * time.Second), "labels": object{"pod": fmt.Sprintf("pod-%s-%d", a.ID, pod)},
		"message": object{"log": text + "\r\n", "time": when.Add(11 * time.Second)}}
}

func (a *fakeApp) say(text string) { a.lines = append(a.lines, a.line(a.Pods, text)) }

// start is each start of the container, in a new pod or in the same one.
func (f *fake) start(a *fakeApp) {
	a.starts++
	env := a.Containers[database].Env
	if place := env["BACKUP_NAME"]; place != "" {
		source := f.inApp[place]
		if source == nil || !source.Stopped || env["BACKUP_PASSPHRASE"] != source.Containers[database].Env["BACKUP_PASSPHRASE"] {
			return
		}
		if f.Broken("source volume") {
			a.Volumes[0].ID = source.Volumes[0].ID
		}
		approval := a.ID + "/" + place + "/" + strings.Repeat("A", 26)
		if env[applog.ApprovalName] != approval {
			if f.Broken("wrong approval") {
				approval = "other/" + place + "/" + strings.Repeat("A", 26)
			}
			if f.Broken("early restore") {
				a.say("[magic] INFO MP407: Restore complete.")
			}
			if !f.Broken("no refusal") {
				a.say("[magic] REFUSED MP420: Restore approval required.")
			}
			a.say("[magic] - The setting is RESTORE_APPROVAL=" + approval)
			return
		}
		a.run, a.rows = source.run, source.rows
		if f.Broken("lost on restore") {
			a.rows--
		}
		if !f.Broken("no restore") {
			a.say("[magic] INFO MP407: Restore complete.")
		}
		label := "20261225-100000F"
		if env["RESTORE_TO"] != source.moment || source.moment == "" || f.Broken("other restored backup") {
			label += "_20261225-100100I"
		}
		if !f.Broken("no restored backup") {
			a.say("[magic] - The backup is " + label + ", and the last change file is 000000010000000000000004. The new timeline is 2.")
		}
	} else if env["BACKUP_PASSPHRASE"] == secretPassphrase && a.starts == 2 && !f.Broken("missing MP325") {
		pod := a.Pods
		if f.Broken("old MP325") {
			pod--
		}
		a.lines = append(a.lines, a.line(pod, "[magic] WARNING MP325: The passphrase is the name of a secret."))
	}
	a.paused = slices.Contains(a.Containers[database].Command, pauseFirst) && !a.allowed
	if a.crashed {
		a.say("LOG:  database system was not properly shut down; automatic recovery in progress")
	}
	if a.starts > 1 && f.Fault == "refused start" {
		a.say("[magic] REFUSED MP208: A different container uses the volume.")
	}
	a.crashed, a.closed, a.waits = false, a.marked && !f.Broken("open again"), a.marked
	if !a.waits {
		a.say("[magic] INFO MP201: The database accepts connections.")
	} else if !f.Broken("no wait") {
		a.say("[magic] WARNING MP305: S3 does not answer.")
	}
}

// deployed starts the containers. Some faults of this tool change the app after it.
func (f *fake) deployed(dir string, app, before *standin.App) {
	a := f.inApp[app.ID]
	if before == nil {
		a = &fakeApp{App: app, wal: 3}
		f.inApp[app.ID] = a
		f.start(a)
		if f.Broken("no link") {
			os.Remove(filepath.Join(dir, ".bunny", "app.json"))
		}
	} else {
		if f.Broken("no effect") {
			*app = *before
			return
		}
		a.before, a.old = before.Containers[database].Image, 2
		if !a.crashed {
			a.lines = append(a.lines, a.line(before.Pods, "[magic] INFO MP215: The database stopped cleanly."))
		}
		f.start(a)
		if f.Broken("lost rows") {
			a.rows--
		}
		if f.Broken("other registry") {
			db := app.Containers[database]
			db.Registry = "8"
			app.Containers[database] = db
		}
	}
	if f.started != nil {
		f.started(dir, a)
	}
}

func (f *fake) console(app *standin.App, container, script string) (string, int) {
	if f.exec != nil {
		return f.exec(container, script)
	}
	if strings.Contains(script, tlsScript) && (container != client || app.Containers[client].Env["PGSSLMODE"] != "prefer") {
		return hunter, 1
	}
	return f.inside(f.inApp[app.ID], script)
}

// fakeStart is the time of the start number 0. Each next one is a minute later.
var fakeStart = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

func fakeStarted(starts int) int64 {
	return fakeStart.Add(time.Duration(starts) * time.Minute).UnixMicro()
}

// logs answers with the form of a real answer.
func (f *fake) logs(app *standin.App, path string) (string, int) {
	a := f.inApp[app.ID]
	switch f.Fault {
	case "log form":
		return "<html>" + hunter, 0
	case "log error":
		return hunter, 1
	case "log silent":
		return "[]", 0
	}
	list, all := []object{a.line(1, "password "+hunter)}, a.lines
	if f.log != nil {
		all = nil
		for i, pod := range f.log() {
			for l := range strings.Lines(pod) {
				all = append(all, a.line(i+1, l))
			}
		}
	}
	word, _, _ := strings.Cut(path[strings.Index(path, "=")+1:], "&")
	for _, l := range all {
		if strings.Contains(l["message"].(object)["log"].(string), word) {
			list = append(list, l)
		}
	}
	return standin.Text(object{"items": list})
}

var wrote = regexp.MustCompile(`md5\('([0-9a-f]{8}):' .*generate_series\(([0-9]+), ([0-9]+)\)`)

// backups answers the scripts of the package reliability, which have other marks.
func (f *fake) backups(a *fakeApp, script string) (string, int) {
	out, stopped := "", f.Broken("backups stop")
	switch is := func(s string) bool { return strings.Contains(script, s) }; {
	case is(momentScript):
		if a.asked == 0 { // Later, the next backup is before this moment.
			a.moment = "2026-12-25T10:00:30.000001Z"
		}
		out = "moment=" + map[bool]string{true: "none", false: "2026-12-25T10:00:30.000001Z"}[f.Broken("no moment")] + "\n"
	case is(interruptedScript):
		label := "20261225-100000F"
		switch {
		// The target starts a new backup, and this one is complete at the end.
		case f.Broken("started again at the end"), f.Broken("started again on the target") && a.starts == 1:
			label = "20261225-095900F"
		case f.Broken("no interrupted backup"):
			label = "none"
		case f.Broken("two interrupted backups"):
			label += ".20261225-100030F"
		}
		out = "interrupted=" + label + "\n"
	case is("touch " + allowBackup):
		a.allowed = true
	case is(infoScript):
		prior := "20261225-100000F"
		if f.Broken("other base") {
			prior = "other"
		}
		started := fakeStarted(a.starts) / 1e6
		if f.Broken("stale full") {
			started--
		}
		out = fmt.Sprintf(`[{"backup":[{"label":"20261225-100000F","type":"full","error":false,"timestamp":{"start":%d},"archive":{"start":"000000010000000000000001"}},
			{"label":"20261225-100000F_20261225-100100I","prior":"%s","type":"incr","error":false}]}]`, started, prior) + "\n"
		if a.Containers[database].Env["BACKUP_PASSPHRASE"] == secretPassphrase {
			cipher := "aes-256-cbc"
			if f.Broken("plain repository") {
				cipher = "none"
			}
			out = strings.Replace(out, `"backup":`, `"cipher":"`+cipher+`","backup":`, 1)
			if a.asked == 2 {
				prior := "20261225-100000F_20261225-100100I"
				if f.Broken("different chain") {
					prior = "20261225-100000F_20261225-100130I"
				}
				if f.Broken("broken chain") {
					prior = "other"
				}
				out = strings.Replace(out, `]}`, `,{"label":"20261225-100000F_20261225-100200I","prior":"`+prior+`","type":"incr","error":false}]}`, 1)
			}
		}
		if f.Broken("missing full") {
			out = `[{"backup":[]}]` + "\n"
		}
		if f.Broken("failed full") {
			out = strings.Replace(out, "false", "true", 1)
		}
		if f.Broken("not full") {
			out = strings.Replace(out, "full", "incr", 1)
		}
	case is("test-s3-is-closed"):
		a.marked = is("touch /")
	case is("hosts=closed"), is("hosts=normal"):
		a.closed = is("hosts=closed")
		if a.waits && !a.closed {
			a.waits = false
			a.say("[magic] INFO MP201: The database accepts connections.")
		}
	case is("/dev/tcp/"):
		out = map[bool]string{true: "s3=closed\n", false: "s3=open\n"}[a.closed]
	case a.crashed, a.waits:
		return hunter, 1
	case is("repo-ls"):
		out = "expected=3\nin_s3=" + map[bool]string{true: "2\n", false: "3\n"}[f.Broken("file missing")]
	case is("pg_current_wal_insert_lsn"):
		out = fmt.Sprintf("wal=00000001%016X\n", a.wal)
	case is("pg_switch_wal"):
		a.wal++
		out = fmt.Sprintf("wal=00000001%016X\nswitched=true\n", a.wal)
	case is("last_archived_wal"):
		last := a.wal
		if stopped {
			last--
		}
		out = fmt.Sprintf("archived=00000001%016X\n", last)
	case is("backup now"):
		a.asked++
	case is("magic-postgres status"):
		pick := func(fault, bad, good string) string {
			return map[bool]string{true: bad, false: good}[f.Broken(fault)]
		}
		label := "20261225-100000F"
		if a.asked > 0 {
			label += fmt.Sprintf("_20261225-10%02d00I", a.asked)
		}
		if f.Broken("different chain") && a.asked == 1 {
			label = "20261225-100000F_20261225-100130I"
		}
		out = "Protection    " + pick("at risk", "AT RISK. Read the lines below, and the log.", "Protected. S3 has your changes, except those of the last BACKUP_INTERVAL.") +
			"\nLast backup   " + label + ", from 2026-12-25T10:00:00Z\n"
		if a.paused && !f.Broken("already complete") || f.Broken("no new backup") {
			out = "Last backup   none\n"
		}
		if a.asked > 0 {
			name := a.asked - 1 + map[bool]int{false: 1}[f.Broken("old backup")]
			out += "Your request  " + pick("backup fails", "failed at 2026-12-25T10:01:00Z. The log has the reason.",
				fmt.Sprintf("done at 2026-12-25T10:01:00Z: 20261225-100000F_20261225-10%02d00I", name)) + "\n"
		}
		out += "Changes       " + map[bool]string{true: "5 files wait too long for S3", false: "0 files wait for S3"}[a.closed] + "\nGaps          " + pick("gap", "closed. You cannot restore a moment inside a gap.", "none") + "\n"
	default:
		return hunter, 1
	}
	return fmt.Sprintf("login text\n@reliability begin\n%s@reliability exit=0\n", out), 0
}

func (f *fake) inside(a *fakeApp, script string) (string, int) {
	if strings.Contains(script, "@reliability begin") {
		return f.backups(a, script)
	}
	out := ""
	switch m := wrote.FindStringSubmatch(script); {
	case strings.Contains(script, pausedScript):
		out = fmt.Sprintf("state=%s\n", map[bool]string{true: "T", false: "S"}[a.paused && !f.Broken("not paused")])
	case strings.Contains(script, tlsScript):
		out = fmt.Sprintf("started=%d\n", fakeStarted(a.starts))
		if f.Broken("wrong start") {
			out = "started=1\n"
		}
		if !f.Broken("no TLS state") {
			out += fmt.Sprintf("tls=%t\n", f.Broken("unexpected TLS"))
		}
	case strings.Contains(script, "kill -STOP"):
		a.crashed = !f.Broken("no crash")
		out = "killed=yes\n"
	case strings.Contains(script, crash.EndScript):
		out = "cluster=in_production\nsupervisor=" + map[bool]string{true: "T\nalive=0\n", false: "S\nalive=9\n"}[a.crashed]
	case strings.Contains(script, crash.RestartScript):
		if f.Broken("no new start") {
			a.crashed = false
			break
		}
		if f.start(a); f.Broken("lost in the crash") {
			a.rows--
		}
	case strings.Contains(script, "/tmp/confirmed"):
		out = "confirmed=7\nlast=1766743200000000\nsum=" + contentOf("7 rows") + "\n"
	case a.crashed, a.waits:
		return fmt.Sprintf("%s\n%s\n@update exit=1\n", begin, hunter), 1
	case strings.Contains(script, "'kept='"):
		kept, rows := 7, "7 rows"
		if f.Broken("lost confirmed row") {
			kept, rows = 6, "6 rows"
		}
		if f.Broken("other row for a lost one") {
			rows = "6 rows and a different one"
		}
		out = fmt.Sprintf("kept=%d\nsum=%s\n", kept, contentOf(rows))
	case strings.Contains(script, facts.InstallScript):
		out = "installed=5\n"
	case m != nil:
		a.run = m[1]
		if from, _ := strconv.Atoi(m[2]); from == a.rows+1 {
			a.rows, _ = strconv.Atoi(m[3])
		}
		out = "written=" + m[3] + "\n"
	case strings.Contains(script, readyScript):
		out = "ready=42\n"
	case strings.Contains(script, aliveScript):
		out = fmt.Sprintf("alive=%t\n", !f.Broken("silent app"))
	case strings.Contains(script, "downtime_us="):
		out = "downtime_us=29000000\n"
		if f.Broken("no app after the change") {
			out = "downtime_us=none\n"
		}
	case strings.Contains(script, facts.Script):
		running, starts := a.image(database), a.starts
		if a.old > 0 {
			a.old--
			running, starts = a.before, starts-1
		}
		if f.Broken("same content") {
			running = "same"
		}
		if f.Broken("wrong content") {
			running += "x"
		}
		pick := func(fault, bad, good string) string {
			return map[bool]string{true: bad, false: good}[f.Broken(fault)]
		}
		out = fmt.Sprintf("container=%d\nbuild=%s\nversion=%s\nsystem_id=%s\ncatalog=%s\nstarted=%d\nrows=%d\nsum=%s\n", fakeStart.Unix()+int64(60*starts), contentOf(running),
			pick("major", "200001", "190001"), pick("other database", "7", "7400"), pick("catalog", "2", "1"), fakeStarted(starts), a.rows, facts.Sum(a.run, a.rows))
		if a.Containers[database].Env["BACKUP_NAME"] != "" && f.Broken("wrong restore database") {
			out = strings.Replace(out, "system_id=7400", "system_id=1234", 1)
		}
		for _, name := range facts.Extensions {
			out += name + "=" + pick("extension version", "2.0", "1.0") + "\n"
		}
		for name, answer := range facts.Answers {
			out += name + "=" + cmp.Or(pick("extension answer", "1", ""), answer) + "\n"
		}
		out += "indexes=170\n"
	default:
		return fmt.Sprintf("%s\n%s\n@update exit=1\n", begin, hunter), 1
	}
	return fmt.Sprintf("login text\n%s\n%s@update exit=0\n", begin, out), 0
}
