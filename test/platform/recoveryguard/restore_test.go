package recoveryguard

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
	recovery "github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/facts"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/files"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// disk is the volume of one app, with its log.
type disk struct {
	log, approval, state, label, place string
	open, held, begun                  bool
	rows, starts, ticks                int
	// orders are ranges, and wal is the last change file that a script ended.
	orders [][2]int
	wal    int
	// ended are the orders in complete change files. S3 gets them with the next look.
	ended [][2]int
	// loaded is true after the first bulk rows, writing during a batch, and found after a
	// look at the process of the writer.
	loaded, writing, found bool
}

// started is the start time of the database.
func (d *disk) started() time.Time {
	return time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC).Add(time.Duration(d.starts) * 80 * time.Second)
}

// restoreFake restores in memory. The real image proves the same steps: see
// TestRealRestore.
type restoreFake struct {
	*fake
	broken string
	// closes is how many looks at a used approval end without the last mark.
	closes int
	// interrupted is true if a restore needs a second start.
	interrupted bool
	disks       map[string]*disk
	// files and rows are what S3 has for each place.
	files  map[string]map[string]string
	rows   map[string]int
	orders map[string][][2]int
	last   int
	// ended is true after a batch that ended too early. The restart waits for it, so the
	// writer always ends first.
	ended atomic.Bool
	// quit ends a batch that waits for a restart.
	quit func() bool
	// source is the name of the first app, and passphrase is its setting.
	source, passphrase string
	// owner has the volume that restores each place, and done tells if it ended.
	owner map[string]string
	done  map[string]bool
}

func newRestoreFake(broken string) *restoreFake {
	f := &restoreFake{fake: newFake(), broken: broken, disks: map[string]*disk{}, files: map[string]map[string]string{}, rows: map[string]int{}, orders: map[string][][2]int{}, owner: map[string]string{}, done: map[string]bool{}, quit: func() bool { return false }}
	f.started, f.stopped = f.start, func(*fakeApp) {}
	f.logs = func(a *fakeApp) string { return f.disks[a.ID].log }
	f.exec = f.script
	if broken == "writer ends before the restart" {
		f.Hook = func(call string) {
			for i := 0; i < 5000 && strings.HasPrefix(call, "apps restart") && !f.ended.Load(); i++ {
				time.Sleep(time.Millisecond)
			}
		}
	}
	return f
}

func (f *restoreFake) backup(d *disk) {
	if f.last++; f.files[d.place] == nil {
		f.files[d.place] = map[string]string{}
	}
	d.label = fmt.Sprintf("20261225-10%04dF", f.last)
	f.files[d.place][d.label], f.rows[d.place] = "x", d.rows
}

