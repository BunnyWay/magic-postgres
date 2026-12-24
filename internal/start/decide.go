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
)

// Backup is what the image knows about a backup of this database.
type Backup int

const (
	// BackupNotKnown is the zero value: nobody could read S3.
	BackupNotKnown Backup = iota
	BackupNone
	BackupExists
)

// Facts are all inputs of the decision.
type Facts struct {
	Volume      Volume
	Backup      Backup
	BackupsOn   bool
	AutoRestore bool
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
	case Empty, HasData:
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
	default:
		return Refuse, message.VolumeUnreadable
	}
	if f.BackupsOn && f.Backup == BackupNotKnown {
		return Refuse, message.BackupsNotReady
	}
	if f.Volume == HasData {
		return Start, message.Message{}
	}
	switch f.Backup {
	case BackupExists:
		if !f.AutoRestore {
			return Refuse, message.AutoRestoreOff
		}
		return Restore, message.Message{}
	case BackupNone:
		if f.SortOrder != "" && f.SortOrder != "builtin" {
			return Refuse, message.SortOrderNotReady
		}
		return Create, message.Message{}
	}
	return Refuse, message.BackupUnknown
}
