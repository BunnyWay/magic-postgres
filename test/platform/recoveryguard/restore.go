package recoveryguard

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	recovery "github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/facts"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/files"
)

// Restore proves that the image itself restores a lost volume after an approval. The
// platform starts each app, and the run does the steps of docs/restore.md. NATIVE.md is
// the guide.
type Restore struct {
	*Driver
	Group string
	// Files is how many change files the source of the group "interrupted" writes. The
	// restore repeats them, so it still works when the stop arrives.
	Files int
	// Repo is the folder of the repository, for the group "deletion".
	Repo string
	// Test runs one test of the package retention on this computer. Nil is the real one.
	Test func(ctx context.Context, run string, env ...string) (string, error)

	// place is the generated name of the backups of the source, and label is its last
	// backup. moment is between the second and the third part of the rows.
	place, label, moment, system string
	// zoneFiles are the files of the source after its stop.
	zoneFiles map[string]files.Entry
	times     map[string]string
	encrypted bool
	warnings  backupWarnings
	// app is a copy for the looks of the group "load", because a restart can change the pod during a look.
	app atomic.Pointer[base.Resource]
}

// The groups can run at the same time, each one in its own root folder.
const (
	groupLost        = "lost"
	groupCopy        = "copy"
	groupInterrupted = "interrupted"
	groupLoad        = "load"
	groupDeletion    = "deletion"
	groupUnclear     = "unclear"
)

// Groups has all groups with the number of their apps.
var Groups = map[string]int{groupLost: 3, groupCopy: 3, groupInterrupted: 2, groupLoad: 2, groupDeletion: 1, groupUnclear: 1}

// GroupNames has the groups in a fixed order.
var GroupNames = []string{groupLost, groupCopy, groupInterrupted, groupLoad, groupDeletion, groupUnclear}

func groupDirs(root string) (dirs []string) {
	for _, name := range GroupNames {
		if info, err := os.Lstat(filepath.Join(root, name)); err == nil && info.IsDir() {
			dirs = append(dirs, filepath.Join(root, name))
		}
	}
	return dirs
}

const (
	// RestoreResultFile is the result of one group, in the folder of its source.
	RestoreResultFile = base.EvidenceDir + "/restore.json"
	// DefaultFiles is for the platform. 68 files needed 9 seconds there, and the stop
	// signal comes up to 23 seconds after the command.
	DefaultFiles = 900

	approvalName = applog.ApprovalName
	momentName   = "RESTORE_TO"

	codePlain    = "MP324"
	codeRestored = "MP407"
	codeHeld     = "MP411"
	codeStopped  = "MP412"
	codeNeeded   = "MP420"
	codeWrong    = "MP417"
	codeOld      = "MP409"

	rowsEach = 500
	filesOne = 100
	objects  = "magic-postgres/"
	// listFile is a file of the backup tool. It begins with cipherMark if it is encrypted.
	listFile   = "/repo/backup/main/backup.info"
	cipherMark = "Salted__"

	query = "psql -XAtqw -P pager=off -v ON_ERROR_STOP=1 -U postgres -d postgres"
	// firstScript gets no answer from the server of a creation or of a restore.
	firstScript = query + ` -c "select 'ready=' || 42 where current_setting('data_directory') = '$PGDATA' and not pg_is_in_recovery()"`
	jobScript   = query + ` -c "create extension pg_cron" -c "create table guard_ticks (at timestamptz not null default clock_timestamp())"` +
		` -c "select 'job=' || cron.schedule('guard', '1 seconds', 'insert into guard_ticks default values')"`
	ticksScript = query + ` -c "select 'jobs=' || count(*) from cron.job where active" -c "select 'launch=' || current_setting('cron.launch_active_jobs')"` +
		` -c "select 'before=' || count(*) from guard_ticks" -c "select 'slept=' || 6 from pg_sleep(6)" -c "select 'after=' || count(*) from guard_ticks"`
	momentScript = `sleep 2; ` + query + ` -c "select 'moment=' || to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS\"Z\"')"; sleep 2`
	backupScript = "magic-postgres backup now"
)

// filesScript ends some change files, and waits until S3 has all of them. Never more
// than 32 wait, because the volume is small.
func filesScript(n int) string {
	return query + fmt.Sprintf(` -c "do 'declare n int; begin for i in 1..%d loop perform pg_logical_emit_message(false, ''guard'', ''x''); perform pg_switch_wal();`+
		` loop select count(*) into n from pg_ls_archive_statusdir() where name like ''%%.ready''; exit when n < 32; perform pg_sleep(0.1); end loop; end loop;`+
		` loop select count(*) into n from pg_ls_archive_statusdir() where name like ''%%.ready''; exit when n = 0; perform pg_sleep(0.1); end loop; end'"`+
		` -c "select 'files=' || %[1]d"`, n)
}

// restoreSearches are more words that the restore cases can look for. "setting" is
// for a search that does not know a word with a "_".
var restoreSearches = []string{codePlain, "sent", codeWrong, codeUnclear, codeRestored, codeHeld, codeStopped, codeOld, wordOpen, wordOlder,
	codeDeleted, codeKept, codeDamaged, wordReason, approvalName, "setting", wordStarts, wordAsked, wordEnded, wordCut}