func (f *restoreFake) start(a *fakeApp) {
	d, env := f.disks[a.ID], a.db().Env
	if f.source == "" {
		f.source, f.passphrase = a.Name, env["BACKUP_PASSPHRASE"]
	}
	if d == nil {
		d = &disk{}
		f.disks[a.ID] = d
	}
	say := func(m message.Message, details ...string) { d.log += m.Text(details...) + "\n" }
	if d.place = env["BACKUP_NAME"]; d.place == "" {
		d.place = a.ID
	}
	from := d.place
	if env["RESTORE_FROM"] != "" {
		from = env["RESTORE_FROM"]
	}
	approval := env[approvalName]
	valid := approval != "" && (approval == d.approval || f.broken == "used approval works")
	d.starts++
	line := func(before time.Duration, pid int, text string) {
		d.log += fmt.Sprintf("%s UTC [%d] LOG:  %s\n", d.started().Add(-before).Format("2006-01-02 15:04:05.000"), pid, text)
	}
	if n := len(d.orders) - 1; d.open && n >= 0 {
		// Nobody confirmed the last ten orders, but a look saw them.
		switch end := d.orders[n][1]; f.broken {
		case "restart loses the newest order":
			d.orders[n][1]--
		case "restart loses an older order":
			d.orders = append(d.orders[:n:n], [2]int{d.orders[n][0], end - 5}, [2]int{end - 3, end})
		}
	}
	if d.open {
		if f.broken != "no stop" {
			line(10*time.Second, 30+d.starts-1, "received fast shutdown request")
			for pid, cut := range map[int]bool{900: d.writing, 901: true} { // 901 is a different session.
				if cut {
					d.log += d.started().Add(-9*time.Second).Format("2006-01-02 15:04:05.000") + fmt.Sprintf(" UTC [%d] FATAL:  terminating connection due to administrator command\n", pid)
				}
			}
			if f.broken != "stop without an end" {
				line(6500*time.Millisecond, 30+d.starts-1, "database system is shut down")
			}
		}
		// Each start stops a private server, also after a crash.
		line(300*time.Millisecond, 20, "starting PostgreSQL 18.1 on x86_64")
		line(200*time.Millisecond, 20, "received fast shutdown request")
		line(100*time.Millisecond, 20, "database system is shut down")
	}
	line(0, 30+d.starts, "starting PostgreSQL 18.1 on x86_64")
	if d.state = ""; approval != "" {
		d.state = "in the settings, but without an effect. Remove RESTORE_APPROVAL."
	}
	owner := f.owner[d.place]
	switch {
	case d.open && owner != "" && owner != a.ID && f.broken != "old volume opens" && !(f.broken == "old volume opens later" && f.done[d.place]):
		reason := "an earlier restore did not end: a restore to a different volume has the ID x"
		if f.done[d.place] && f.broken != "wrong reason" {
			reason = "this volume is older than the last restore: that restore has the ID x"
		}
		if f.broken == "old volume writes" {
			f.files[d.place]["new"] = "x"
		}
		say(message.RestoreUnsettled, reason)
		return
	case d.open:
		if f.broken == "restores again" {
			say(message.Restoring)
		}
	case valid && f.broken == "setting is lost":
		say(message.ApprovalNeeded)
		return
	case valid:
		say(message.Restoring)
		if from == d.place {
			f.owner[d.place] = a.ID
		}
		if !d.begun && f.interrupted {
			d.begun = true
			return
		}
		say(message.Restored)
		f.done[d.place] = true
		if d.orders = slices.Clone(f.orders[from]); f.broken == "lost order" {
			d.orders[0][0]++
		} else if f.broken == "lost unknown order" { // It is in the batch of the restart, and nobody confirmed it.
			d.orders[len(d.orders)-2][1]--
		}
		d.open, d.rows, d.held, d.state = true, f.rows[from], env["RESTORE_FROM"] != "" && f.broken != "jobs of a copy", "used at this start. Remove it."
		if env[momentName] != "" && f.broken != "later rows" {
			d.rows = 2 * rowsEach
		}
		switch f.broken {
		case "lost row":
			d.rows--
		case "status is silent":
			d.state = ""
		case "original changes":
			f.files[from]["new"] = "x"
		}
		if f.broken != "no new backup" {
			f.backup(d)
		}
	case approval != "":
		say(message.ApprovalWrong)
		return
	case len(f.files[from]) > 0:
		if d.approval = a.ID + "/" + d.place + "/" + strings.Repeat("A", 26); f.broken == "approval of another app" {
			d.approval = "other/" + d.place + "/" + strings.Repeat("A", 26)
		}
		if f.broken == "refusal writes" {
			f.files[from]["new"] = "x"
		}
		say(message.ApprovalOffered, "The setting is "+approvalName+"="+d.approval)
		say(message.ApprovalNeeded)
		return
	default:
		say(message.Creating)
		d.open = true
		f.backup(d)
	}
	if d.held {
		say(message.CopyHeld)
	}
	switch env["BACKUP_PASSPHRASE"] {
	case secretNames[1]:
		if f.broken == "warning without name" {
			say(message.EncryptionOff)
		} else if f.broken != "missing source warning" {
			say(message.EncryptionOff, "The file .env did not have SECRET_BACKUP_PASSPHRASE when the CLI sent the settings.")
		}
	case "":
		if f.broken != "missing restore warning" {
			say(message.EncryptionOff)
		}
	default:
		if f.broken == "warning with passphrase" {
			say(message.EncryptionOff)
		}
	}
	say(message.Ready)
}

