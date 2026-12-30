package reliability

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/files"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/gotest"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/history"
)

// The cases of the deletion. The package retention makes backups from past days on this computer,
// with their database. The zone and the volume get them, and then the image does its deletion on
// the platform, with the correct clock.

const (
	codeDeleted = "MP317"
	codeKept    = "MP318"
	codeWrong   = "MP319"

	// keptFileGone is the mark in the log after the loss of the file in LostFile.
	keptFileGone = "KeptFileIsGone"
	historyDir   = privateDir + "/history"
	// dockerFile tells that a run can have containers on this computer. The tool recoveryguard reads it too.
	dockerFile = "docker"
)

// deletion is what a case expects of the image.
type deletion struct {
	history string // The test of the package retention that makes the backups.
	code    string // The only one of the three codes that the log has.
	// event arrives with this reason. Without an event, the image deletes all old backups.
	event, reason string
}

var deletions = map[Case]deletion{
	AfterRestore:      {history: "TestRestoredHistory", code: codeDeleted},
	AfterInterruption: {"TestInterruptedHistory", codeKept, "backups_kept", "the backup tool wants to delete something different"},
	LostFile:          {"TestHistory", codeWrong, "deletion_wrong", "change files are missing in S3"},
}

// deletes tells if the run has backups from past days.
func (c Config) deletes() bool { return deletions[c.Case].code != "" }

// deletionCommand starts the normal program of the image as soon as the database is on the volume.
// With a file, a script stands before the backup tool. At the first deletion, it deletes the file, and
// then starts the tool. The dry run before the deletion does not count. The image reads the output of
// the script, so a second process writes the mark to the log.
func deletionCommand(file string) []string {
	lose := ""
	if file != "" {
		const tool, script, gone = "/usr/bin/pgbackrest", "/usr/local/bin/pgbackrest", "/tmp/kept-file-is-gone"
		lose = `printf '%s\n' '#!/bin/sh' 'case " $* " in *" --dry-run "*) ;; *" expire "*) [ -e ` + gone + ` ] || ` + tool + ` --config=/run/magic-postgres/backup.conf --stanza=main repo-rm ` + file +
			` >/dev/null 2>&1 && touch ` + gone + `;; esac' 'exec ` + tool + ` "$@"' >` + script + `; chmod 755 ` + script + `; ` +
			`(until [ -e ` + gone + ` ]; do sleep 1; done; echo ` + keptFileGone + `) & `
	}
	return []string{"bash", "-c", lose + `until [ -e "$PGDATA/PG_VERSION" ]; do sleep 1; done; exec tini -- magic-postgres postgres`}
}

// volumeScript reads the volume from S3, and gives it its name in one last step.
func volumeScript(sum string) string {
	return `umask 077; w=$(mktemp -d /run/deletion-XXXXXX); trap 'rm -rf "$w"' EXIT; new=` + volumeRoot + `/new; p=443; case $S3_ENDPOINT in *:*) p=${S3_ENDPOINT##*:};; esac; ` +
		`export PGBACKREST_REPO1_TYPE=s3 PGBACKREST_REPO1_PATH=/ PGBACKREST_REPO1_S3_ENDPOINT=${S3_ENDPOINT%:*} PGBACKREST_REPO1_STORAGE_PORT=$p PGBACKREST_REPO1_S3_REGION=${S3_ENDPOINT%%-*} ` +
		`PGBACKREST_REPO1_S3_BUCKET=$S3_BUCKET PGBACKREST_REPO1_S3_KEY=$S3_BUCKET PGBACKREST_REPO1_S3_KEY_SECRET=$S3_SECRET_KEY PGBACKREST_REPO1_S3_URI_STYLE=path ` +
		`PGBACKREST_LOCK_PATH=$w PGBACKREST_LOG_LEVEL_CONSOLE=off PGBACKREST_LOG_LEVEL_STDERR=off PGBACKREST_LOG_LEVEL_FILE=off; ` +
		`pgbackrest --allow-root repo-get ` + history.VolumeKey + ` >"$w/volume"; [ "$(sha256sum <"$w/volume" | cut -c1-64)" = ` + sum + ` ]; ` +
		`mkdir -m 755 $new; tar -xzpf "$w/volume" --numeric-owner -C $new; rmdir ` + volumeRoot + `/19 2>/dev/null || true; mv -T $new/19 ` + volumeRoot + `/19; rmdir $new; echo volume=filled`
}