// The reasons of the image for MP409, and one word of each for the search.
const (
	wordOpen   = "different"
	reasonOpen = "[magic] - an earlier restore did not end: a restore to a different volume"

	wordOlder   = "older"
	reasonOlder = "[magic] - this volume is older than the last restore"
)

var (
	requested    = regexp.MustCompile(`(?m)^Your request +done at \S+: ([0-9]{8}-[0-9]{6}F(?:_[0-9]{8}-[0-9]{6}[DI])?)$`)
	fullBackup   = regexp.MustCompile(`(?m)^Last backup +([0-9]{8}-[0-9]{6}F)`)
	approvalLine = regexp.MustCompile(`(?m)^Approval +(used at this start|in the settings, but without an effect)`)
	instant      = regexp.MustCompile(`^20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z\z`)
)

// RestoreNotProven is in each plan and each result.
var RestoreNotProven = []string{
	"The state of the old volume after its refusal. Its app ends again and again, so only the log and S3 show it.",
	"A sudden loss of the source. It stops cleanly, so all its changes are in S3.",
	"A new volume in the same app. Each empty volume is in a new app, so the used approval is also from a different app. Only a local test has the same app: TestApproval in test/image.",
	"Fencing. The run itself makes sure that only one volume restores.",
	"The exact time to the first query. The number is an upper limit, because the run looks only each poll_seconds.",
	"Large data. The database has some MB, and about 150 MB in the group load.",
	"The steps in the dashboard. The run uses the CLI.",
}

type backupWarnings struct {
	Source  string `json:"source_warning,omitempty"`
	Missing string `json:"missing_secret,omitempty"`
	Restore string `json:"restore_warning,omitempty"`
}

// RestoreSummary is the result of one group. It has no secret and no line of a log.
type RestoreSummary struct {
	Result string `json:"result"`
	Class  string `json:"class"`
	Group  string `json:"group"`
	Image  string `json:"image"`
	// Encrypted is what a file of the backups shows, and not the setting.
	Encrypted bool `json:"encrypted"`
	backupWarnings
	// Times has the seconds from the deploy, and from the approval, to the first query.
	Times     map[string]string      `json:"times"`
	Takeover  string                 `json:"automatic_takeover"`
	Fencing   string                 `json:"fencing"`
	Passed    []base.Step            `json:"passed_steps"`
	NotProven []string               `json:"not_proven"`
	Cleanup   string                 `json:"cleanup"`
	Problems  string                 `json:"problems,omitempty"`
	Apps      []*base.Ledger[Record] `json:"apps"`
	Ended     time.Time              `json:"ended_at"`
}

// Run does the cases of one group, and always the cleanup.
func (r *Restore) Run(ctx context.Context, root string, c Config) (s RestoreSummary, err error) {
	apps := Groups[r.Group]
	if apps == 0 || r.Files < 1 {
		return s, platform.Plain(fmt.Sprintf("the group must be one of %v, and it needs change files", GroupNames))
	}
	err = r.session(ctx, root, c, apps, RestoreResultFile, r.test, func(end outcome) any {
		s = RestoreSummary{Result: end.result, Class: r.Class, Group: r.Group, Image: c.Image, Encrypted: r.encrypted, backupWarnings: r.warnings, Times: r.times, Takeover: "not-tested",
			Fencing: "not-claimed", Passed: r.source.Passed, NotProven: notProven(r.Group), Cleanup: end.cleanup, Problems: end.problems, Ended: end.ended}
		for _, u := range r.units {
			s.Apps = append(s.Apps, u.Book)
		}
		return s
	})
	if err != nil {
		s.Result = "fail"
	}
	return s, err
}

// RunGroups runs some groups at the same time, each one in its folder below root. create
// returns a new driver, because each group has its own state. The allowance is for each
// group.
func RunGroups(ctx context.Context, root string, c Config, groups []string, create func(group string) *Restore) ([]RestoreSummary, error) {
	if err := c.Check(); err != nil {
		return nil, err
	}
	for _, group := range groups {
		if err := os.Mkdir(filepath.Join(root, group), 0o700); err != nil && !os.IsExist(err) {
			return nil, platform.Plain("the root folder is not usable")
		}
	}
	results, problems := make([]RestoreSummary, len(groups)), make([]error, len(groups))
	var all sync.WaitGroup
	for i, group := range groups {
		all.Go(func() {
			s, err := create(group).Run(ctx, filepath.Join(root, group), c)
			if results[i] = s; err != nil {
				problems[i] = fmt.Errorf("%s: %w", group, err)
			}
		})
	}
	all.Wait()
	return results, errors.Join(problems...)
}

type part struct {
	name string
	do   func() (map[string]string, error)
}

func seconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) }