func (f *restoreFake) script(a *fakeApp, script string) (string, int) {
	d := f.disks[a.ID]
	if strings.Contains(script, "@reliability begin") {
		return f.load(d, script)
	}
	is := func(s string) bool { return strings.Contains(script, s) }
	out := ""
	switch {
	case !d.open:
		return hunter, 1
	case is(statusScript) && d.state != "" && f.closes > 0:
		if f.closes--; f.broken == "container ends" {
			d.starts++
		} else if f.broken == "status fails" {
			return begin + "\n@guard exit=7\n", 0
		}
		return begin + "\n" + hunter, 1
	case is(statusScript):
		if d.state != "" {
			out = "Approval      " + d.state + "\n"
		}
		out += "Last backup   " + d.label + ", from 2026-12-25T10:00:00Z\nYour request  done at 2026-12-25T10:00:00Z: " + d.label +
			"\nChanges       0 files wait for S3\nGaps          none\n"
	case is(facts.Script):
		system := "7"
		if f.broken == "other database" && d.held {
			system = "8"
		}
		// The driver knows the sum of its rows.
		out = fmt.Sprintf("build=b\nversion=180001\nsystem_id=%s\ncatalog=1\nstarted=%d\nrows=%d\nsum=%s\nindexes=9\nask_vector=500\nask_postgis=499-500-501\nask_trgm=%s\nask_hstore=500\n",
			system, d.started().UnixMicro(), d.rows, facts.Sum(strings.Split(f.source, "-")[2], d.rows), "99-990-991-992-993-994-995-996-997-998-999")
		for _, x := range []string{"amcheck", "vector", "postgis", "pg_trgm", "hstore"} {
			out += "ext_" + x + "=1.0\n"
		}
	case is(ticksScript):
		launch, after := "on", d.ticks+5
		if d.held {
			launch, after = "off", d.ticks
		}
		out = fmt.Sprintf("jobs=1\nlaunch=%s\nbefore=%d\nslept=6\nafter=%d\n", launch, d.ticks, after)
		d.ticks = after
	case is(facts.InstallScript):
		out = "installed=5\n"
	case is(jobScript):
		out = "job=1\n"
	case is(momentScript):
		out = "moment=2026-12-25T10:00:00Z\n"
	case is("update_rows"):
		_, to, _ := strings.Cut(script, "'written=' || ")
		to, _, _ = strings.Cut(to, `"`)
		d.rows, _ = strconv.Atoi(to)
		f.rows[d.place], out = d.rows, "written="+to+"\n"
	case is("pg_switch_wal"):
		_, n, _ := strings.Cut(script, "'files=' || ")
		n, _, _ = strings.Cut(n, `"`)
		out = "files=" + n + "\n"
	case is(firstScript):
		out = "ready=42\n"
	case is(backupScript):
		f.backup(d)
	default:
		return hunter, 1
	}
	return fmt.Sprintf("%s\n%s@guard exit=0\n", begin, out), 0
}