var changeFile = regexp.MustCompile(`^` + history.Archive + `19-1/[0-9A-F]{16}/([0-9A-F]{24})-`)

// loses returns the selection without one change file that must stay, and this file. It is the last one
// before the second backup that stays. If a backup itself needs the file, the image names this backup, and
// not S3, in its reason. The list of the files has no order.
func loses(f history.Fixture, s history.Selection) (history.Selection, string, error) {
	next := slices.IndexFunc(f.Backups, func(b history.Backup) bool { return b.Label > s.Base.Label })
	lost, last := -1, s.Base.First
	for i, o := range s.Keep {
		if m := changeFile.FindStringSubmatch(o.Key); m != nil && next >= 0 && m[1] > last && m[1] < f.Backups[next].First {
			lost, last = i, m[1]
		}
	}
	if lost < 0 {
		return s, "", stop("there is no change file between the first two backups that must stay")
	}
	file := s.Keep[lost].Key
	s.Keep = slices.Delete(slices.Clone(s.Keep), lost, lost+1)
	return s, file, nil
}

// first returns the selection for only the first deletion of the image. It takes the oldest full backup with
// the backups that need it, and the change files before the second full backup. second is that backup.
func first(f history.Fixture, s history.Selection) (_ history.Selection, second history.Backup, err error) {
	i := slices.IndexFunc(f.Backups[1:], func(b history.Backup) bool { return !strings.Contains(b.Label, "_") }) + 1
	if i == 0 || f.Backups[i].Label >= s.Base.Label {
		return s, second, stop("the backups have no second old full backup")
	}
	second = f.Backups[i]
	var gone []history.Object
	s.Keep = slices.Clone(s.Keep)
	for _, o := range s.Delete {
		old := path.Base(o.Key) < second.First
		if rest, ok := strings.CutPrefix(o.Key, history.Backups); ok {
			old = rest < second.Label
		}
		if old {
			gone = append(gone, o)
		} else {
			s.Keep = append(s.Keep, o)
		}
	}
	s.Delete = gone
	return s, second, nil
}

// lists proves that both catalogs have the second full backup, and nothing of the first one.
func lists(ctx context.Context, zone *files.Zone, f history.Fixture, s history.Selection, second history.Backup) error {
	for _, name := range s.Info {
		text, err := zone.Read(ctx, f.Root()+name)
		if err != nil {
			return err
		}
		if !strings.Contains(string(text), second.Label) || strings.Contains(string(text), f.Backups[0].Label) {
			return stop(name + " does not have exactly the backups after the first deletion")
		}
	}
	return nil
}