func (r *Restore) test(ctx context.Context) error {
	r.times = map[string]string{"poll_seconds": seconds(r.Time.Poll)}
	if err := r.source.Version(ctx); err != nil {
		return err
	}
	switch r.Group {
	case groupDeletion:
		return r.deletion(ctx)
	case groupUnclear:
		return r.unclear(ctx)
	}
	r.plain = r.Group == groupInterrupted
	r.source.env = map[string]string{} // So the ID of the app is the backup name.
	if r.plain {
		// Only the source has the reference in bunny.jsonc. Neither app has the secret in .env.
		r.source.env["BACKUP_PASSPHRASE"] = secretNames[1]
	}
	parts := []part{
		{"Create one zone without a pull zone", func() (map[string]string, error) { return r.zone(ctx) }},
		{"Start the source without a backup name, and wait for its first backup", func() (map[string]string, error) { return r.fill(ctx) }},
		{"Write rows, indexes, extensions, and a job, and then make a backup", func() (map[string]string, error) { return r.beforeBackup(ctx) }},
		{"Write rows after the backup, before and after a moment", func() (map[string]string, error) { return r.afterBackup(ctx) }},
		{"Stop the source", func() (map[string]string, error) { return r.lose(ctx) }},
	}
	u, rows := r.guard, 3*rowsEach
	refuse := func(name string, u *unit, env func() map[string]string) part {
		return part{name + ": the empty volume refuses, and shows the approval", func() (map[string]string, error) {
			u.env = env()
			return r.offered(ctx, u)
		}}
	}
	lost := func() map[string]string { return named(r.place) }
	approve := func(name string, u *unit, rows int, jobs string) part {
		return part{name + ": exactly this approval restores the database", func() (map[string]string, error) {
			return r.approve(ctx, u, rows, jobs)
		}}
	}
	again := func(name string, u *unit) part {
		return part{name + ": a new full backup follows", func() (map[string]string, error) { return r.newBackup(ctx, u) }}
	}
	switch r.Group {
	case groupLost:
		third := r.units[2]
		parts = append(parts, refuse("Lost volume", u, lost), approve("Lost volume", u, rows, "on"), again("Lost volume", u),
			part{"Same approval: a restart is a normal start", func() (map[string]string, error) {
				return r.normalStart(ctx, u, rows, "on", r.restartArgs(u), "in the settings, but without an effect")
			}},
			part{"Lost volume: a start without the approval is a normal start", func() (map[string]string, error) {
				return r.normalStart(ctx, u, rows, "on", r.forgetArgs(u, approvalName), "")
			}},
			part{"Stop the restored app", func() (map[string]string, error) { return nil, r.stopUnit(ctx, u) }},
			part{"Same approval: a second empty volume refuses", func() (map[string]string, error) {
				third.env = map[string]string{"BACKUP_NAME": r.place, approvalName: u.approval}
				return r.refused(ctx, third, codeWrong, quietLooks, objects)
			}})
	case groupCopy:
		third := r.units[2]
		parts = append(parts, refuse("Copy", u, func() map[string]string {
			return map[string]string{"BACKUP_NAME": "db-" + base.RandomHex(6), "RESTORE_FROM": r.place}
		}), approve("Copy", u, rows, "off"), again("Copy", u),
			part{"Copy: the jobs stay off after a start without the approval", func() (map[string]string, error) {
				return r.normalStart(ctx, u, rows, "off", r.forgetArgs(u, approvalName), "")
			}},
			part{"Copy: the files of the original did not change", func() (map[string]string, error) { return r.untouched(ctx, objects+r.place+"/") }},
			refuse("Moment", third, func() map[string]string { return map[string]string{"BACKUP_NAME": r.place, momentName: r.moment} }),
			approve("Moment", third, 2*rowsEach, "on"), again("Moment", third),
			part{"Moment: a start without RESTORE_TO is a normal start", func() (map[string]string, error) {
				return r.normalStart(ctx, third, 2*rowsEach, "on", r.forgetArgs(third, momentName), "in the settings, but without an effect")
			}},
			part{"Moment: a start without the approval is a normal start", func() (map[string]string, error) {
				return r.normalStart(ctx, third, 2*rowsEach, "on", r.forgetArgs(third, approvalName), "")
			}})
	case groupInterrupted:
		parts = append(parts[:4:4], part{"Write many change files", func() (map[string]string, error) { return r.manyFiles(ctx) }}, parts[4],
			refuse("Interrupted restore", u, lost),
			part{"Interrupted restore: stop the container during the restore", func() (map[string]string, error) { return r.interrupt(ctx, u) }},
			part{"Old volume: it refuses while the restore is open", func() (map[string]string, error) {
				return r.oldVolume(ctx, wordOpen, reasonOpen)
			}},
			part{"Interrupted restore: the same approval continues on the same volume", func() (map[string]string, error) {
				if err := r.again(ctx, u); err != nil {
					return nil, err
				}
				facts, err := r.finish(ctx, u, rows, "on", 2)
				if err == nil {
					err = r.checkWarning(ctx, u)
				}
				return facts, err
			}}, again("Interrupted restore", u),
			part{"Stop the restored app", func() (map[string]string, error) { return nil, r.stopUnit(ctx, u) }},
			part{"Old volume: it refuses after the restore", func() (map[string]string, error) {
				return r.oldVolume(ctx, wordOlder, reasonOlder)
			}})
	case groupLoad:
		work, orders := r.newLoad(), ""
		compare := func(name string, u *unit) part {
			return part{name, func() (map[string]string, error) {
				facts, err := work.Compare(ctx, r.orders(u))
				if err == nil && u != r.source && facts["orders_in_database"] != orders {
					err = stop("ROWS ARE LOST: the source had " + orders + " orders, and the restored database has " + facts["orders_in_database"])
				}
				orders = facts["orders_in_database"]
				return facts, err
			}}
		}
		parts = append(parts[:4:4], part{"Load: write orders and bulk rows in two sessions", func() (map[string]string, error) { return work.Write(ctx) }},
			part{"Load: restart the source during the writes", func() (map[string]string, error) { return r.restartUnderLoad(ctx, work) }},
			part{"Load: write more orders after the restart", func() (map[string]string, error) { return work.More(ctx) }},
			compare("Load: compare all rows after the restart", r.source), parts[4],
			refuse("Load", u, lost), approve("Load", u, rows, "on"),
			compare("Load: compare all rows after the restore", u), again("Load", u))
	}
	for _, p := range parts {
		if err := r.source.Step(p.name, p.do); err != nil {
			return err
		}
	}
	return nil
}

