package start

import (
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// TestStartTable has each row of the start table in the plan, and the rows
// that must refuse because a fact is missing.
func TestStartTable(t *testing.T) {
	for name, c := range map[string]struct {
		in     Facts
		action Action
		reason message.Message
	}{
		"data, backups off":       {Facts{Volume: HasData, Backup: BackupNone}, Start, message.Message{}},
		"data, backup exists":     {Facts{Volume: HasData, Backup: BackupExists, BackupsOn: true}, Start, message.Message{}},
		"data, first backup":      {Facts{Volume: HasData, Backup: BackupNone, BackupsOn: true}, Start, message.Message{}},
		"empty, backup exists":    {Facts{Volume: Empty, Backup: BackupExists, BackupsOn: true, AutoRestore: true}, Restore, message.Message{}},
		"empty, restore is off":   {Facts{Volume: Empty, Backup: BackupExists, BackupsOn: true}, Refuse, message.AutoRestoreOff},
		"empty, no backup":        {Facts{Volume: Empty, Backup: BackupNone, BackupsOn: true, AutoRestore: true}, Create, message.Message{}},
		"empty, S3 fails":         {Facts{Volume: Empty, BackupsOn: true, AutoRestore: true}, Refuse, message.BackupsNotReady},
		"data, S3 fails":          {Facts{Volume: HasData, BackupsOn: true, AutoRestore: true}, Refuse, message.BackupsNotReady},
		"data, S3 fails, off":     {Facts{Volume: HasData}, Start, message.Message{}},
		"empty, S3 fails, off":    {Facts{Volume: Empty, AutoRestore: true}, Refuse, message.BackupUnknown},
		"empty, language order":   {Facts{Volume: Empty, Backup: BackupNone, SortOrder: "sv"}, Refuse, message.SortOrderNotReady},
		"data, language order":    {Facts{Volume: HasData, Backup: BackupNone, SortOrder: "sv"}, Start, message.Message{}},
		"different major version": {Facts{Volume: OtherVersion, Backup: BackupNone}, Refuse, message.OtherVersion},
		"data in other folder":    {Facts{Volume: OtherFolder, Backup: BackupNone}, Refuse, message.OtherFolder},
		"data in the volume root": {Facts{Volume: RootFolder, Backup: BackupNone}, Refuse, message.RootFolder},
		"damaged":                 {Facts{Volume: Damaged, Backup: BackupExists, BackupsOn: true, AutoRestore: true}, Refuse, message.Damaged},
		"volume in wrong place":   {Facts{Volume: WrongMount, Backup: BackupNone}, Refuse, message.WrongMount},
		"nothing is known":        {Facts{}, Refuse, message.VolumeUnreadable},
	} {
		action, reason := Decide(c.in)
		if action != c.action || reason != c.reason {
			t.Errorf("%s: %v %s, want %v %s", name, action, reason.Code, c.action, c.reason.Code)
		}
	}
}