func (d *Driver) deletion(ctx context.Context) error {
	d.Time.Poll = min(d.Time.Poll, 3*time.Second)
	s, want, dir := &soaking{Driver: d}, deletions[d.Book.Config.Case], filepath.Join(d.dir, historyDir)
	var (
		f                  history.Fixture
		content            map[string][]byte
		volume             []byte
		rule               history.Selection
		endpoint, key, url string
		zone               *files.Zone
		second             history.Backup
		fulls              int
	)
	moments := part{"Restore the oldest, the first kept, and the newest moment", func() (map[string]string, error) {
		out, err := d.local(ctx, "TestMoments", key, "RETENTION_FIXTURE="+dir, "BUNNY_S3_REGION="+string(d.Book.Zone.Region), "BUNNY_S3_ZONE="+d.Book.Zone.Name, "BUNNY_S3_KEY="+key)
		if err != nil {
			return nil, err
		}
		facts := map[string]string{}
		for _, name := range history.MomentNames {
			word := strings.ReplaceAll(name, " ", "_")
			if !strings.Contains(out, "--- PASS: TestMoments/"+word+" ") {
				return nil, stop("nobody restored the moment: " + name)
			}
			facts[word] = "restored"
		}
		return facts, nil
	}}
	heard := part{"The receiver gets " + want.event + " with its reason", func() (map[string]string, error) {
		facts, err := s.hears(ctx, 0, want.event+" "+want.code)
		if err != nil {
			return nil, err
		}
		if facts["reason"] = s.reason(want.event); facts["reason"] != want.reason {
			err = stop(want.event + " has a different reason than: " + want.reason)
		}
		return facts, err
	}}
	if want.event == "" {
		heard = part{}
	} else {
		moments = part{}
	}
	return d.parts(
		part{"Make backups from past days, and their database, on this computer", func() (_ map[string]string, err error) {
			if _, err := d.local(ctx, want.history, "", "RETENTION_HISTORY_OUT="+dir); err != nil {
				return nil, err
			}
			if f, content, err = history.Load(dir); err != nil {
				return nil, err
			}
			if volume, err = os.ReadFile(filepath.Join(dir, history.VolumeKey)); err != nil {
				return nil, platform.Plain("the volume is missing")
			}
			if rule, err = f.Select(time.Now()); err != nil {
				return nil, err
			}
			d.Book.Config.past = f.Name
			switch want.code {
			case codeKept: // The image refuses, so also both catalogs must stay the same.
				rule.Keep, rule.Delete, rule.Info = f.Objects, nil, nil
			case codeWrong:
				if rule, d.Book.Config.lost, err = loses(f, rule); err != nil {
					return nil, err
				}
				if rule, second, err = first(f, rule); err != nil {
					return nil, err
				}
			}
			for _, label := range rule.Old {
				if !strings.Contains(label, "_") {
					fulls++
				}
			}
			return map[string]string{"backups": strconv.Itoa(len(f.Backups)), "days": strconv.Itoa(f.Days), "must_go": strconv.Itoa(len(rule.Delete)), "must_stay": strconv.Itoa(len(rule.Keep)),
				"first_timeline": f.Backups[0].First[:8], "oldest_that_stays": rule.Base.Label, "its_timeline": rule.Base.First[:8]}, nil
		}},
		part{"Create one zone without a pull zone", func() (_ map[string]string, err error) {
			if endpoint, key, err = d.NewZone(ctx); err != nil {
				return nil, err
			}
			connect := d.Connect
			if connect == nil {
				connect = files.Bunny
			}
			zone, err = connect(d.Book.Zone.Region, d.Book.Zone.Name, key)
			return map[string]string{"zone": d.Book.Zone.ID}, err
		}},
		part{"Upload the backups, and compare them", func() (map[string]string, error) {
			zone.Write, zone.Grows = true, true
			if _, err := zone.Ready(ctx, d.Time.Ready, d.Time.Poll); err != nil {
				return nil, err
			}
			if err := zone.Upload(ctx, f, content); err != nil {
				return nil, err
			}
			// The zone has the volume only until the app has it.
			return map[string]string{"files": strconv.Itoa(len(f.Objects))}, zone.Put(ctx, history.VolumeKey, volume)
		}},
		part{"Start the receiver of the webhook", func() (_ map[string]string, err error) {
			url, err = d.receive(ctx)
			return map[string]string{"app": d.Book.Hook.ID}, err
		}},
		part{"Give the database to a new app, which then starts the normal program", func() (map[string]string, error) {
			err := d.deploy(ctx, endpoint, map[string]string{"SECRET_S3_SECRET_KEY": key, "SECRET_WEBHOOK_URL": url})
			os.RemoveAll(filepath.Join(d.dir, appDir))
			if err != nil {
				return nil, err
			}
			if _, err := d.long(ctx, d.Time.Change, database, "fill the volume", volumeScript(fmt.Sprintf("%x", sha256.Sum256(volume)))); err != nil {
				return nil, err
			}
			return map[string]string{"app": d.Book.App.ID, "volume": d.Book.App.Volume}, zone.Delete(ctx, history.VolumeKey)
		}},
		part{"The receiver gets the test of the webhook", func() (map[string]string, error) { return s.testWebhook(ctx) }},
		part{"The log of the image has the only correct result of the deletion", func() (map[string]string, error) {
			app := message{r: d.Book.App, fact: "app", app: "with the old backups"}
			list := []message{}
			for _, code := range []string{codeDeleted, codeKept, codeWrong} {
				if code != want.code {
					list = append(list, app.no(code))
				}
			}
			if list = append(list, app.has(starts), app.has(want.code)); want.code == codeWrong {
				list = append(list, app.has(keptFileGone))
			}
			facts, err := d.messages(ctx, "end of the deletion", func(facts map[string]string) error {
				if n := facts["app_"+want.code]; want.event == "" && n != strconv.Itoa(fulls) {
					return platform.Plain(fmt.Sprintf("the log shows %s of %d deletions", n, fulls))
				}
				return nil
			}, list...)
			return facts, err
		}},
		heard,
		part{"Stop the app. No other event of a deletion arrived", func() (map[string]string, error) {
			if err := d.stopApp(ctx); err != nil {
				return nil, err
			}
			return nil, d.Until(ctx, d.Time.Ready, "last list of events", func() (bool, error) {
				if err := s.collect(ctx); err != nil {
					return false, err
				}
				for _, e := range s.events {
					if (e.Name == "backups_kept" || e.Name == "deletion_wrong") && e.Name != want.event {
						return false, stop("the receiver got " + e.Name)
					}
				}
				return true, nil
			})
		}},
		part{"Compare all files with the rule of the guide", func() (map[string]string, error) {
			left, err := zone.Audit(ctx, f, rule, true)
			if err == nil && want.code == codeWrong {
				err = lists(ctx, zone, f, rule, second)
			}
			return map[string]string{"old_files": strconv.Itoa(left), "same_files": strconv.Itoa(len(rule.Keep))}, err
		}},
		moments,
	)
}