// load knows the scripts of the package reliability.
func (f *restoreFake) load(d *disk, script string) (string, int) {
	out, code := "", 0
	is := func(s string) bool { return strings.Contains(script, s) }
	if _, small, ok := strings.Cut(script, "; echo "); ok && is("| gzip -d |") {
		small, _, _ = strings.Cut(small, " ")
		b, _ := base64.StdEncoding.DecodeString(small)
		z, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return hunter, 1
		}
		b, _ = io.ReadAll(z)
		script = string(b)
	}
	const head = "began=2026-12-25T10:00:00Z\nserver=1|7|x\nusage=1 2 3\n"
	const tail = "ended=2026-12-25T10:00:00Z\ncomplete=yes\n"
	chunks := ""
	for n := range 4 {
		chunks += fmt.Sprintf("chunk=%d 17000:1 300:1 16500:%d\n", n, n)
	}
	switch m := batched.FindStringSubmatch(script); {
	case !d.open:
		return hunter, 1
	case m != nil:
		first, _ := strconv.Atoi(m[1])
		last, _ := strconv.Atoi(m[2])
		end := last
		if long := last-first+1 == restartOrders; long && f.broken != "restart is late" {
			end = first + 99
		}
		d.orders = append(d.orders, [2]int{first, end})
		confirmed := end
		if starts := d.starts; end < last { // The restart cuts this batch, and the last answers are lost.
			code, confirmed = 1, end-10
			d.writing = f.broken != "writer ends at once"
			for i := 0; i < 5000 && d.writing && d.starts == starts && !f.quit() && (f.broken != "writer ends before the restart" || !d.found); i++ {
				f.Mu.Unlock()
				time.Sleep(time.Millisecond)
				f.Mu.Lock()
			}
			d.writing = false
			f.ended.Store(true)
		}
		for n := first; n <= confirmed; n++ {
			out += fmt.Sprintf("confirmed=%d\n", n)
		}
	case is("all_indexes"):
		if f.broken == "lost bulk row" && d.state != "" {
			chunks = strings.Replace(chunks, "17000:1", "16999:1", 1)
		}
		ranges := []string{}
		for _, r := range d.orders {
			ranges = append(ranges, fmt.Sprintf("%d-%d", r[0], r[1]))
		}
		out = head + chunks + "outside=0\nindexes=7 0\norders=" + strings.Join(ranges, " ") + "\nwrong=0 0\n" + tail
	case is("prepare chunk_documents"):
		out, d.loaded = head+"wal_written=1\n"+tail, true
		if !is("drop schema") {
			out = head + chunks + "wal_written=1\n" + tail
		}
	case is("'beside='"):
		if out = "beside=200\n"; f.broken == "bulk rows stop the orders" {
			out = "beside=0\n" // All orders came after the last bulk transaction.
		}
	case is("'writer='"):
		if out = "writer=none\n"; d.writing {
			out, d.found = "writer=900\n", true
		}
	case is("'uploaded='"):
		// The clock goes on 80 seconds during the restart. No look sees a waiting file.
		at, uploaded := d.started(), d.started().Add(-20*time.Second)
		if d.starts == 1 && d.loaded && f.broken == "slow first rows" {
			at, uploaded = at.Add(70*time.Second), at.Add(65*time.Second)
		} else if d.starts > 1 && f.broken == "slow archive" {
			uploaded = at.Add(-5 * time.Second)
		} else if d.starts > 1 {
			uploaded = at.Add(-70 * time.Second)
		}
		out = fmt.Sprintf("at=%d\noldest=none\nuploaded=%d\n", at.Unix(), uploaded.Unix())
	case is("'switched='"):
		d.wal, d.ended = d.wal+1, slices.Clone(d.orders)
		out = fmt.Sprintf("wal=%024X\nswitched=true\n", d.wal)
	case is("'archived='"):
		out, f.orders[d.place] = fmt.Sprintf("archived=%024X\n", d.wal), d.ended
	case is("'orders=' || count"):
		_, text, _ := strings.Cut(script, "where n > ")
		text, _, _ = strings.Cut(text, `"`)
		last, _ := strconv.Atoi(text)
		n, newest := 0, 0
		for _, r := range d.orders {
			if r[1] > last {
				n, newest = n+r[1]-max(r[0], last+1)+1, r[1]
			}
		}
		out = fmt.Sprintf("orders=%d\nnewest=%d\n", n, newest)
	default:
		return hunter, 1
	}
	return fmt.Sprintf("@reliability begin\n%s@reliability exit=%d\n", out, code), code
}

