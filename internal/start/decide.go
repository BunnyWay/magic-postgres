package start

import "github.com/BunnyWay/magic-postgres/internal/message"

// Volume is what the image found on the volume.
type Volume int

const (
	// Unreadable is the zero value, so a missing answer never starts anything.
	Unreadable Volume = iota
	Empty
	HasData
	// OtherVersion has a database of a different major version.
	OtherVersion
	// OtherFolder has a database, but not where this image looks.
	OtherFolder
	// RootFolder has a database in the root of the volume. PGDATA cannot name it.
	RootFolder
	// Damaged has files, but not a complete database.
	Damaged
	// WrongMount is an empty volume in a place that the image cannot use.
	WrongMount
	// Restoring is empty, but has the rest of a restore that did not end.
	Restoring
	// LockEmpty has a database whose lock file says nothing about its server.
	LockEmpty
	// HasReplica has the folder of a replica, and no other database for PGDATA.
	// Nobody proved the replica yet.
	HasReplica
	// CopyStopped has only the rest of a copy of a primary that did not end.
	CopyStopped
)

// Backup is what the image knows about a backup of this database.
type Backup int

const (
	// BackupNotKnown is the zero value: nobody could read S3.
	BackupNotKnown Backup = iota
	BackupNone
	BackupExists
	// BackupStarted belongs to the database on the volume, but has no complete
	// backup yet.
	BackupStarted
	// BackupForeign belongs to a different database.
	BackupForeign
	// BackupUnclear has files, and nobody knows what they are.
	BackupUnclear
)

// Facts are all inputs of the decision.
type Facts struct {
	Volume    Volume
	Backup    Backup
	BackupsOn bool
	// AutoRestore is the setting. It selects only the reason of a refusal, and
	// never replaces an approval.
	AutoRestore bool
	// RestoreAsked tells if the settings name a backup or a moment to restore.
	RestoreAsked bool
	// Approved tells if the settings have the approval of an operator. Nobody
	// compared it with the volume yet.
	Approved bool
	// SortOrder is the setting. It matters only for a new database.
	SortOrder string
	// Replica tells if the settings name a primary. The settings then permit
	// neither backups nor a restore.
	Replica bool
}

// Action is the decision.
type Action int

const (
	Refuse Action = iota
	Start
	Create
	Restore
	// Seed copies the primary to an empty volume. The caller must first delete the
	// rest of a copy that did not end.
	Seed
	// Follow starts a replica. The caller must prove its standby state first.
	Follow
)

// Decide selects what to do. The message gives the reason for Refuse. Only an
// approval can lead to Restore, and only a place without a backup to Create.
func Decide(f Facts) (Action, message.Message) {
	switch f.Volume {
	case Empty, HasData, Restoring, HasReplica, CopyStopped:
	case OtherVersion:
		return Refuse, message.OtherVersion
	case OtherFolder:
		return Refuse, message.OtherFolder
	case RootFolder:
		return Refuse, message.RootFolder
	case Damaged:
		return Refuse, message.Damaged
	case WrongMount:
		return Refuse, message.WrongMount
	case LockEmpty:
		return Refuse, message.LockEmpty
	default:
		return Refuse, message.VolumeUnreadable
	}
	switch {
	case f.Replica && (f.Volume == Empty || f.Volume == CopyStopped):
		return Seed, message.Message{}
	case f.Replica && f.Volume == HasReplica:
		return Follow, message.Message{}
	case f.Replica, f.Volume == HasReplica, f.Volume == CopyStopped:
		return Refuse, message.ReplicaVolume
	}
	if f.BackupsOn {
		switch f.Backup {
		case BackupNone, BackupExists, BackupStarted:
		case BackupForeign:
			return Refuse, message.BackupForeign
		case BackupUnclear:
			return Refuse, message.BackupUnclear
		default:
			return Refuse, message.BackupUnreadable
		}
	}
	if f.Volume == HasData {
		return Start, message.Message{}
	}
	// A customer who asks for old data must not get an empty database. Restore
	// only means that there is an approval. The engine compares it with the
	// volume, before it changes anything.
	if f.RestoreAsked || f.Approved {
		switch {
		case !f.BackupsOn:
			return Refuse, message.RestoreNeedsBackups
		case f.Backup == BackupStarted:
			return Refuse, message.BackupUnclear
		case !f.RestoreAsked && f.Backup == BackupNone:
			// A copy needs a place without a backup, so this is not for a request.
			return Refuse, message.ApprovalNoBackup
		case !f.Approved:
			return Refuse, message.ApprovalNeeded
		}
		return Restore, message.Message{}
	}
	switch f.Backup {
	case BackupExists:
		if !f.AutoRestore {
			return Refuse, message.AutoRestoreOff
		}
		return Refuse, message.ApprovalNeeded
	case BackupNone:
		if f.Volume == Restoring {
			return Refuse, message.RestoreInterrupted
		}
		if f.SortOrder != "" && f.SortOrder != "builtin" {
			return Refuse, message.SortOrderNotReady
		}
		return Create, message.Message{}
	case BackupStarted, BackupForeign, BackupUnclear:
		return Refuse, message.BackupUnclear
	}
	return Refuse, message.BackupUnknown
}