// The source ------------------------------------------------------------------

func (r *Restore) sql(ctx context.Context, u *unit, label, script string, names ...string) (map[string]string, error) {
	return r.ask(ctx, u, r.Time.Call, label, script, names...)
}

func (r *Restore) rows(ctx context.Context, from, to int) error {
	_, err := r.sql(ctx, r.source, "write rows", facts.WriteScript(r.source.Book.Run, from, to), "written")
	return err
}

// facts reads the rows, the extensions, and the check of all indexes.
func (r *Restore) facts(ctx context.Context, u *unit, rows int) (map[string]string, error) {
	got, err := r.sql(ctx, u, "facts", facts.Script, facts.Names...)
	if err != nil {
		return nil, err
	}
	if err := facts.Check(got, r.source.Book.Run, rows); err != nil {
		return nil, base.Fatal{Err: err}
	}
	if u == r.source {
		r.system = got["system_id"]
	} else if got["system_id"] != r.system {
		return nil, stop("THIS IS NOT THE DATABASE OF THE SOURCE")
	}
	return map[string]string{"rows": got["rows"], "indexes": got["indexes"], "extensions": "5", "started": got["started"]}, nil
}

func (r *Restore) beforeBackup(ctx context.Context) (map[string]string, error) {
	r.place = r.source.Book.App.ID
	if err := r.rows(ctx, 1, rowsEach); err != nil {
		return nil, err
	}
	if _, err := r.sql(ctx, r.source, "extensions", facts.InstallScript, "installed"); err != nil {
		return nil, err
	}
	if _, err := r.sql(ctx, r.source, "job", jobScript, "job"); err != nil {
		return nil, err
	}
	if _, err := r.inside(ctx, r.source, r.Time.Call, "backup now", backupScript); err != nil {
		return nil, err
	}
	facts := map[string]string{"place": r.place}
	return facts, r.source.until(ctx, r.Time.Ready, "requested backup", func() error {
		out, err := r.inside(ctx, r.source, r.Time.Call, "status", statusScript)
		m, full := requested.FindStringSubmatch(out), fullBackup.FindStringSubmatch(out)
		if err == nil && (m == nil || full == nil) {
			err = platform.Plain("the status does not show the requested backup")
		}
		if err == nil {
			facts["backup"], r.label = m[1], full[1]
		}
		return err
	})
}

func (r *Restore) afterBackup(ctx context.Context) (map[string]string, error) {
	if err := r.rows(ctx, rowsEach+1, 2*rowsEach); err != nil {
		return nil, err
	}
	got, err := r.sql(ctx, r.source, "moment", momentScript, "moment")
	if err != nil {
		return nil, err
	}
	if r.moment = got["moment"]; !instant.MatchString(r.moment) {
		return nil, platform.Plain("the moment does not have the known form")
	}
	if err := r.rows(ctx, 2*rowsEach+1, 3*rowsEach); err != nil {
		return nil, err
	}
	if err := r.jobs(ctx, r.source, "on"); err != nil {
		return nil, err
	}
	if _, err := r.ask(ctx, r.source, caseLimit, "send the changes", filesScript(1), "files"); err != nil {
		return nil, err
	}
	facts, err := r.facts(ctx, r.source, 3*rowsEach)
	if err == nil {
		facts["moment"] = r.moment
	}
	return facts, err
}

func (r *Restore) manyFiles(ctx context.Context) (map[string]string, error) {
	for left := r.Files; left > 0; left -= filesOne {
		if _, err := r.ask(ctx, r.source, caseLimit, "change files", filesScript(min(left, filesOne)), "files"); err != nil {
			return nil, err
		}
	}
	return map[string]string{"files": strconv.Itoa(r.Files)}, nil
}

// Wait for the start message before accepting a log without MP324.
func (r *Restore) checkWarning(ctx context.Context, u *unit) error {
	return u.until(ctx, r.Time.Ready, "backup warning check", func() error {
		ready, err := r.search(ctx, u, codeReady)
		if err != nil {
			return err
		}
		if ready[codeReady] == 0 {
			return platform.Plain("the log has no MP201 yet")
		}
		answer, err := r.logs(ctx, u, codePlain)
		if err != nil {
			return err
		}
		codes, err := applog.Codes(answer, codePlain)
		if err != nil {
			return err
		}
		if !r.plain {
			if codes[codePlain] != 0 {
				return stop("MP324 with a real passphrase")
			}
			r.warnings.Source = "none"
			return nil
		}
		found := false
		if err := applog.Texts(answer, func(s string) { found = found || strings.Contains(s, "[magic] WARNING MP324:") }); err != nil {
			return err
		}
		if !found {
			return platform.Plain("the log has no warning MP324 yet")
		}
		if u != r.source {
			r.warnings.Restore = codePlain
			return nil
		}
		// The log can have the detail on a separate line.
		detail, err := r.logs(ctx, u, "sent")
		if err != nil {
			return err
		}
		named := false
		if err := applog.Texts(detail, func(s string) {
			named = named || strings.Contains(s, ".env did not have "+secretNames[1]+" when the CLI sent")
		}); err != nil {
			return err
		}
		if !named {
			return platform.Plain("MP324 does not name the missing secret")
		}
		r.warnings.Source, r.warnings.Missing = codePlain, secretNames[1]
		return nil
	})
}

