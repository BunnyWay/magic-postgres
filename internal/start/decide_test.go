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
		"data, backups off":          {Facts{Volume: HasData, Backup: BackupNone}, Start, message.Message{}},
		"data, backup exists":        {Facts{Volume: HasData, Backup: BackupExists, BackupsOn: true}, Start, message.Message{}},
		"data, first backup":         {Facts{Volume: HasData, Backup: BackupNone, BackupsOn: true}, Start, message.Message{}},
		"empty, backup exists":       {Facts{Volume: Empty, Backup: BackupExists, BackupsOn: true, AutoRestore: true}, Refuse, message.ApprovalNeeded},
		"empty, restore is off":      {Facts{Volume: Empty, Backup: BackupExists, BackupsOn: true}, Refuse, message.AutoRestoreOff},
		"empty, no backup":           {Facts{Volume: Empty, Backup: BackupNone, BackupsOn: true, AutoRestore: true}, Create, message.Message{}},
		"empty, S3 fails":            {Facts{Volume: Empty, BackupsOn: true, AutoRestore: true}, Refuse, message.BackupUnreadable},
		"data, S3 fails":             {Facts{Volume: HasData, BackupsOn: true, AutoRestore: true}, Refuse, message.BackupUnreadable},
		"data, S3 fails, off":        {Facts{Volume: HasData}, Start, message.Message{}},
		"empty, S3 fails, off":       {Facts{Volume: Empty, AutoRestore: true}, Refuse, message.BackupUnknown},
		"empty, language order":      {Facts{Volume: Empty, Backup: BackupNone, SortOrder: "sv"}, Refuse, message.SortOrderNotReady},
		"data, language order":       {Facts{Volume: HasData, Backup: BackupNone, SortOrder: "sv"}, Start, message.Message{}},
		"data, first backup stopped": {Facts{Volume: HasData, Backup: BackupStarted, BackupsOn: true, AutoRestore: true}, Start, message.Message{}},
		"data, other backup":         {Facts{Volume: HasData, Backup: BackupForeign, BackupsOn: true, AutoRestore: true}, Refuse, message.BackupForeign},
		"data, unclear backup":       {Facts{Volume: HasData, Backup: BackupUnclear, BackupsOn: true, AutoRestore: true}, Refuse, message.BackupUnclear},
		"data, new kind of backup":   {Facts{Volume: HasData, Backup: 99, BackupsOn: true, AutoRestore: true}, Refuse, message.BackupUnreadable},
		"data, restore asked":        {Facts{Volume: HasData, Backup: BackupExists, BackupsOn: true, AutoRestore: true, RestoreAsked: true}, Start, message.Message{}},
		"empty, other backup":        {Facts{Volume: Empty, Backup: BackupForeign, BackupsOn: true, AutoRestore: true}, Refuse, message.BackupForeign},
		"empty, unclear backup":      {Facts{Volume: Empty, Backup: BackupUnclear, BackupsOn: true, AutoRestore: true}, Refuse, message.BackupUnclear},
		"empty, backup stopped":      {Facts{Volume: Empty, Backup: BackupStarted, BackupsOn: true, AutoRestore: true}, Refuse, message.BackupUnclear},
		"empty, new kind of backup":  {Facts{Volume: Empty, Backup: 99, AutoRestore: true}, Refuse, message.BackupUnknown},
		"different major version":    {Facts{Volume: OtherVersion, Backup: BackupNone}, Refuse, message.OtherVersion},
		"data in other folder":       {Facts{Volume: OtherFolder, Backup: BackupNone}, Refuse, message.OtherFolder},
		"data in the volume root":    {Facts{Volume: RootFolder, Backup: BackupNone}, Refuse, message.RootFolder},
		"damaged":                    {Facts{Volume: Damaged, Backup: BackupExists, BackupsOn: true, AutoRestore: true}, Refuse, message.Damaged},
		"volume in wrong place":      {Facts{Volume: WrongMount, Backup: BackupNone}, Refuse, message.WrongMount},
		"replica, empty":             {Facts{Volume: Empty, Backup: BackupNone, Replica: true}, Seed, message.Message{}},
		"replica, its copy":          {Facts{Volume: HasReplica, Backup: BackupNone, Replica: true}, Follow, message.Message{}},
		"replica, other data":        {Facts{Volume: HasData, Backup: BackupNone, Replica: true}, Refuse, message.ReplicaVolume},
		"replica, rest of a restore": {Facts{Volume: Restoring, Backup: BackupNone, Replica: true}, Refuse, message.ReplicaVolume},
		"replica, wrong place":       {Facts{Volume: WrongMount, Backup: BackupNone, Replica: true}, Refuse, message.WrongMount},
		"replica, rest of a copy":    {Facts{Volume: CopyStopped, Backup: BackupNone, Replica: true}, Seed, message.Message{}},
		"copy without a primary":     {Facts{Volume: HasReplica, Backup: BackupNone}, Refuse, message.ReplicaVolume},
		"copy, backup exists":        {Facts{Volume: HasReplica, Backup: BackupExists, BackupsOn: true, Approved: true}, Refuse, message.ReplicaVolume},
		"rest of a copy":             {Facts{Volume: CopyStopped, Backup: BackupNone}, Refuse, message.ReplicaVolume},
		"nothing is known":           {Facts{}, Refuse, message.VolumeUnreadable},
	} {
		action, reason := Decide(c.in)
		if action != c.action || reason != c.reason {
			t.Errorf("%s: %v %s, want %v %s", name, action, reason.Code, c.action, c.reason.Code)
		}
	}
}

// TestOnlyProofCreates goes through all facts. The image creates a database
// only if the volume is empty, S3 has nothing, and nobody asked for a restore.
func TestOnlyProofCreates(t *testing.T) {
	for volume := Unreadable; volume <= CopyStopped+1; volume++ {
		for backup := BackupNotKnown; backup <= BackupUnclear+1; backup++ {
			for bits := range 16 {
				f := Facts{Volume: volume, Backup: backup, BackupsOn: bits&1 != 0, AutoRestore: bits&2 != 0, RestoreAsked: bits&4 != 0, Replica: bits&8 != 0}
				action, reason := Decide(f)
				if want := volume == Empty && backup == BackupNone && !f.RestoreAsked && !f.Replica; (action == Create) != want {
					t.Errorf("%+v: %v", f, action)
				}
				// Only the settings of a replica copy a primary, and only they start a copy.
				if (action == Seed) != (f.Replica && (volume == Empty || volume == CopyStopped)) || (action == Follow) != (f.Replica && volume == HasReplica) {
					t.Errorf("%+v: %v", f, action)
				}
				if (action == Refuse) != (reason.Code != "") {
					t.Errorf("%+v: %v with the reason %q", f, action, reason.Code)
				}
			}
		}
	}
}
