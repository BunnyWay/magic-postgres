// Package message holds every text that the image tells the customer.
//
// Each message says what happened, what it means for the data, and what to do
// next. Each line starts with Mark, so that a customer can separate our
// messages from those of Postgres.
package message

import (
	"fmt"
	"strings"
)

// Mark starts each line that the image writes to the log.
const Mark = "[magic]"

// Unchanged is what each refusal says about the data. A refusal must be true
// to it: a part that already changed the volume must not use Refusal.
const Unchanged = "The existing data did not change."

// Level is the importance of a message.
type Level string

const (
	Info    Level = "INFO"
	Warning Level = "WARNING"
	Error   Level = "ERROR"
	// Refusal means that the database does not start.
	Refusal Level = "REFUSED"
)

// Message is one entry of the catalogue.
type Message struct {
	// Code never changes and is never used again for a different message.
	Code  string
	Level Level
	// What happened.
	What string
	// Data says what it means for the data. A refusal leaves it empty,
	// because all refusals say the same.
	Data string
	// Next says what to do next.
	Next string
}

// Codes have three digits. The first digit names the part:
// 1 settings, 2 start, 3 backup, 4 restore, 5 ownership, 6 access, 7 alerts.
var (
	SettingsWrong = add(Message{
		Code: "MP101", Level: Refusal,
		What: "The database does not start, because some settings are wrong.",
		Next: "Correct the settings above, then deploy again.",
	})
	SettingUnknown = add(Message{
		Code: "MP102", Level: Warning,
		What: "Some settings have an unknown name. The image ignores them.",
		Data: "This has no effect on the data.",
		Next: "Correct or remove the names above.",
	})

	SettingsNotReady = add(Message{
		Code: "MP103", Level: Warning,
		What: "This version of the image does not use some settings.",
		Data: "The settings above have no effect.",
		Next: "Do not rely on them. Only containers in the same app can connect.",
	})
	OfficialIgnored = add(Message{
		Code: "MP104", Level: Warning,
		What: "The image ignores some options of the official Postgres image.",
		Data: "The options above have no effect.",
		Next: "Remove them. Use POSTGRES_CONFIG for the configuration, and SQL for your first tables.",
	})

	Ready = add(Message{
		Code: "MP201", Level: Info,
		What: "The database accepts connections from the containers in the same app.",
		Data: "All data is available.",
		Next: "If there is a connection text above, connect with it.",
	})
	Creating = add(Message{
		Code: "MP202", Level: Info,
		What: "The volume is empty, so the image creates a new database.",
		Data: "There is no data yet.",
		Next: "Wait for the message MP201.",
	})
	OtherVersion = add(Message{
		Code: "MP203", Level: Refusal,
		What: "The volume has a database from a different major version of Postgres.",
		Next: "Deploy an image with the Postgres version of the database again.",
	})
	OtherFolder = add(Message{
		Code: "MP204", Level: Refusal,
		What: "The volume has a database, but not in the folder that this image uses.",
		Next: "Set PGDATA to the folder above, then deploy again.",
	})
	Damaged = add(Message{
		Code: "MP205", Level: Refusal,
		What: "The database folder has files, but it does not have a complete database.",
		Next: "Do not delete anything yet. Look at the files, or attach the correct volume.",
	})
	NoVolume = add(Message{
		Code: "MP206", Level: Warning,
		What: "No volume is attached.",
		Data: "You lose all data when the container goes away.",
		Next: "Attach a volume at /var/lib/postgresql before you store important data.",
	})
	WrongMount = add(Message{
		Code: "MP207", Level: Refusal,
		What: "The volume is in the wrong folder, so a new database cannot use it.",
		Next: "Attach the volume at /var/lib/postgresql, then deploy again.",
	})
	VolumeInUse = add(Message{
		Code: "MP208", Level: Refusal,
		What: "A different container uses the volume.",
		Next: "Stop the other container. Run only one instance of this image for each volume.",
	})
	SortOrderNotReady = add(Message{
		Code: "MP209", Level: Refusal,
		What: "This version of the image creates databases only with the built-in sort order.",
		Next: "Remove SORT_ORDER. You can select a language for each column or query.",
	})
	NotRoot = add(Message{
		Code: "MP210", Level: Refusal,
		What: "The container does not start as the user root.",
		Next: "Remove the user option of the container. Postgres itself never runs as root.",
	})
	CreateFailed = add(Message{
		Code: "MP211", Level: Error,
		What: "The image could not create the database.",
		Data: "The volume has no database, and no data is lost.",
		Next: "Correct the problem above, then deploy again. The creation then starts from zero.",
	})
	StoppedAlone = add(Message{
		Code: "MP212", Level: Error,
		What: "Postgres stopped, but nobody asked for it.",
		Data: "The data stays on the volume. Postgres repairs it at the next start.",
		Next: "Read the Postgres messages above this line, then start the container again.",
	})
	ConfigurationWrong = add(Message{
		Code: "MP213", Level: Refusal,
		What: "Postgres does not accept its configuration.",
		Next: "Correct POSTGRES_CONFIG or the command of the container, then deploy again.",
	})
	StartFailed = add(Message{
		Code: "MP214", Level: Error,
		What: "The image could not start the database.",
		Data: "The data stays on the volume.",
		Next: "Correct the problem above, then deploy again.",
	})
	Stopped = add(Message{
		Code: "MP215", Level: Info,
		What: "The database stopped cleanly.",
		Data: "All confirmed data is on the volume.",
		Next: "Start the container again when you need the database.",
	})
	VolumeUnreadable = add(Message{
		Code: "MP216", Level: Refusal,
		What: "The image cannot read the volume.",
		Next: "Make sure that the volume works, then deploy again.",
	})

	LargeChangeFiles = add(Message{
		Code: "MP217", Level: Info,
		What: "The database has large change files, because a different image created it.",
		Data: "This has no effect on the data. With backups, an upload can block writes for a short time.",
		Next: "No action is necessary. For small files, copy the data to a new database.",
	})

	RootFolder = add(Message{
		Code: "MP218", Level: Refusal,
		What: "The database is in the top folder of the volume. PGDATA cannot name this folder.",
		Next: "Attach the volume at /var/lib/postgresql/data, set PGDATA to /var/lib/postgresql/data, then deploy again.",
	})
	JobsOff = add(Message{
		Code: "MP219", Level: Warning,
		What: "pg_cron is off, because the image did not find its database.",
		Data: "Scheduled jobs do not run. The image did not change them.",
		Next: "Correct the user and the database in the settings, then start the container again.",
	})

	BackupsNotReady = add(Message{
		Code: "MP301", Level: Refusal,
		What: "Backups are on, but this version of the image cannot make backups.",
		Next: "Remove the S3 settings to start without backups.",
	})
	BackupsOff = add(Message{
		Code: "MP302", Level: Warning,
		What: "Backups are off.",
		Data: "If you lose the volume, you lose all data.",
		Next: "Make your own copies with pg_dump. This version of the image cannot make backups.",
	})
	BackupUnknown = add(Message{
		Code: "MP303", Level: Refusal,
		What: "The volume is empty, and this version of the image cannot look for a backup in S3.",
		Next: "Attach the volume with the data. For a new and empty database, remove the S3 settings.",
	})
	RestoreNotReady = add(Message{
		Code: "MP401", Level: Refusal,
		What: "A backup exists, but this version of the image cannot restore it.",
		Next: "Deploy an image that can restore backups.",
	})
	AutoRestoreOff = add(Message{
		Code: "MP402", Level: Refusal,
		What: "The volume is empty, a backup exists, and the automatic restore is off.",
		Next: "Set AUTO_RESTORE to on to restore the backup, or attach the volume with the data.",
	})

	PasswordGenerated = add(Message{
		Code: "MP601", Level: Info,
		What: "The image generated a password. This connection text is for a container in the same app.",
		Data: "The log shows the password only this one time.",
		Next: "Copy the text now. To select your own password, set POSTGRES_PASSWORD.",
	})
	PasswordNotSet = add(Message{
		Code: "MP602", Level: Error,
		What: "The image could not set the password, because this user cannot log in to the database.",
		Data: "The data stays on the volume.",
		Next: "Set POSTGRES_USER to a user that exists, then deploy again.",
	})
	UserMissing = add(Message{
		Code: "MP603", Level: Warning,
		What: "The user in the settings cannot log in to this database.",
		Data: "All data is available for the other users.",
		Next: "Set POSTGRES_USER to a user that exists. The setting creates a user only in a new database.",
	})
	DatabaseMissing = add(Message{
		Code: "MP604", Level: Warning,
		What: "The database in the settings does not exist, or it does not accept connections.",
		Data: "All data is available in the other databases. The image did not create a database.",
		Next: "Set POSTGRES_DB to a database that exists, or create it. Then start the container again.",
	})
)

// All lists the catalogue, for the documentation and the tests.
var All []Message

func add(m Message) Message {
	if m.Level == Refusal {
		m.Data = Unchanged
	}
	All = append(All, m)
	return m
}

// Text returns the log lines of a message. Details are facts of this one
// event, for example the names of the wrong settings. They must not contain
// secrets. The only exception is PasswordGenerated.
func (m Message) Text(details ...string) string {
	var b strings.Builder
	line := func(format string, args ...any) {
		// A line break inside a detail must not create a line without a mark.
		text := strings.Join(strings.Fields(fmt.Sprintf(format, args...)), " ")
		b.WriteString(Mark + " " + text + "\n")
	}
	line("%s %s: %s", m.Level, m.Code, m.What)
	for _, d := range details {
		line("- %s", d)
	}
	line("Data: %s", m.Data)
	line("Next: %s", m.Next)
	return b.String()
}
