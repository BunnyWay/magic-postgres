package recoveryguard

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/test/platform/update"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// disk is the volume of one app, with its log.
type disk struct {
	log, approval, state, label, place string
	open, held, begun                  bool
	rows, starts, ticks                int
}

// restoreFake restores in memory. The real image proves the same steps: see
// TestRealRestore.
type restoreFake struct {
	*fake
	broken string
	// interrupted is true if a restore needs a second start.
	interrupted bool
	disks       map[string]*disk
	// files and rows are what S3 has for each place.
	files map[string]map[string]string
	rows  map[string]int
	last  int
	// source is the name of the first app.
	source string
}

func newRestoreFake(broken string) *restoreFake {
	f := &restoreFake{fake: newFake(), broken: broken, disks: map[string]*disk{}, files: map[string]map[string]string{}, rows: map[string]int{}}
	f.started, f.stopped = f.start, func(*fakeApp) {}
	f.logs = func(a *fakeApp) string { return f.disks[a.id].log }
	f.exec = f.script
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
	d, env := f.disks[a.id], a.db.Env
	if f.source == "" {
		f.source = a.name
	}
	if d == nil {
		d = &disk{}
		f.disks[a.id] = d
	}
	say := func(m message.Message, details ...string) { d.log += m.Text(details...) + "\n" }
	if d.place = env["BACKUP_NAME"]; d.place == "" {
		d.place = a.id
	}
	from := d.place
	if env["RESTORE_FROM"] != "" {
		from = env["RESTORE_FROM"]
	}
	approval := env[approvalName]
	valid := approval != "" && (approval == d.approval || f.broken == "used approval works")
	d.starts++
	if d.state = ""; approval != "" {
		d.state = "in the settings, but without an effect. Remove RESTORE_APPROVAL."
	}
	switch {
	case d.open:
		if f.broken == "restores again" {
			say(message.Restoring)
		}
	case valid && f.broken == "setting is lost":
		say(message.ApprovalNeeded)
		return
	case valid:
		say(message.Restoring)
		if !d.begun && f.interrupted {
			d.begun = true
			return
		}
		say(message.Restored)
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
		if d.approval = a.id + "/" + d.place + "/" + strings.Repeat("A", 26); f.broken == "approval of another app" {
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
	say(message.Ready)
}

func (f *restoreFake) script(a *fakeApp, script string) (string, int) {
	d := f.disks[a.id]
	is := func(s string) bool { return strings.Contains(script, s) }
	out := ""
	switch {
	case !d.open:
		return hunter, 1
	case is(statusScript):
		if d.state != "" {
			out = "Approval      " + d.state + "\n"
		}
		out += "Last backup   " + d.label + ", from 2026-12-25T10:00:00Z\nYour request  done at 2026-12-25T10:00:00Z: " + d.label +
			"\nChanges       0 files wait for S3\nGaps          none\n"
	case is(update.FactsScript):
		system := "7"
		if f.broken == "other database" && d.held {
			system = "8"
		}
		// The driver knows the sum of its rows.
		out = fmt.Sprintf("build=b\nversion=180001\nsystem_id=%s\ncatalog=1\nstarted=%d\nrows=%d\nsum=%s\nindexes=9\nask_vector=500\nask_postgis=499-500-501\nask_trgm=%s\nask_hstore=500\n",
			system, d.starts, d.rows, update.Sum(strings.Split(f.source, "-")[2], d.rows), "99-990-991-992-993-994-995-996-997-998-999")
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
	case is(update.ExtensionScript):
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

// zone answers the list of S3, one file on each page.
func (f *restoreFake) zone(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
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
	d.S3 = &http.Client{Transport: roundTrip(f.zone)}
	f.interrupted = group == groupInterrupted && f.broken != "too fast"
	return &Restore{Driver: d, Group: group, Files: 250}
}

func TestRestore(t *testing.T) {
	fakes, runs := map[string]*restoreFake{}, map[string]*Restore{}
	for _, group := range GroupNames {
		fakes[group] = newRestoreFake("")
		runs[group] = restore(fakes[group], group)
	}
	dir := root(t)
	results, err := RunGroups(t.Context(), dir, config(), GroupNames, func(group string) *Restore { return runs[group] })
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range results {
		d := runs[s.Group].Driver
		clean(t, fakes[s.Group].fake, d)
		if s.Group != GroupNames[i] || s.Result != "pass" || len(s.Apps) != Groups[s.Group] || s.Fencing != "not-claimed" || s.Cleanup != "complete" {
			t.Errorf("%+v", s)
		}
		// Each other group counts one time.
		if got := *d.config.Outside; got != 344 {
			t.Errorf("%s: outside is %.2f", s.Group, got)
		}
		if _, err := os.Stat(filepath.Join(d.source.dir, RestoreResultFile)); err != nil {
			t.Error(err)
		}
		if s.Group != groupInterrupted && s.Times[map[string]string{groupLost: "lost_volume", groupCopy: "moment"}[s.Group]+"_deploy_to_first_query"] == "" {
			t.Errorf("%s: %v", s.Group, s.Times)
		}
	}
	// The closed runs count for a later run in the same root folder.
	c, usd := config(), 493.0
	c.Outside = &usd
	if err := driver(newFake()).reserve(dir, c, 2); err == nil || !strings.Contains(err.Error(), "501.00 USD") {
		t.Errorf("above the limit: %v", err)
	}
}

// TestRestoreFaults breaks one fact at a time. Each one must fail the run, and leave
// nothing.
func TestRestoreFaults(t *testing.T) {
	for broken, x := range map[string][2]string{
		"approval of another app": {groupLost, "a different app"},
		"refusal writes":          {groupLost, "S3 CHANGED"},
		"setting is lost":         {groupLost, "no first query"},
		"lost row":                {groupLost, "ROWS ARE LOST"},
		"status is silent":        {groupLost, "used the approval"},
		"no new backup":           {groupLost, "no new full backup"},
		"restores again":          {groupLost, "BEGAN A RESTORE"},
		"used approval works":     {groupLost, "OPENED A DATABASE"},
		"other database":          {groupCopy, "NOT THE DATABASE"},
		"jobs of a copy":          {groupCopy, "jobs are not off"},
		"original changes":        {groupCopy, "ORIGINAL CHANGED"},
		"later rows":              {groupCopy, "ROWS ARE LOST"},
		"too fast":                {groupInterrupted, "ended before the stop"},
	} {
		t.Run(broken, func(t *testing.T) {
			t.Parallel()
			f := newRestoreFake(broken)
			r := restore(f, x[0])
			s, err := r.Run(t.Context(), root(t), config())
			if err == nil || s.Result != "fail" || !strings.Contains(err.Error(), x[1]) || strings.Contains(err.Error(), hunter) {
				t.Fatalf("%s %v", s.Result, err)
			}
			clean(t, f.fake, r.Driver)
		})
	}
}

// TestRestoreKilled leaves the folders of a run at each change, like SIGKILL. One command
// removes everything.
func TestRestoreKilled(t *testing.T) {
	for _, group := range []string{groupLost, groupInterrupted} {
		for at := 1; ; at++ {
			f := newRestoreFake("")
			r := restore(f, group)
			dir, n := root(t), 0
			own, saved := filepath.Join(dir, group), filepath.Join(t.TempDir(), "saved")
			f.hook = func(call string) {
				if strings.HasPrefix(call, "storage zones create") || strings.HasPrefix(call, "apps ") && !slices.Contains([]string{"list", "show", "volumes", "endpoints", "exec"}, strings.Fields(call)[1]) {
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
			f.hook = nil
			for _, u := range r.units {
				u.dir = filepath.Join(saved, group, u.book.Run)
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
	for at := 5; at < 200; at += 13 {
		f := newRestoreFake("")
		r := restore(f, groupCopy)
		ctx, cancel := context.WithCancel(t.Context())
		n := 0
		f.hook = func(string) {
			if n++; n == at {
				cancel()
			}
		}
		if s, err := r.Run(ctx, root(t), config()); s.Cleanup != "complete" {
			t.Errorf("%d: %v", at, err)
		}
		cancel()
		clean(t, f.fake, r.Driver)
	}
}

func TestRestoreCommands(t *testing.T) {
	f := newRestoreFake("")
	r := restore(f, groupLost)
	if err := r.reserve(root(t), config(), 3); err != nil {
		t.Fatal(err)
	}
	u := r.guard
	u.env, u.book.App.State, u.book.App.ID = named("p"), "owned", "SIM2"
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
	third.env, third.book.App.State, r.source.stopped = named("p"), "creating", true
	if r.permitted(third, appDir, r.deployArgs()) {
		t.Error("a second app can start in the same place")
	}
	u.stopped = true
	if !r.permitted(third, appDir, r.deployArgs()) {
		t.Error("the third app cannot start")
	}
	for _, s := range []string{firstScript, jobScript, ticksScript, momentScript, backupScript, filesScript(filesOne),
		update.FactsScript, update.ExtensionScript, update.WriteScript("0123abcd", 1, 1500)} {
		if n := len(framed(s)); n > 2400 || strings.Contains(s, "\n") {
			t.Errorf("%d bytes: %.60s", n, s)
		}
	}
	// A line of a customer cannot be an approval, and a second one is an error.
	line := "[magic] - The setting is " + approvalName + "=SIM2/p/" + strings.Repeat("A", 26)
	for text, want := range map[string]string{line: "SIM2/p/" + strings.Repeat("A", 26), strings.ToLower(line): "", line + "B": ""} {
		answer, _ := json.Marshal(object{"items": []object{{"message": text}}})
		if got, err := approvalFrom(answer, "SIM2", "p"); got != want || err != nil {
			t.Errorf("%q %v", got, err)
		}
	}
	answer, _ := json.Marshal(object{"items": []object{{"a": line}, {"a": strings.Replace(line, "AAA", "BBB", 1)}}})
	if _, err := approvalFrom(answer, "SIM2", "p"); err == nil {
		t.Error("two approvals")
	}
}
