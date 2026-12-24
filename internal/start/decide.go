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
	Volume      Volume
	Backup      Backup
	BackupsOn   bool
	AutoRestore bool
	// RestoreAsked tells if the settings name a backup or a moment to restore.
	RestoreAsked bool
	// CanRestore tells if the image has all parts that a restore on request
	// needs.
	CanRestore bool
	// SortOrder is the setting. It matters only for a new database.
	SortOrder string
}

// Action is the decision.
type Action int

const (
	Refuse Action = iota
	Start
	Create
	Restore
)

// Decide selects what to do. The message gives the reason for Refuse.
func Decide(f Facts) (Action, message.Message) {
	switch f.Volume {
	case Empty, HasData, Restoring:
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
	// A customer who asks for old data must not get an empty database.
	if f.RestoreAsked {
		switch {
		case !f.CanRestore:
			return Refuse, message.RestoreAsked
		case !f.BackupsOn:
			return Refuse, message.RestoreNeedsBackups
		case f.Backup == BackupStarted:
			return Refuse, message.BackupUnclear
		}
		return Restore, message.Message{}
	}
	switch f.Backup {
	case BackupExists:
		if !f.AutoRestore {
			return Refuse, message.AutoRestoreOff
		}
		return Restore, message.Message{}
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
