package recoveryguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/gotest"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/history"
)

// The group "deletion" proves that the normal program of the image deletes old backups. The
// package retention makes backups from past days on this computer, with their database. After a
// restore, the image keeps all backups from before it. So the app gets the volume itself, and
// not a restored one. Then the platform starts the program with the correct clock.

const (
	codeDeleted = "MP317"
	codeKept    = "MP318"
	codeDamaged = "MP319"
	wordReason  = "reason"

	historyDir = privateDir + "/history"
)

// waiting becomes the normal program of the image as soon as the database is on the volume.
var waiting = []string{"bash", "-c", `until [ -e "$PGDATA/PG_VERSION" ]; do sleep 1; done; exec tini -- magic-postgres postgres`}

// fillScript reads the volume from S3, and gives it its name in one last step.
func fillScript() string {
	return `umask 077; w=$(mktemp -d /run/guard-XXXXXX); trap 'rm -rf "$w"' EXIT; new=` + mount + `/new; ` + toolConf("/") +
		`pgbackrest --config="$w/conf" --allow-root repo-get ` + history.VolumeKey + ` >"$w/volume"; echo sum=$(sha256sum <"$w/volume" | cut -c1-64); ` +
		`mkdir -m 755 $new; tar -xzpf "$w/volume" --numeric-owner -C $new; rmdir ` + mount + `/19 2>/dev/null || true; mv -T $new/19 ` + mount + `/19; rmdir $new`
}

var keptReason = regexp.MustCompile(`\[magic\] - The reason: ([A-Za-z0-9 ,:%_./()-]{1,300})`)

// DeletionNotProven is in each plan and each result of the group.
var DeletionNotProven = []string{
	"The age of the backups. A local container made them with a wrong clock. Only the deletion has the correct clock.",
	"A deletion after 14 real days, with constant writes, or with many files.",
	"An interrupted deletion. The command retention run has it.",
	"The restore by the image. The backup tool and Postgres restore the moments in local containers.",
}

func notProven(group string) []string {
	switch group {
	case groupDeletion:
		return DeletionNotProven
	case groupUnclear:
		return UnclearNotProven
	}
	return RestoreNotProven
}

func (r *Restore) deletion(ctx context.Context) error {
	dir := filepath.Join(r.source.dir, historyDir)
	var (
		f       history.Fixture
		content map[string][]byte
		volume  []byte
		s       history.Selection
		reason  string
	)
	r.plain, r.source.command = true, waiting
	for _, p := range []part{
		{"Make backups from past days, and their database, on this computer", func() (_ map[string]string, err error) {
			if _, err := r.local(ctx, "TestHistory", "RETENTION_HISTORY_OUT="+dir); err != nil {
				return nil, err
			}
			if f, content, err = history.Load(dir); err != nil {
				return nil, err
			}
			if volume, err = os.ReadFile(filepath.Join(dir, history.VolumeKey)); err != nil {
				return nil, platform.Plain("the volume is missing")
			}
			if s, err = f.Select(time.Now()); err != nil {
				return nil, err
			}
			r.source.env = map[string]string{"BACKUP_NAME": f.Name}
			return map[string]string{"backups": strconv.Itoa(len(f.Backups)), "days": strconv.Itoa(f.Days), "must_go": strconv.Itoa(len(s.Delete)),
				"must_stay": strconv.Itoa(len(s.Keep)), "old_backups": strings.Join(s.Old, "."), "oldest_that_stays": s.Base.Label}, nil
		}},
		{"Create one zone without a pull zone", func() (map[string]string, error) { return r.zone(ctx) }},
		{"Upload the backups, and compare them", func() (_ map[string]string, err error) {
			r.store.Write, r.store.Grows = true, true
			if _, err := r.store.Ready(ctx, r.Time.Ready, min(r.Time.Poll, 2*time.Second)); err != nil {
				return nil, err
			}
			if err := r.store.Upload(ctx, f, content); err != nil {
				return nil, err
			}
			// The zone has the volume only until the app has it.
			return map[string]string{"files": strconv.Itoa(len(f.Objects))}, r.store.Put(ctx, history.VolumeKey, volume)
		}},
		{"Give the database to a new app, which then starts the normal program", func() (map[string]string, error) {
			if err := r.deploy(ctx, r.source); err != nil {
				return nil, err
			}
			got, err := r.ask(ctx, r.source, caseLimit, "fill the volume", fillScript(), "sum")
			if err != nil {
				return nil, err
			}
			if sum := sha256.Sum256(volume); got["sum"] != hex.EncodeToString(sum[:]) {
				return nil, stop("the volume did not arrive")
			}
			return map[string]string{"app": r.source.Book.App.ID, "volume": r.source.Book.App.Volume}, r.store.Delete(ctx, history.VolumeKey)
		}},
		{"Wait until the image deleted the old backups", func() (facts map[string]string, err error) {
			fulls := 0
			for _, label := range s.Old {
				if !strings.Contains(label, "_") {
					fulls++
				}
			}
			facts, reason, err = r.deleted(ctx, fulls)
			return facts, err
		}},
		{"Stop the app", func() (map[string]string, error) { return nil, r.stopUnit(ctx, r.source) }},
		{"Compare all files with the rule of the guide", func() (map[string]string, error) {
			// After a refusal, the comparison still tells if the image deleted something.
			left, err := r.store.Audit(ctx, f, s, reason == "")
			if reason != "" {
				err = errors.Join(stop(fmt.Sprintf("the image refused: %s. %d of %d old files stay", reason, left, len(s.Delete))), err)
			}
			return map[string]string{"old_files": strconv.Itoa(left), "same_files": strconv.Itoa(len(s.Keep))}, err
		}},
		{"Restore the oldest, the first kept, and the newest moment", func() (map[string]string, error) {
			out, err := r.local(ctx, "TestMoments", "RETENTION_FIXTURE="+dir, "BUNNY_S3_REGION="+string(r.source.Book.Zone.Region), "BUNNY_S3_ZONE="+r.source.Book.Zone.Name, "BUNNY_S3_KEY="+r.key)
			if err != nil {
				return nil, err
			}
			facts := map[string]string{}
			for _, name := range history.MomentNames {
				if !strings.Contains(out, "--- PASS: TestMoments/"+strings.ReplaceAll(name, " ", "_")+" ") {
					return nil, stop("nobody restored the moment: " + name)
				}
				facts[strings.ReplaceAll(name, " ", "_")] = "restored"
			}
			return facts, nil
		}},
	} {
		if err := r.source.Step(p.name, p.do); err != nil {
			return err
		}
	}
	return nil
}