var batched = regexp.MustCompile(`generate_series\(([0-9]+)::bigint, ([0-9]+)\) n order`)

// zone answers file requests and lists one file on each page.
func (f *restoreFake) zone(r *http.Request) (*http.Response, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/restore.json") {
		bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		place := strings.TrimSuffix(strings.TrimPrefix(key, objects), "/restore.json")
		d := f.disks[f.owner[place]]
		if d == nil || f.broken == "missing receipt" {
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
		}
		a, _ := recovery.ParseApproval(d.approval)
		digest := approvalDigest(bucket, a)
		receipt := recovery.Receipt{Version: 1, Place: bucket + "/" + place}
		if f.done[place] {
			receipt.Done = &recovery.Done{Approval: digest}
		} else {
			receipt.Open = &recovery.Attempt{ID: a.ID, Approval: digest, Request: digest, Kind: recovery.Recovery, Source: receipt.Place}
			switch f.broken {
			case "other receipt":
				a.App = "other"
				receipt.Open.Approval = approvalDigest(bucket, a)
			case "failed receipt":
				receipt.Open.Failed = true
			case "ends after the read":
				d.log += message.Restored.Text() + "\n"
			}
		}
		data, _ := json.Marshal(receipt)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
	}
	if strings.HasSuffix(r.URL.Path, listFile) {
		text := cipherMark + "x"
		if (f.passphrase == "" || f.passphrase == secretNames[1]) != (f.broken == "other encryption") {
			text = "[backup:current]"
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(text))}, nil
	}
	q, keys := r.URL.Query(), []string{}
	for place, files := range f.files {
		for name := range files {
			if key := objects + place + "/" + name; strings.HasPrefix(key, q.Get("prefix")) && key > q.Get("continuation-token") {
				keys = append(keys, key)
			}
		}
	}
	slices.Sort(keys)
	text := "<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>"
	if len(keys) > 0 {
		text = fmt.Sprintf("<ListBucketResult><IsTruncated>%t</IsTruncated><NextContinuationToken>%s</NextContinuationToken><Contents><Key>%[2]s</Key><Size>1</Size></Contents></ListBucketResult>", len(keys) > 1, keys[0])
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(text))}, nil
}

func restore(f *restoreFake, group string) *Restore {
	d := driver(f.fake)
	d.Connect = func(region base.Place, zone, key string) (*files.Zone, error) {
		z, err := files.Bunny(region, zone, key)
		if err == nil {
			z.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				answer, err := f.zone(r)
				if err == nil { // The shared check also wants the name of the zone.
					text, _ := io.ReadAll(answer.Body)
					named := strings.Replace(string(text), "<ListBucketResult>", "<ListBucketResult><Name>"+zone+"</Name>", 1)
					answer.Body = io.NopCloser(strings.NewReader(named))
				}
				return answer, err
			})
		}
		return z, err
	}
	f.interrupted = group == groupInterrupted && f.broken != "too fast"
	return &Restore{Driver: d, Group: group, Files: 250}
}

// withApproval are the groups that restore. TestDeletion has the other one.
var withApproval = []string{groupLost, groupCopy, groupInterrupted}