// lose stops the source, and saves the state of the zone. Its volume is not used again.
func (r *Restore) lose(ctx context.Context) (map[string]string, error) {
	if r.Group == groupLost || r.Group == groupInterrupted {
		if err := r.checkWarning(ctx, r.source); err != nil {
			return nil, err
		}
	}
	if err := r.stopUnit(ctx, r.source); err != nil {
		return nil, err
	}
	var err error
	r.zoneFiles, err = r.stored(ctx, objects)
	if err == nil && len(under(r.zoneFiles, objects+r.place+"/")) == 0 {
		err = stop("the zone has no files below the generated name of the source")
	}
	if err != nil {
		return nil, err
	}
	begin := ""
	if err := r.source.until(ctx, r.Time.Ready, "file of the backups", func() error {
		ctx, cancel := context.WithTimeout(ctx, r.Time.Call)
		defer cancel()
		text, err := r.store.Read(ctx, objects+r.place+listFile)
		if err == nil && len(text) < len(cipherMark) {
			err = platform.Plain("S3: the file is too short")
		}
		if err == nil {
			begin = string(text[:len(cipherMark)])
		}
		return err
	}); err != nil {
		return nil, err
	}
	if r.encrypted = begin == cipherMark; r.encrypted == r.plain || r.plain && begin[0] != '[' {
		return nil, stop(fmt.Sprintf("the backups do not fit to the setting of the passphrase: encrypted=%t", r.encrypted))
	}
	return map[string]string{"files": strconv.Itoa(len(r.zoneFiles)), "encrypted": strconv.FormatBool(r.encrypted)}, nil
}

// jobs wants the job of the source in the list. It must run, or not run.
func (r *Restore) jobs(ctx context.Context, u *unit, want string) error {
	got, err := r.sql(ctx, u, "jobs", ticksScript, "jobs", "launch", "before", "slept", "after")
	if err != nil {
		return err
	}
	if runs := got["before"] != got["after"]; got["jobs"] != "1" || got["launch"] != want || runs != (want == "on") {
		return stop(fmt.Sprintf("the scheduled jobs are not %s: launch=%s jobs=%s before=%s after=%s", want, got["launch"], got["jobs"], got["before"], got["after"]))
	}
	return nil
}

// The restore -----------------------------------------------------------------

// refused starts an app on an empty volume. It must end with this code, and the files
// below the prefix must stay the same.
func (r *Restore) refused(ctx context.Context, u *unit, code string, looks int, prefix string) (map[string]string, error) {
	before, err := r.stored(ctx, prefix)
	if err != nil {
		return nil, err
	}
	facts, err := r.startRefused(ctx, u, code, looks)
	if err != nil {
		return nil, err
	}
	return facts, r.checkFiles(ctx, prefix, before, facts)
}

func (r *Restore) startRefused(ctx context.Context, u *unit, code string, looks int) (map[string]string, error) {
	facts, err := r.start(ctx, u)
	if err != nil {
		return nil, err
	}
	got, err := r.refusal(ctx, u, []string{code}, looks)
	if err != nil {
		return nil, err
	}
	maps.Copy(facts, got)
	return facts, nil
}

func (r *Restore) checkFiles(ctx context.Context, prefix string, before map[string]files.Entry, facts map[string]string) error {
	after, err := r.stored(ctx, prefix)
	if err != nil {
		return err
	}
	if !maps.Equal(before, after) {
		return stop("S3 CHANGED DURING THE REFUSAL")
	}
	facts["files_unchanged"] = strconv.Itoa(len(after))
	return nil
}

func (r *Restore) offered(ctx context.Context, u *unit) (map[string]string, error) {
	prefix := objects
	if u != r.guard { // The copy works at the same time, in its own place.
		prefix += r.place + "/"
	}
	facts, err := r.refused(ctx, u, codeNeeded, 2, prefix)
	if err != nil {
		return nil, err
	}
	err = u.until(ctx, r.Time.Ready, "approval in the log", func() error {
		for _, word := range []string{approvalName, "setting"} {
			answer, err := r.logs(ctx, u, word)
			if err != nil {
				return err
			}
			u.approval, err = applog.Approval(answer, u.Book.App.ID, u.env["BACKUP_NAME"])
			if errors.Is(err, applog.ErrOtherApproval) {
				return stop(err.Error())
			}
			if err != nil || u.approval != "" {
				return err
			}
		}
		return platform.Plain("the log has no line with the approval yet")
	})
	facts["approval"] = "for this app and this backup name"
	return facts, err
}

