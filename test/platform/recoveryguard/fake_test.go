package recoveryguard

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
)

const (
	hunter  = standin.Hunter
	fakeKey = standin.Key
)

type object = standin.Object

// fakeApp is what runs in an app of the account.
type fakeApp struct {
	*standin.App
	closed           bool
	entries, tickets int
}

func (a *fakeApp) db() standin.Container { return a.Containers[database] }

// fake is the common account with the answers of the containers and the faults of this tool.
type fake struct {
	*standin.Account
	inApp map[string]*fakeApp // By the ID of the app.
	// old and new are the numbers of files in the two places in S3.
	old, new int
	// The test with the real image replaces these.
	exec             func(a *fakeApp, script string) (string, int)
	started, stopped func(a *fakeApp)
	// logs has the complete log of an app. Without it, a request gets no log.
	logs func(a *fakeApp) string
}

func newFake() *fake {
	f := &fake{Account: standin.New(), inApp: map[string]*fakeApp{}}
	f.Deployed, f.Ended, f.Console, f.Logs = f.deployed, f.ended, f.console, f.log
	return f
}

// plant breaks one thing. A table of this tool has a shorter name for one common fault.
func (f *fake) plant(fault string) {
	if f.Fault = fault; fault == "attached" {
		f.Fault = "volume stays attached"
	}
}

func (f *fake) deployed(_ string, app, before *standin.App) {
	if before == nil {
		a := &fakeApp{App: app}
		f.inApp[app.ID] = a
		if f.Fault == "same volume" {
			a.Volumes[0].ID = "volume-1"
		}
		if a.db().Command == nil {
			f.old = 9
		} else if f.Fault == "not empty" {
			a.entries = 1
		}
	}
	if f.started != nil {
		f.started(f.inApp[app.ID])
	}
}

func (f *fake) ended(app *standin.App) {
	if f.stopped != nil {
		f.stopped(f.inApp[app.ID])
	}
}

func (f *fake) console(app *standin.App, _, script string) (string, int) {
	if f.exec != nil {
		return f.exec(f.inApp[app.ID], script)
	}
	return f.inside(f.inApp[app.ID], script)
}

func (f *fake) log(app *standin.App, path string) (string, int) {
	if f.logs == nil {
		return hunter, 1
	}
	_, word, _ := strings.Cut(path, "search=")
	word, _, _ = strings.Cut(word, "&")
	word, _ = url.PathUnescape(word)
	found := []object{}
	for line := range strings.Lines(f.logs(f.inApp[app.ID])) {
		if strings.Contains(line, word) {
			found = append(found, object{"message": line, "secret": hunter})
		}
	}
	return standin.Text(object{"items": found[:min(len(found), applog.Limit)]})
}

// inside knows only the scripts of this package. The form of the outputs is the one of
// the real image: see TestRealImage.
func (f *fake) inside(a *fakeApp, script string) (string, int) {
	is := func(s string) bool { return strings.Contains(script, s) }
	pick := func(fault, bad, good string) string {
		if f.Fault == fault {
			return bad
		}
		return good
	}
	out := ""
	switch {
	case is(statusScript):
		out = pick("no backup", "", "Last backup   20261225-100000F, from 2026-12-25T10:00:00Z\n") + "Changes       0 files wait for S3\nGaps          none\n"
	case is(heldScript):
		out = pick("not idle", "held=no\n", "held=yes\n")
	case is("hosts=closed"):
		a.closed, out = true, "hosts=closed\n"
	case is("hosts=normal"):
		a.closed, out = false, "hosts=normal\n"
	case is("repo-ls"):
		if f.Fault == "noisy S3" {
			f.old++
		}
		db, ticket := "no", "no"
		if a.entries > 1 {
			db = "yes"
		}
		if a.tickets > 0 {
			ticket = "yes"
		}
		out = fmt.Sprintf("volume=attached\nentries=%d\ndatabase=%s\nticket=%s\nfiles=%d\nsum=s%d.%d\nold_files=%d\nold_sum=s%d\nbackups=1\n",
			a.entries, db, ticket, f.old+f.new, f.old, f.new, f.old, f.old)
	case is("magic-postgres postgres"):
		create := func() string {
			a.entries, f.new = 900, 4
			return "code=0\nended=asked\nopened=yes\nrefused=none\nmessages=MP201.MP202.MP215\npostgres=0\n"
		}
		refuse := func(code string) string {
			return "code=1\nended=itself\nopened=" + pick("port", "yes", "no") + "\nrefused=" + code + "\nmessages=" + code + "\npostgres=" + pick("left process", "1", "0") + "\n"
		}
		switch {
		case is("BACKUP_NAME="):
			if out = create(); f.Fault == "blind" {
				f.new = 0
			}
			if f.Fault == "old place" {
				f.old++
			}
		case a.closed:
			out = "code=0\nended=asked\nopened=no\nrefused=none\nmessages=MP215.MP305\npostgres=0\n"
			if f.Fault == "creates in an outage" {
				out = strings.Replace(create(), "opened=yes", "opened=no", 1)
			}
		case is("S3_SECRET_KEY=not-the-key"):
			out = refuse(pick("wrong reason", "MP401", "MP304"))
		default:
			a.tickets = 1
			switch out = refuse("MP401"); f.Fault {
			case "creates":
				create()
			case "writes to S3":
				f.new = 1
			case "changes the backup":
				f.old++
			case "other refusal":
				out = refuse("MP307")
			}
		}
	default:
		return fmt.Sprintf("%s\n%s\n@guard exit=1\n", begin, hunter), 1
	}
	return fmt.Sprintf("login text\n%s\n%s@guard exit=0\n", begin, out), 0
}