func TestRestore(t *testing.T) {
	fakes, runs := map[string]*restoreFake{}, map[string]*Restore{}
	for _, group := range withApproval {
		fakes[group] = newRestoreFake("")
		runs[group] = restore(fakes[group], group)
	}
	dir := root(t)
	results, err := RunGroups(t.Context(), dir, config(), withApproval, func(group string) *Restore { return runs[group] })
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range results {
		d := runs[s.Group].Driver
		f := fakes[s.Group]
		clean(t, f.fake, d)
		if s.Group == groupInterrupted {
			source, restored := f.inApp[d.source.Book.App.ID], f.inApp[d.guard.Book.App.ID]
			if _, has := source.Secrets[secretNames[1]]; has || f.passphrase != secretNames[1] || restored.db().Env["BACKUP_PASSPHRASE"] != "" {
				t.Error("the source needs only the secret name and the restore needs no passphrase")
			}
		}
		if s.Encrypted == (s.Group == groupInterrupted) || s.Group != GroupNames[i] || s.Result != "pass" || len(s.Apps) != Groups[s.Group] || s.Fencing != "not-claimed" || s.Cleanup != "complete" {
			t.Errorf("%+v", s)
		}
		if _, err := os.Stat(filepath.Join(d.source.dir, RestoreResultFile)); err != nil {
			t.Error(err)
		}
		if s.Group != groupInterrupted && s.Times[map[string]string{groupLost: "lost_volume", groupCopy: "moment", groupLoad: "lost_volume"}[s.Group]+"_deploy_to_first_query"] == "" {
			t.Errorf("%s: %v", s.Group, s.Times)
		}
	}
}

// TestRestoreFaults breaks one fact at a time. Each one must fail the run, and leave
// nothing.
func TestRestoreFaults(t *testing.T) {
	for broken, x := range map[string][2]string{
		"approval of another app":        {groupLost, "a different app"},
		"refusal writes":                 {groupLost, "S3 CHANGED"},
		"setting is lost":                {groupLost, "no first query"},
		"lost row":                       {groupLost, "ROWS ARE LOST"},
		"status is silent":               {groupLost, "used the approval"},
		"no new backup":                  {groupLost, "no new full backup"},
		"restores again":                 {groupLost, "BEGAN A RESTORE"},
		"used approval works":            {groupLost, "OPENED A DATABASE"},
		"other database":                 {groupCopy, "NOT THE DATABASE"},
		"jobs of a copy":                 {groupCopy, "jobs are not off"},
		"original changes":               {groupCopy, "ORIGINAL CHANGED"},
		"later rows":                     {groupCopy, "ROWS ARE LOST"},
		"too fast":                       {groupInterrupted, "ended before the stop"},
		"ends after the read":            {groupInterrupted, "ended before the stop"},
		"missing receipt":                {groupInterrupted, "no receipt for the open restore"},
		"other receipt":                  {groupInterrupted, "receipt does not show an open restore for this approval"},
		"failed receipt":                 {groupInterrupted, "receipt does not show an open restore for this approval"},
		"lost order":                     {groupLoad, "ROWS ARE LOST"},
		"lost unknown order":             {groupLoad, "ROWS ARE LOST: the source had"},
		"lost bulk row":                  {groupLoad, "ROWS ARE LOST"},
		"bulk rows stop the orders":      {groupLoad, "no order between the first and the last bulk transaction"},
		"restart loses the newest order": {groupLoad, "ROWS ARE LOST: after the restart"},
		"restart loses an older order":   {groupLoad, "ROWS ARE LOST: after the restart"},
		"no stop":                        {groupLoad, "no clean stop in the log"},
		"stop without an end":            {groupLoad, "no clean stop in the log"},
		"writer ends at once":            {groupLoad, "the writer ended first"},
		"writer ends before the restart": {groupLoad, "no clean stop in the log"},
		"restart is late":                {groupLoad, "not during the writes"},
		"old volume opens":               {groupInterrupted, "while the restore is open: THE IMAGE CREATED, RESTORED, OR OPENED A DATABASE: MP201"},
		"old volume opens later":         {groupInterrupted, "after the restore: THE IMAGE CREATED, RESTORED, OR OPENED A DATABASE: MP201"},
		"old volume writes":              {groupInterrupted, "S3 CHANGED"},
		"wrong reason":                   {groupInterrupted, "correct reason"},
		"missing source warning":         {groupInterrupted, "no warning MP324"},
		"missing restore warning":        {groupInterrupted, "no warning MP324"},
		"warning without name":           {groupInterrupted, "does not name"},
		"warning with passphrase":        {groupLost, "MP324 with a real"},
		"other encryption":               {groupInterrupted, "setting of the passphrase"},
	} {
		t.Run(broken, func(t *testing.T) {
			t.Parallel()
			f := newRestoreFake(broken)
			r := restore(f, x[0])
			if slices.Contains([]string{"missing source warning", "missing restore warning", "warning without name", "setting is lost", "no new backup", "no stop", "stop without an end", "writer ends before the restart", "wrong reason", "missing receipt"}, broken) {
				r.Time.Ready = short
			}
			s, err := r.Run(t.Context(), root(t), config())
			if err == nil || s.Result != "fail" || !strings.Contains(err.Error(), x[1]) || strings.Contains(err.Error(), hunter) {
				t.Fatalf("%s %v", s.Result, err)
			}
			clean(t, f.fake, r.Driver)
		})
	}
}