// approve sets the approval, and waits for the database.
func (r *Restore) approve(ctx context.Context, u *unit, rows int, jobs string) (map[string]string, error) {
	asked := time.Now()
	answer := r.changed(ctx, u, r.approveArgs(u))
	facts, err := r.finish(ctx, u, rows, jobs, 1)
	if err != nil {
		return nil, errors.Join(err, answer)
	}
	first, _ := time.Parse(time.RFC3339Nano, facts["first_query"])
	name := map[bool]string{true: "copy", false: "lost_volume"}[r.Group == groupCopy]
	if u != r.guard {
		name = "moment"
	}
	facts["approval_to_first_query_seconds"], facts["deploy_to_first_query_seconds"] = seconds(first.Sub(asked)), seconds(first.Sub(u.Book.App.Began))
	r.times[name+"_approval_to_first_query"], r.times[name+"_deploy_to_first_query"] = facts["approval_to_first_query_seconds"], facts["deploy_to_first_query_seconds"]
	return facts, nil
}

// changed sends a change one time. After an error, only the container decides.
func (r *Restore) changed(ctx context.Context, u *unit, args []string) error {
	err := u.send(ctx, args)
	if err != nil {
		r.Log("# No good answer. The container decides.")
	}
	return err
}

// approvalState reads what the status says about the approval. The platform can close a session
// before the end of the script, so it looks again. It then proves that the database did not start
// again since started: the end of the container closes a session too. A failed command is no reason
// for a new look.
func (r *Restore) approvalState(ctx context.Context, u *unit, started string) (string, error) {
	var out string
	closed := false
	if err := u.until(ctx, 3*r.Time.Call, "status with an end", func() error {
		text, ended, err := u.Inside(ctx, u.Book.App, database, marks, r.Time.Call, "status", statusScript)
		if ended && err != nil {
			return base.Fatal{Err: err}
		}
		out, closed = text, closed || err != nil
		return err
	}); err != nil {
		return "", err
	}
	if closed {
		now, err := r.sql(ctx, u, "facts after a closed session", facts.Script, facts.Names...)
		if err != nil {
			return "", err
		}
		if now["started"] != started {
			return "", stop("THE DATABASE STARTED AGAIN DURING THE STATUS")
		}
	}
	if m := approvalLine.FindStringSubmatch(out); m != nil {
		return m[1], nil
	}
	return "", nil
}

// finish waits for the first query, and proves the complete database. The status proves
// that the container has the approval. The log proves the number of the restores.
func (r *Restore) finish(ctx context.Context, u *unit, rows int, jobs string, begins int) (map[string]string, error) {
	if err := u.until(ctx, r.Time.Ready, "first query", func() error {
		if err := r.live(ctx, u); err != nil {
			return err
		}
		_, err := r.sql(ctx, u, "first query", firstScript, "ready")
		return err
	}); err != nil {
		return nil, err
	}
	first := time.Now().UTC()
	facts, err := r.facts(ctx, u, rows)
	if err != nil {
		return nil, err
	}
	facts["first_query"] = first.Format(time.RFC3339Nano)
	if err := r.jobs(ctx, u, jobs); err != nil {
		return nil, err
	}
	facts["jobs"] = jobs
	state, err := r.approvalState(ctx, u, facts["started"])
	if err != nil {
		return nil, err
	}
	if state != "used at this start" {
		return nil, stop("the status does not show that this start used the approval")
	}
	err = r.restores(ctx, u, begins, facts)
	if err == nil && jobs == "off" {
		err = u.until(ctx, r.Time.Ready, "message about the jobs of a copy", func() error {
			found, err := r.search(ctx, u, codeHeld)
			if err == nil && found[codeHeld] == 0 {
				err = platform.Plain("the log does not show " + codeHeld + " yet")
			}
			return err
		})
	}
	return facts, err
}

// restores wants exactly one complete restore in the log, and at least so many begins.
// A log can be late.
func (r *Restore) restores(ctx context.Context, u *unit, begins int, facts map[string]string) error {
	return u.until(ctx, r.Time.Ready, "end of one restore in the log", func() error {
		for _, code := range []string{codeRestores, codeRestored} {
			found, err := r.search(ctx, u, code)
			if err != nil {
				return err
			}
			facts[code] = strconv.Itoa(found[code])
			if code == codeRestored && found[code] > 1 {
				return stop("THE IMAGE RESTORED THE DATABASE TWO TIMES")
			}
			if want := map[string]int{codeRestores: begins, codeRestored: 1}[code]; found[code] < want {
				return platform.Plain(fmt.Sprintf("the log shows %s %d times, and not %d", code, found[code], want))
			}
		}
		return nil
	})
}

// newBackup waits for a full backup that the source did not make.
func (r *Restore) newBackup(ctx context.Context, u *unit) (map[string]string, error) {
	facts := map[string]string{}
	return facts, u.until(ctx, r.Time.Ready, "new full backup", func() error {
		out, err := r.inside(ctx, u, r.Time.Call, "status", statusScript)
		m := fullBackup.FindStringSubmatch(out)
		if err == nil && (m == nil || m[1] <= r.label || !calmFiles.MatchString(out) || !noGaps.MatchString(out)) {
			err = platform.Plain("the status shows no new full backup")
		}
		if err == nil {
			facts["backup"] = m[1]
		}
		return err
	})
}