// dockerFile tells that a run can have containers and volumes on this computer.
const dockerFile = "docker"

func usesDocker(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, dockerFile))
	return err == nil
}

// removeLocal removes the containers and volumes that a killed test left on this computer. A run
// that still works has the lock.
func (d *Driver) removeLocal(dir string) error {
	if !usesDocker(dir) {
		return nil
	}
	free, err := base.Lock(dir, "a different process uses this folder. Try again")
	if err != nil {
		return err
	}
	defer free()
	remove := d.RemoveDocker
	if remove == nil {
		remove = docker.RemoveRun
	}
	if err := remove(filepath.Base(dir)); err != nil {
		return fmt.Errorf("the containers on this computer: %w", err)
	}
	return os.Remove(filepath.Join(dir, dockerFile))
}

// local runs one test of the package retention, and saves its output without the key.
func (r *Restore) local(ctx context.Context, name string, env ...string) (string, error) {
	run := r.Test
	if run == nil {
		run = func(ctx context.Context, name string, env ...string) (string, error) {
			return gotest.Run(ctx, r.Repo, r.source.Book.Run, r.key, nil, 1, 30*time.Minute, "./test/platform/retention", "^"+name+"$", env...)
		}
	}
	// The file is there before the first container, so a later cleanup looks in Docker too.
	if err := os.WriteFile(filepath.Join(r.source.dir, dockerFile), nil, 0o600); err != nil {
		return "", err
	}
	r.Log("# go test -run " + name + " ./test/platform/retention")
	out, err := run(ctx, name, append(env, "RETENTION_TEST_IMAGE="+r.config.Image)...)
	if r.leaks(out) {
		return "", stop("a secret is in the output of a test")
	}
	return out, errors.Join(err, os.WriteFile(filepath.Join(r.source.dir, base.EvidenceDir, name+".log"), []byte(out), 0o600))
}

// deleted waits for one message for each old full backup. The reason is not empty if the image
// refused. Then nobody waits longer: it tries again only after the next backup.
func (r *Restore) deleted(ctx context.Context, fulls int) (facts map[string]string, reason string, err error) {
	u, began := r.source, time.Now()
	facts = map[string]string{}
	err = u.until(ctx, r.Time.Ready, "end of the deletion", func() error {
		counts := map[string]int{}
		for _, code := range []string{codeReady, codeDamaged, codeKept, codeDeleted} {
			found, err := r.search(ctx, u, code)
			if err != nil {
				return err
			}
			counts[code], facts[code] = found[code], strconv.Itoa(found[code])
		}
		switch {
		case counts[codeDamaged] > 0:
			return stop("THE IMAGE FOUND A PROBLEM AFTER ITS DELETION: " + codeDamaged)
		case counts[codeKept] > 0:
			if reason, err = r.keptFor(ctx); err == nil {
				facts["reason"] = reason
			}
			return err
		case counts[codeReady] == 0 || counts[codeDeleted] < fulls:
			return platform.Plain(fmt.Sprintf("the log shows %d of %d deletions", counts[codeDeleted], fulls))
		}
		return nil
	})
	facts["seconds"] = seconds(time.Since(began))
	return facts, reason, err
}

// keptFor returns the reason after MP318. The product makes it only from fixed texts, numbers, and
// names of backups.
func (r *Restore) keptFor(ctx context.Context) (reason string, err error) {
	answer, err := r.logs(ctx, r.source, wordReason)
	if err != nil {
		return "", err
	}
	err = applog.Texts(answer, func(s string) {
		if m := keptReason.FindStringSubmatch(s); m != nil {
			reason = codeKept + ", " + strings.TrimRight(m[1], ". ")
		}
	})
	if err == nil && reason == "" {
		err = platform.Plain("the log does not show the reason of " + codeKept + " yet")
	}
	return reason, err
}
