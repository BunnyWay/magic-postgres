package update

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/facts"
)

const legacyWarning = "MP325"

// backupWord finds the line with the backup of a restore.
const backupWord = "timeline"

// restoreSearches are the words that a case with a restore can look for.
var restoreSearches = []string{legacyWarning, "MP420", "MP407", applog.ApprovalName, "setting", backupWord}

var restoredFrom = regexp.MustCompile(`\[magic\] - The backup is ([0-9]{8}-[0-9]{6}F(?:_[0-9]{8}-[0-9]{6}[DI])?), `)

// Recovery is the approved restore on a new volume in a second app.
type Recovery struct {
	Rows    int                  `json:"restored_rows"`
	Restore *base.Ledger[Config] `json:"restore,omitempty"`
}

// LegacyResult records the repository cipher before and after the update.
type LegacyResult struct {
	Before  string `json:"initial_backup"`
	Initial string `json:"initial_cipher"`
	Update  string `json:"update_cipher"`
	Warning string `json:"warning"`
	Recovery
}

func (d *Driver) encryptedBackup(ctx context.Context, values map[string]string) error {
	repo, err := d.repository(ctx)
	if err != nil {
		return err
	}
	if repo.Cipher != "aes-256-cbc" || len(repo.Backup) < 2 {
		return base.Stop("pgBackRest has no encrypted backups")
	}
	last := repo.Backup[len(repo.Backup)-1]
	if last.Label != values["backup"] || last.Error == nil || *last.Error || last.Prior != values["backup_before"] {
		return base.Stop("the requested backup does not continue the encrypted backups")
	}
	result := d.result.Legacy
	if d.image == d.spec.Initial {
		result.Initial, result.Before = repo.Cipher, last.Label
		return nil
	}
	if last.Prior != result.Before {
		return base.Stop("the new backup does not use the backup from the previous image")
	}
	if err := d.until(ctx, d.Time.Ready, "MP325 after the update", func() error {
		answer, err := d.log(ctx, legacyWarning)
		if err != nil {
			return err
		}
		for _, event := range events(answer, [2]string{legacyWarning, "[magic] WARNING MP325:"}) {
			if event.Pod == d.Book.App.Pod {
				return nil
			}
		}
		return platform.Plain("the new pod has no warning MP325")
	}); err != nil {
		return err
	}
	result.Update, result.Warning = repo.Cipher, legacyWarning
	return nil
}

func (d *Driver) log(ctx context.Context, word string) ([]byte, error) {
	return d.ReadLog(ctx, d.Book.App, "search="+word+"&limit="+logLimit)
}

func (d *Driver) approvalArgs() []string {
	return []string{"apps", "env", "set", applog.ApprovalName, d.approval, "--id", d.Book.App.ID, "--container", database, "--profile", d.spec.Profile, "--output", "json"}
}

// restore uses the image that runs now. It puts the result into to.
func (d *Driver) restore(ctx context.Context, now Revision, to *Recovery) error {
	d.recovery = to
	if err := d.StopApp(ctx); err != nil {
		return err
	}
	c := d.spec.config(d.image)
	c.Track = persistence // Only the source owns the zone.
	dir, book, err := base.Reserve(filepath.Dir(d.dir), c, d.Class)
	if err != nil {
		return err
	}
	r := &Driver{CLI: d.CLI, Class: d.Class, Log: d.Log, Time: d.Time, spec: d.spec, image: d.image, unknownCLI: true}
	r.open(dir, book)
	to.Restore = book
	return r.Frame(ctx, time.Duration(c.Minutes)*time.Minute, "restore.json", func(ctx context.Context) (err error) {
		defer func() { err = errors.Join(err, r.sameCLI(ctx)) }()
		return r.recoverRows(ctx, d, now)
	}, func(end base.End) any { return end })
}