// normalStart changes something, and waits for a new start of the same database. Nothing
// restores it again. state is what the status says about the approval.
func (r *Restore) normalStart(ctx context.Context, u *unit, rows int, jobs string, args []string, state string) (map[string]string, error) {
	before, err := r.facts(ctx, u, rows)
	if err != nil {
		return nil, err
	}
	was, err := r.search(ctx, u, codeRestores)
	if err != nil {
		return nil, err
	}
	sent := r.changed(ctx, u, args)
	var facts map[string]string
	if err := u.until(ctx, r.Time.Ready, "new start of the database", func() (err error) {
		if err = r.live(ctx, u); err != nil {
			return err
		}
		if facts, err = r.facts(ctx, u, rows); err != nil {
			return err
		}
		if facts["started"] == before["started"] {
			return platform.Plain("the database did not start again yet")
		}
		return nil
	}); err != nil {
		return nil, errors.Join(err, sent)
	}
	if err := r.jobs(ctx, u, jobs); err != nil {
		return nil, err
	}
	got, err := r.approvalState(ctx, u, facts["started"])
	if err != nil {
		return nil, err
	}
	if got != state {
		return nil, stop("the container does not have the new settings: the status says something different about the approval")
	}
	// The status is the proof. The log is a second look, and it can be late.
	now, err := r.search(ctx, u, codeRestores)
	if err != nil {
		return nil, err
	}
	if now[codeRestores] > was[codeRestores] {
		return nil, stop("A NORMAL START BEGAN A RESTORE")
	}
	facts["jobs"] = jobs
	return facts, nil
}

// untouched compares the files of the source with those directly after its stop. Both
// lists have the same prefix, because Bunny leaves out the marker of the prefix itself.
func (r *Restore) untouched(ctx context.Context, prefix string) (map[string]string, error) {
	all, err := r.stored(ctx, objects)
	if err != nil {
		return nil, err
	}
	before, now := under(r.zoneFiles, prefix), under(all, prefix)
	if names := different(before, now); len(names) > 0 {
		return nil, stop(fmt.Sprintf("THE FILES OF THE ORIGINAL CHANGED: %d, for example %s", len(names), strings.Join(names[:min(len(names), 5)], ", ")))
	}
	return map[string]string{"files_unchanged": strconv.Itoa(len(now))}, nil
}

// different returns the names of the files that are new, gone, or changed.
func different(before, now map[string]files.Entry) []string {
	names := map[string]bool{}
	for name := range before {
		names[name] = before[name] != now[name]
	}
	for name := range now {
		names[name] = before[name] != now[name]
	}
	maps.DeleteFunc(names, func(_ string, changed bool) bool { return !changed })
	return slices.Sorted(maps.Keys(names))
}