// TestClosedSession closes a session during the status. Only this gets a new look, and only the
// same start of the database can pass.
func TestClosedSession(t *testing.T) {
	for name, x := range map[string]struct {
		broken string
		closes int
		want   string
	}{
		"two times":          {"", 2, ""},
		"always":             {"", 1 << 30, "no status with an end"},
		"container ends":     {"container ends", 1, "STARTED AGAIN DURING THE STATUS"},
		"the command failed": {"status fails", 1, "status: the command failed with the code 7"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRestoreFake(x.broken)
			f.closes = x.closes
			r := restore(f, groupCopy)
			if x.want == "no status with an end" {
				r.Time.Call = short
			}
			s, err := r.Run(t.Context(), root(t), config())
			if x.want == "" && (err != nil || s.Result != "pass" || f.closes != 0) ||
				x.want != "" && (err == nil || s.Result != "fail" || !strings.Contains(err.Error(), x.want) || strings.Contains(err.Error(), hunter)) {
				t.Fatalf("%s %v, %d left", s.Result, err, f.closes)
			}
			clean(t, f.fake, r.Driver)
		})
	}
}

// TestRestoreKilled leaves the folders of a run at each change, like SIGKILL. One command
// removes everything.
func TestRestoreKilled(t *testing.T) {
	for _, group := range []string{groupLost, groupCopy, groupInterrupted, groupLoad} {
		for at := 1; ; at++ {
			f := newRestoreFake("")
			r := restore(f, group)
			dir, n := root(t), 0
			own, saved := filepath.Join(dir, group), filepath.Join(t.TempDir(), "saved")
			f.Hook = func(call string) {
				if strings.HasPrefix(call, "storage zones create") || strings.HasPrefix(call, "apps ") && !slices.Contains([]string{"list", "show", "volumes", "endpoints", "console"}, strings.Fields(call)[1]) {
					if n++; n == at {
						os.CopyFS(saved, os.DirFS(dir))
						panic("killed")
					}
				}
			}
			killed := func() (killed bool) {
				defer func() {
					if x := recover(); x != nil && x != "killed" {
						panic(x)
					} else {
						killed = x != nil
					}
				}()
				os.Mkdir(own, 0o700)
				if err := r.reserve(own, config(), Groups[group]); err != nil {
					t.Error(err)
				}
				if err := r.test(t.Context()); err != nil {
					t.Error(err)
				}
				return false
			}()
			if !killed {
				if at < 7 {
					t.Errorf("%s: only %d changes", group, at)
				}
				break
			}
			f.Hook = nil
			for _, u := range r.units {
				u.dir = filepath.Join(saved, group, u.Book.Run)
			}
			if err := driver(f.fake).CleanupAll(t.Context(), saved); err != nil {
				t.Errorf("%s %d: %v", group, at, err)
			}
			clean(t, f.fake, r.Driver)
		}
	}
}