func (d *Driver) recoverRows(ctx context.Context, source *Driver, now Revision) error {
	app, place := d.Book.App, source.Book.App.ID
	settings, err := d.spec.appSettings(app.Name, d.image, source.endpoint, source.Book.Zone.Name, place, source.moment)
	if err != nil {
		return err
	}
	names := []string{secretPassword, secretKey}
	if source.passphrase != "" {
		names = append(names, secretPassphrase)
	}
	if err = d.Private(base.AppDir, settings, names, map[string]string{secretKey: source.key, secretPassphrase: source.passphrase}); err != nil {
		return err
	}
	if err = d.Begin(ctx, app); err != nil {
		return err
	}
	// A refusal can make deploy report an error. Only the exact app and its log permit approval.
	sent := d.send(ctx)
	if err = d.until(ctx, d.Time.Ready, "approval on a new volume", func() error {
		if err := d.starting(ctx, now.Volume); err != nil {
			return err
		}
		if err := d.checkCode(ctx, "MP420", true); err != nil {
			return err
		}
		if err := d.checkCode(ctx, "MP407", false); err != nil {
			return err
		}
		for _, word := range []string{applog.ApprovalName, "setting"} {
			answer, err := d.log(ctx, word)
			if err != nil {
				return err
			}
			d.approval, err = applog.Approval(answer, app.ID, place)
			if errors.Is(err, applog.ErrOtherApproval) {
				return base.Fatal{Err: err}
			}
			if err != nil || d.approval != "" {
				return err
			}
		}
		return platform.Plain("the log has no restore approval")
	}); err != nil {
		return errors.Join(err, sent)
	}
	if err = d.Change(ctx, base.EmptyDir, d.Time.Change, d.approvalArgs()); err != nil {
		return err
	}
	if err = d.until(ctx, d.Time.Ready, "approved restore", func() error {
		if err := d.live(ctx); err != nil {
			return err
		}
		if err := d.checkCode(ctx, "MP407", true); err != nil {
			return err
		}
		got, err := d.ask(ctx, "restored rows", facts.Script)
		if err != nil {
			return err
		}
		if got["system_id"] != now.SystemID {
			return errOther
		}
		if err = facts.Check(got, source.Book.Run, now.Rows); err != nil {
			return base.Fatal{Err: err}
		}
		if source.moment != "" {
			return d.checkBackup(ctx, source.result.First.Backup)
		}
		return nil
	}); err != nil {
		return err
	}
	source.recovery.Rows = now.Rows
	return nil
}

// checkBackup proves which backup the image restored.
func (d *Driver) checkBackup(ctx context.Context, want string) error {
	answer, err := d.log(ctx, backupWord)
	if err != nil {
		return err
	}
	found, other := false, false
	if err = applog.Texts(answer, func(s string) {
		for _, m := range restoredFrom.FindAllStringSubmatch(s, -1) {
			found, other = true, other || m[1] != want
		}
	}); err != nil {
		return err
	}
	if other {
		return base.Stop("the image did not restore the first full backup")
	}
	if !found {
		return platform.Plain("the log does not name the restored backup")
	}
	return nil
}

func (d *Driver) checkCode(ctx context.Context, word string, want bool) error {
	answer, err := d.log(ctx, word)
	if err != nil {
		return err
	}
	found, err := applog.Codes(answer, word)
	if !want && found[word] > 0 {
		return base.Stop("the image restored before approval")
	}
	if want && err == nil && found[word] == 0 {
		return platform.Plain("the log has no " + word)
	}
	return err
}

// The refusing container can have no pod. Check the image and pin the new volume before approval.
func (d *Driver) starting(ctx context.Context, old string) error {
	app := d.Book.App
	if there, err := d.Find(ctx, app); err != nil || !there {
		return errors.Join(err, platform.Plain("the restore app is missing"))
	}
	var a platform.Answers
	var err error
	if a.Endpoints, err = d.NoEndpoint(ctx, app); err != nil {
		return err
	}
	for _, x := range []struct {
		op   platform.Op
		into *[]byte
	}{{platform.ShowApp, &a.Show}, {platform.GetApp, &a.Get}} {
		reply, err := d.Read(ctx, x.op, app)
		if err != nil || reply.Code != 0 {
			return errors.Join(err, platform.Plain("cannot read the restore app"))
		}
		*x.into = reply.Out
	}
	vols, text, err := d.Volumes(ctx, app)
	if err != nil {
		return err
	}
	a.Volumes = text
	if err = target(d.spec.Profile, d.spec.Region, *app, d.containers()).CompareStarting(a); err != nil {
		return err
	}
	if vols[0].ID == old {
		return base.Stop("the restore app has the volume of the source")
	}
	app.Volume = vols[0].ID
	return d.Save()
}
