package start

import (
	"path/filepath"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// TestRestoreTable has the rows for an image that can restore.
func TestRestoreTable(t *testing.T) {
	for name, c := range map[string]struct {
		in     Facts
		action Action
		reason message.Message
	}{
		"asked, own backup":          {Facts{Volume: Empty, Backup: BackupExists, BackupsOn: true, AutoRestore: true, RestoreAsked: true, Approved: true}, Restore, message.Message{}},
		"asked, new place":           {Facts{Volume: Empty, Backup: BackupNone, BackupsOn: true, RestoreAsked: true, Approved: true}, Restore, message.Message{}},
		"asked, automatic is off":    {Facts{Volume: Empty, Backup: BackupExists, BackupsOn: true, RestoreAsked: true, Approved: true}, Restore, message.Message{}},
		"asked, backups off":         {Facts{Volume: Empty, Backup: BackupNone, RestoreAsked: true}, Refuse, message.RestoreNeedsBackups},
		"asked, S3 fails":            {Facts{Volume: Empty, BackupsOn: true, RestoreAsked: true}, Refuse, message.BackupUnreadable},
		"asked, unclear place":       {Facts{Volume: Empty, Backup: BackupUnclear, BackupsOn: true, RestoreAsked: true}, Refuse, message.BackupUnclear},
		"asked, backup stopped":      {Facts{Volume: Empty, Backup: BackupStarted, BackupsOn: true, RestoreAsked: true}, Refuse, message.BackupUnclear},
		"asked, data":                {Facts{Volume: HasData, Backup: BackupExists, BackupsOn: true, RestoreAsked: true}, Start, message.Message{}},
		"approved":                   {Facts{Volume: Empty, Backup: BackupExists, BackupsOn: true, AutoRestore: true, Approved: true}, Restore, message.Message{}},
		"approved, automatic is off": {Facts{Volume: Empty, Backup: BackupExists, BackupsOn: true, Approved: true}, Restore, message.Message{}},
		"approved, stopped":          {Facts{Volume: Restoring, Backup: BackupExists, BackupsOn: true, Approved: true}, Restore, message.Message{}},
		"approved, no backup":        {Facts{Volume: Empty, Backup: BackupNone, BackupsOn: true, AutoRestore: true, Approved: true}, Refuse, message.ApprovalNoBackup},
		"approved, backup stopped":   {Facts{Volume: Empty, Backup: BackupStarted, BackupsOn: true, Approved: true}, Refuse, message.BackupUnclear},
		"approved, other database":   {Facts{Volume: Empty, Backup: BackupForeign, BackupsOn: true, Approved: true}, Refuse, message.BackupForeign},
		"approved, S3 fails":         {Facts{Volume: Empty, BackupsOn: true, Approved: true}, Refuse, message.BackupUnreadable},
		"approved, backups off":      {Facts{Volume: Empty, Approved: true}, Refuse, message.RestoreNeedsBackups},
		"approved, data":             {Facts{Volume: HasData, Backup: BackupExists, BackupsOn: true, Approved: true}, Start, message.Message{}},
		"stopped, backup exists":     {Facts{Volume: Restoring, Backup: BackupExists, BackupsOn: true, AutoRestore: true}, Refuse, message.ApprovalNeeded},
		"not approved":               {Facts{Volume: Empty, Backup: BackupExists, BackupsOn: true, AutoRestore: true}, Refuse, message.ApprovalNeeded},
		"not approved, off":          {Facts{Volume: Empty, Backup: BackupExists, BackupsOn: true}, Refuse, message.AutoRestoreOff},
		"not approved, no backup":    {Facts{Volume: Empty, Backup: BackupNone, BackupsOn: true, AutoRestore: true}, Create, message.Message{}},
		"not approved, data":         {Facts{Volume: HasData, Backup: BackupExists, BackupsOn: true, AutoRestore: true}, Start, message.Message{}},
		"asked, not approved":        {Facts{Volume: Empty, Backup: BackupExists, BackupsOn: true, AutoRestore: true, RestoreAsked: true}, Refuse, message.ApprovalNeeded},
		"asked, new, not approved":   {Facts{Volume: Empty, Backup: BackupNone, BackupsOn: true, AutoRestore: true, RestoreAsked: true}, Refuse, message.ApprovalNeeded},
		"stopped, automatic is off":  {Facts{Volume: Restoring, Backup: BackupExists, BackupsOn: true}, Refuse, message.AutoRestoreOff},
		"stopped, asked, new place":  {Facts{Volume: Restoring, Backup: BackupNone, BackupsOn: true, RestoreAsked: true, Approved: true}, Restore, message.Message{}},
		"stopped, nothing in S3":     {Facts{Volume: Restoring, Backup: BackupNone, BackupsOn: true, AutoRestore: true}, Refuse, message.RestoreInterrupted},
		"stopped, backups off":       {Facts{Volume: Restoring, Backup: BackupNone}, Refuse, message.RestoreInterrupted},
		"stopped, off, S3 not known": {Facts{Volume: Restoring}, Refuse, message.BackupUnknown},
	} {
		c.in.CanRestore = true
		if action, reason := Decide(c.in); action != c.action || reason != c.reason {
			t.Errorf("%s: %v %s, want %v %s", name, action, reason.Code, c.action, c.reason.Code)
		}
	}
}

// TestNeverEmptyAfterRestore goes through all facts. The rest of a restore, or a
// request, is never a reason for a new database.
func TestNeverEmptyAfterRestore(t *testing.T) {
	for volume := Unreadable; volume <= Restoring+1; volume++ {
		for backup := BackupNotKnown; backup <= BackupUnclear+1; backup++ {
			for bits := range 32 {
				f := Facts{Volume: volume, Backup: backup, BackupsOn: bits&1 != 0, AutoRestore: bits&2 != 0, RestoreAsked: bits&4 != 0, CanRestore: bits&8 != 0, Approved: bits&16 != 0}
				action, reason := Decide(f)
				if want := volume == Empty && backup == BackupNone && !f.RestoreAsked && !f.Approved; (action == Create) != want {
					t.Errorf("%+v: %v", f, action)
				}
				// Only the approval permits a restore, and the other settings never do.
				if action == Restore && !f.Approved {
					t.Errorf("%+v: a restore without an approval", f)
				}
				if volume == HasData {
					if plain, _ := Decide(Facts{Volume: volume, Backup: backup, BackupsOn: f.BackupsOn}); action != plain {
						t.Errorf("%+v: %v, and %v without the settings of a restore", f, action, plain)
					}
				}
				if action == Restore && (volume != Empty && volume != Restoring || !f.BackupsOn && (f.RestoreAsked || f.Approved)) {
					t.Errorf("%+v: %v", f, action)
				}
				if (action == Refuse) != (reason.Code != "") {
					t.Errorf("%+v: %v with the reason %q", f, action, reason.Code)
				}
			}
		}
	}
}

func TestInspectAfterRestore(t *testing.T) {
	for name, c := range map[string]struct {
		files  map[string]string
		state  Volume
		detail string
	}{
		"stopped":              {map[string]string{"19/docker.restoring/data/PG_VERSION": "19\n", "19/docker.restoring/marker.json": "{}"}, Restoring, ""},
		"only a ticket":        {map[string]string{"19/docker.recovery.json": "{}"}, Empty, ""},
		"stopped at the begin": {map[string]string{"19/docker.restoring/": ""}, Restoring, ""},
		"stopped elsewhere":    {map[string]string{"shop.restoring/data/PG_VERSION": "19\n"}, Restoring, ""},
		"and a database":       {map[string]string{"a.restoring/data/PG_VERSION": "19\n", "b/PG_VERSION": "19\n"}, OtherFolder, "b"},
		"and our database":     {map[string]string{"19/docker.restoring/": "", "19/docker/PG_VERSION": "19\n", "19/docker/global/pg_control": "x"}, HasData, ""},
	} {
		root := t.TempDir()
		files(t, root, c.files)
		state, detail, err := Inspect(root, filepath.Join(root, "19/docker"), "19")
		if err != nil || state != c.state || c.detail != "" && filepath.Base(detail) != c.detail {
			t.Errorf("%s: %v %q %v, want %v %q", name, state, detail, err, c.state, c.detail)
		}
	}
}