// TestRestoreInterrupted stops the run at some commands. The cleanup removes everything.
func TestRestoreInterrupted(t *testing.T) {
	for _, group := range []string{groupLost, groupCopy, groupInterrupted, groupLoad} {
		for at := 5; at < 400; at += 13 {
			f := newRestoreFake("")
			r := restore(f, group)
			ctx, cancel := context.WithCancel(t.Context())
			f.quit = func() bool { return ctx.Err() != nil }
			var n atomic.Int64
			f.Hook = func(string) {
				if n.Add(1) == int64(at) {
					cancel()
				}
			}
			if s, err := r.Run(ctx, root(t), config()); s.Cleanup != "complete" {
				t.Errorf("%s %d: %v", group, at, err)
			}
			cancel()
			clean(t, f.fake, r.Driver)
		}
	}
}

// TestLoadTimes wants the stop of the server that had the writes, and an archive time that
// includes the restart. No look sees a waiting file.
func TestLoadTimes(t *testing.T) {
	for broken, want := range map[string][2]string{"": {"0.0", "10.0"}, "slow archive": {"0.0", "75.0"}, "slow first rows": {"65.0", "10.0"}} {
		f := newRestoreFake(broken)
		s, err := restore(f, groupLoad).Run(t.Context(), root(t), config())
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(s.Passed, func(s base.Step) bool { return strings.Contains(s.Name, "restart the source") })
		first, restart := s.Passed[i-1].Facts, s.Passed[i].Facts
		if got := [2]string{first["archive_seconds"], restart["archive_seconds"]}; got != want || restart["stop_seconds"] != "3.5" {
			t.Errorf("%s: %v %v", broken, first, restart)
		}
	}
}

func TestRestoreCommands(t *testing.T) {
	f := newRestoreFake("")
	r := restore(f, groupLost)
	if err := r.reserve(root(t), config(), 3); err != nil {
		t.Fatal(err)
	}
	u := r.guard
	u.env, u.Book.App.State, u.Book.App.ID = named("p"), "owned", "SIM2"
	for _, args := range [][]string{r.approveArgs(u), r.restartArgs(u), r.stopArgs(u)} {
		if r.permitted(u, emptyDir, args) {
			t.Errorf("permitted without an approval: %q", args)
		}
	}
	u.approval = "SIM2/p/A"
	other := append([]string{"apps", "env", "set", "BACKUP_PASSPHRASE", "x", "--id", "SIM2", "--container", database}, r.tail()...)
	if !r.permitted(u, emptyDir, r.approveArgs(u)) || r.permitted(r.source, emptyDir, r.approveArgs(u)) || r.permitted(u, emptyDir, other) {
		t.Error("wrong commands")
	}
	// Two apps with one backup name never work at the same time.
	third := r.units[2]
	third.env, third.Book.App.State, r.source.stopped = named("p"), "creating", true
	if r.permitted(third, appDir, r.deployArgs()) {
		t.Error("a second app can start in the same place")
	}
	u.stopped = true
	if !r.permitted(third, appDir, r.deployArgs()) {
		t.Error("the third app cannot start")
	}
	for _, s := range []string{firstScript, jobScript, ticksScript, momentScript, backupScript, filesScript(filesOne),
		facts.Script, facts.InstallScript, facts.WriteScript("0123abcd", 1, 1500)} {
		if n := len(framed(s)); n > 2400 || strings.Contains(s, "\n") {
			t.Errorf("%d bytes: %.60s", n, s)
		}
	}
	// A line of a customer cannot be an approval, and a second one is an error.
	line := "[magic] - The setting is " + approvalName + "=SIM2/p/" + strings.Repeat("A", 26)
	for text, want := range map[string]string{line: "SIM2/p/" + strings.Repeat("A", 26), strings.ToLower(line): "", line + "B": ""} {
		answer, _ := json.Marshal(object{"items": []object{{"message": text}}})
		if got, err := applog.Approval(answer, "SIM2", "p"); got != want || err != nil {
			t.Errorf("%q %v", got, err)
		}
	}
	answer, _ := json.Marshal(object{"items": []object{{"a": line}, {"a": strings.Replace(line, "AAA", "BBB", 1)}}})
	if _, err := applog.Approval(answer, "SIM2", "p"); err == nil {
		t.Error("two approvals")
	}
}