// reason returns the fact of the last event with this name.
func (s *soaking) reason(event string) (reason string) {
	for _, e := range s.events {
		var body struct {
			Facts map[string]string `json:"facts"`
		}
		if e.Name == event && json.Unmarshal(e.Body, &body) == nil {
			reason = body.Facts["reason"]
		}
	}
	return reason
}

// local runs one test of the package retention, and saves its output.
func (d *Driver) local(ctx context.Context, name, secret string, env ...string) (string, error) {
	run := d.Test
	if run == nil {
		run = func(ctx context.Context, name string, env ...string) (string, error) {
			return gotest.Run(ctx, d.Repo, d.Book.Run, secret, nil, 1, 30*time.Minute, "./test/platform/retention", "^"+name+"$", env...)
		}
	}
	// The file is there before the first container, so a later cleanup looks in Docker too.
	if err := os.WriteFile(filepath.Join(d.dir, dockerFile), nil, 0o600); err != nil {
		return "", err
	}
	d.Log("# go test -run " + name + " ./test/platform/retention")
	out, err := run(ctx, name, append(env, "RETENTION_TEST_IMAGE="+d.Book.Config.Image)...)
	if d.Leaks(out) {
		return "", stop("a secret is in the output of a test")
	}
	return out, errors.Join(err, os.WriteFile(filepath.Join(d.dir, evidenceDir, name+".log"), []byte(out), 0o600))
}

// removeLocal removes the containers and volumes that a killed test left on this computer. The caller
// has the lock of the run.
func (d *Driver) removeLocal() error {
	path := filepath.Join(d.dir, dockerFile)
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	remove := d.RemoveDocker
	if remove == nil {
		remove = docker.RemoveRun
	}
	if err := remove(filepath.Base(d.dir)); err != nil {
		return fmt.Errorf("NOT REMOVED: the containers on this computer: %w", err)
	}
	return os.Remove(path)
}

// cleanLocal is removeLocal for a run that ended. A run that still works has the lock.
func (d *Driver) cleanLocal() error {
	if _, err := os.Stat(filepath.Join(d.dir, dockerFile)); err != nil {
		return nil
	}
	free, err := base.Lock(d.dir, "a different process uses this run")
	if err != nil {
		return err
	}
	defer free()
	return d.removeLocal()
}
