package image

import (
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const (
	// secretName is what the CLI sends if the file .env does not have the secret.
	secretName = "SECRET_BACKUP_PASSPHRASE"
	// release2 is the image 19.0-v2. It encrypts with the name of a secret.
	release2 = "bunnyway/magic-postgres:19.0-v2@sha256:16f40cdcd0e8e118b7c31c499a3996f2560fad2ad0a8a0713b080f763a8c00d3"

	notEncrypted = "WARNING MP324"
	knownName    = "WARNING MP325"
)

// encrypted tells if the lists of the backups of one place are encrypted.
func encrypted(t *testing.T, s *s3.Server, name string) bool {
	t.Helper()
	content, ok := s.Read("magic-postgres/" + name + "/repo/backup/main/backup.info")
	if !ok {
		t.Fatalf("%s has no backups", name)
	}
	return strings.HasPrefix(string(content), "Salted__")
}

// TestSecretName has a new database with only the name of a secret. Then it follows
// the advice in the log: a real passphrase, together with a new place.
func TestSecretName(t *testing.T) {
	s := S3(t)
	t.Parallel()
	u := newUpdate(t, s, "", "BACKUP_PASSPHRASE", secretName)
	contains(t, u.Logs(), notEncrypted, "did not have "+secretName+" when")
	if encrypted(t, s, "shop") {
		t.Fatal("the image encrypts a new place with the name of a secret")
	}
	expect(t, u.Database, "status", patience, "Encryption     off. See MP324 in the log.\n")
	u.w.Stop()
	lose(t, u.Database)
	u.o.Volume = docker.Volume(t)
	u.Database = Start(t, approved(t, u.o))
	contains(t, u.Logs(), restored, notEncrypted)
	u.rows()
	waitFor(t, u.Database, fullDone, 1, patience)
	u.Stop()

	old := u.o
	old.Image = release2
	refusedEverywhere(t, old, "REFUSED MP304", "the passphrase does not match the backup")
	old.Env = with(old.Env, "BACKUP_PASSPHRASE", "")
	u.Database = Start(t, old)
	u.rows()
	u.Stop()

	before := part(s, "shop")
	u.o.Env = with(u.o.Env, "BACKUP_PASSPHRASE", "a real passphrase", "BACKUP_NAME", "db-new")
	u.Database = Start(t, u.o)
	waitFor(t, u.Database, fullDone, 1, patience)
	if !encrypted(t, s, "db-new") || strings.Contains(u.Logs(), notEncrypted) {
		t.Error("the new place is not encrypted")
	}
	u.rows()
	u.Query("insert into marks values (0)")
	u.Stop()
	u.o.Volume = docker.Volume(t)
	u.Database = Start(t, approved(t, u.o))
	if got := u.Query("select concat_ws(' ', count(*), min(n)) from marks"); got != "2001 0" {
		t.Errorf("the new place has %s", got)
	}
	if after := part(s, "shop"); len(after) != len(before) {
		t.Error("the old place changed")
	}
}

// TestUpdatePassphrase updates the release 19.0-v2 with each form of the setting. The
// backups continue in their place, and then bring the database back.
func TestUpdatePassphrase(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ passphrase, warning, status string }{
		"real": {"a real passphrase", "", "on"},
		"none": {"", notEncrypted, "off. See MP324 in the log."},
		"name": {secretName, knownName, "on, but the passphrase is the name of a secret. See MP325 in the log."},
	} {
		t.Run(name, func(t *testing.T) {
			s := S3(t)
			t.Parallel()
			u := newUpdate(t, s, release2, "BACKUP_PASSPHRASE", c.passphrase)
			waitForRows(t, u.w, 50)
			u.Stop()
			warnings := func() {
				t.Helper()
				for _, code := range []string{notEncrypted, knownName} {
					if strings.Contains(u.Logs(), code) != (code == c.warning) {
						t.Errorf("%s: the log has it, or misses it", code)
					}
				}
				if encrypted(t, s, "shop") != (c.passphrase != "") {
					t.Error("the encryption changed")
				}
				expect(t, u.Database, "status", patience, "Encryption     "+c.status+"\n")
			}
			u.run("")
			u.continues()
			warnings()
			StandardCheck(t, u.Database, u.w)
			lose(t, u.Database)

			lost := u.o
			u.o.Volume = docker.Volume(t)
			u.Database = Start(t, approved(t, u.o))
			contains(t, u.Logs(), restored)
			u.rows()
			waitFor(t, u.Database, fullDone, 1, patience)
			warnings()
			StandardCheck(t, u.Database, u.w)
			if name != "name" {
				return
			}

			// A copy reads the old place with the name, and does not encrypt its own.
			lost.Volume, lost.Env = docker.Volume(t), with(lost.Env, "BACKUP_NAME", "copy", "RESTORE_FROM", "shop")
			u.Database = Start(t, approved(t, lost))
			contains(t, u.Logs(), restored, notEncrypted)
			u.rows()
			waitFor(t, u.Database, fullDone, 1, patience)
			if encrypted(t, s, "copy") {
				t.Error("the copy encrypts its new place with the name of a secret")
			}
			u.Stop()
			u.Restart()
			u.rows()
		})
	}
}

// TestLinkedWAL has a database after a restore, with its change files in a folder
// next to it. A new place in S3 must start, and get the history of the timeline.
func TestLinkedWAL(t *testing.T) {
	s := S3(t)
	t.Parallel()
	u := newUpdate(t, s, "")
	u.w.Stop()
	lose(t, u.Database)
	u.o.Volume = docker.Volume(t)
	u.Database = Start(t, approved(t, u.o))
	waitFor(t, u.Database, fullDone, 1, patience)
	u.Stop()
	image, _ := build(t)
	docker.Shell(t, image, u.o.Volume, Root, "cd "+Root+"/19/docker && mv pg_wal ../wal && ln -s ../wal pg_wal")

	u.o.Env = with(u.o.Env, "BACKUP_NAME", "db-new")
	u.Database = Start(t, u.o)
	waitFor(t, u.Database, fullDone, 1, patience)
	u.rows()
	for key := range part(s, "db-new") {
		if strings.HasSuffix(key, "/00000002.history") {
			return
		}
	}
	t.Error("the new place has no history file")
}