// approvalDigest follows the version 1 receipt format in internal/restore/approval.go.
func approvalDigest(bucket string, a recovery.Approval) string {
	data, _ := json.Marshal([]any{1, recovery.Recovery, bucket, a.Name, a.App, a.ID})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// interrupt stops the app only after S3 has the open restore. MP406 only announces the plan.
func (r *Restore) interrupt(ctx context.Context, u *unit) (map[string]string, error) {
	const ended = "the restore ended before the stop, so this case is not proven. Use more change files"
	a, err := recovery.ParseApproval(u.approval)
	if err != nil {
		return nil, err
	}
	place := recovery.Place{Bucket: r.source.Book.Zone.Name, Name: r.place}
	want := approvalDigest(place.Bucket, a)
	slow := u.Time.Poll
	defer func() { u.Time.Poll = slow }()
	u.Time.Poll = min(slow, time.Second) // Each second counts here.
	sent := r.changed(ctx, u, r.approveArgs(u))
	count := func(code string) (int, error) {
		found, err := r.search(ctx, u, code)
		return found[code], err
	}
	if err := u.until(ctx, r.Time.Ready, "receipt for the open restore", func() error {
		begins, err := count(codeRestores)
		if err != nil {
			return err
		}
		if begins == 0 {
			return platform.Plain("the log does not show " + codeRestores + " yet")
		}
		ctx, cancel := context.WithTimeout(ctx, r.Time.Call)
		defer cancel()
		data, err := r.store.Read(ctx, strings.TrimPrefix(place.Receipt(), "/"))
		if err != nil {
			return err
		}
		var receipt recovery.Receipt
		if json.Unmarshal(data, &receipt) != nil || receipt.Version != 1 || receipt.Place != place.String() {
			return stop("S3 has an invalid restore receipt or the receipt of another place")
		}
		if receipt.Done != nil {
			return stop(ended)
		}
		if o := receipt.Open; o == nil || o.Failed || o.ID == "" || o.Kind != recovery.Recovery ||
			o.Source != place.String() || o.Approval != want || o.Request != want {
			return stop("the receipt does not show an open restore for this approval")
		}
		return nil
	}); err != nil {
		return nil, errors.Join(err, sent)
	}
	if err := r.stopUnit(ctx, u); err != nil {
		return nil, err
	}
	facts := map[string]string{}
	return facts, u.until(ctx, r.Time.Ready, "log after the stop", func() error {
		done, err := count(codeRestored)
		if err != nil {
			return err
		}
		if done > 0 {
			return stop(ended)
		}
		stopped, err := count(codeStopped)
		facts[codeStopped] = strconv.Itoa(stopped) // Only a fact: the last lines of a container can be lost.
		return err
	})
}

// oldVolume starts the source again with its own volume, which is older now. The image must
// refuse for this reason, open no database, and leave S3 as it is.
func (r *Restore) oldVolume(ctx context.Context, word, reason string) (map[string]string, error) {
	u := r.source
	before, err := r.stored(ctx, objects)
	if err != nil {
		return nil, err
	}
	if err := r.again(ctx, u); err != nil {
		return nil, err
	}
	facts, err := r.refusal(ctx, u, []string{codeOld}, quietLooks)
	if err != nil {
		return nil, err
	}
	if err := u.until(ctx, r.Time.Ready, "reason of the refusal", func() error {
		answer, err := r.logs(ctx, u, word)
		if err != nil {
			return err
		}
		found := false
		err = applog.Texts(answer, func(s string) { found = found || strings.Contains(s, reason) })
		if err == nil && !found {
			err = platform.Plain("the log does not show the correct reason")
		}
		return err
	}); err != nil {
		return nil, err
	}
	facts["reason"] = strings.TrimPrefix(reason, "[magic] - ")
	if err := r.stopUnit(ctx, u); err != nil {
		return nil, err
	}
	after, err := r.stored(ctx, objects)
	if err == nil && !maps.Equal(before, after) {
		err = stop("S3 CHANGED DURING THE REFUSAL")
	}
	facts["files_unchanged"] = strconv.Itoa(len(after))
	return facts, err
}

func under(all map[string]files.Entry, prefix string) map[string]files.Entry {
	list := maps.Clone(all)
	maps.DeleteFunc(list, func(key string, _ files.Entry) bool { return !strings.HasPrefix(key, prefix) })
	return list
}

// stored lists the zone, and looks again after an error.
func (r *Restore) stored(ctx context.Context, prefix string) (found map[string]files.Entry, err error) {
	err = r.source.until(ctx, r.Time.Ready, "list of the zone", func() (err error) {
		ctx, cancel := context.WithTimeout(ctx, r.Time.Call)
		defer cancel()
		found, err = r.store.Entries(ctx, prefix)
		return err
	})
	return found, err
}

// RestorePlan returns the dry run as text. It starts nothing, and writes nothing.
func RestorePlan(c Config, groups []string) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	zone, err := c.Region.New()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Dry run. Nothing starts, and nothing is saved. RUN1 to RUN3 are random texts, and different in each group.\n")
	for _, group := range groups {
		d := dry(c, Groups[group])
		for i, u := range d.units {
			u.Book.App.ID = fmt.Sprintf("ID%d", i+1)
		}
		fmt.Fprintf(&b, "\nGroup %s, in the folder %[1]s of the root folder:\n- zone %s in %s\n", group, d.source.Book.Zone.Name, zone)
		if group == groupDeletion {
			fmt.Fprintf(&b, "- app  %s: the backup name of the invented backups, no passphrase, and a program that waits for the database\n", d.source.Book.App.Name)
			continue
		}
		if group == groupUnclear {
			place := placeName(d.source.Book.Run)
			fmt.Fprintf(&b, "- file %s, before the app exists\n- app  %s: %v, no passphrase, and the image must refuse with %s\n",
				unclearFile(place), d.source.Book.App.Name, named(place), codeUnclear)
			continue
		}
		for i, u := range d.units {
			u.env = []map[string]string{{}, named("ID1"), map[string]string{"BACKUP_NAME": "ID1", approvalName: "ID2/ID1/APPROVAL"}}[i]
			if group == groupCopy {
				u.env = []map[string]string{{}, {"BACKUP_NAME": "db-RANDOM", "RESTORE_FROM": "ID1"}, {"BACKUP_NAME": "ID1", momentName: "MOMENT"}}[i]
			}
			fmt.Fprintf(&b, "- app  %s: %v\n", u.Book.App.Name, u.env)
		}
		u := d.units[1]
		u.approval = "ID2/" + u.env["BACKUP_NAME"] + "/APPROVAL"
		for _, args := range [][]string{d.approveArgs(u), d.restartArgs(u), d.forgetArgs(u, approvalName)} {
			fmt.Fprintf(&b, "  bunny %s\n", strings.Join(args, " "))
		}
	}
	if slices.Contains(groups, groupInterrupted) {
		fmt.Fprintf(&b, "\nIn %s, the source lacks the secret in .env. The restore omits BACKUP_PASSPHRASE. It also starts the source again two times, and the image must refuse.\n", groupInterrupted)
	}
	text, err := c.settings("NAME", zone.S3Host(), "ZONE", map[string]string{"BACKUP_NAME": "ID1"}, nil)
	var missing []string
	for _, group := range groups {
		for _, line := range notProven(group) {
			if !slices.Contains(missing, line) {
				missing = append(missing, line)
			}
		}
	}
	fmt.Fprintf(&b, "\nLimits: %d minutes for each group, then the cleanup. %.2f USD for each of %d groups.\n\nbunny.jsonc of an app with a lost volume. The source has no BACKUP_NAME:\n%s\n\nNot proven by a pass:\n- %s\n",
		c.Minutes, c.Allowance, len(groups), text, strings.Join(missing, "\n- "))
	return b.String(), err
}
