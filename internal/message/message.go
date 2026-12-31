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
// 1 settings, 2 start, 3 backup, 4 restore, 5 replication, 6 access, 7 alerts.
var (
	SettingsWrong = add(Message{
		Code: "MP101", Level: Refusal,
		What: "The database does not start, because some settings are wrong.",
		Next: "Correct the settings above, then start the container again.",
	})
	SettingUnknown = add(Message{
		Code: "MP102", Level: Warning,
		What: "Some settings have an unknown name. The image ignores them.",
		Data: "This has no effect on the data.",
		Next: "Correct or remove the names above.",
	})

	SettingsUnused = add(Message{
		Code: "MP103", Level: Warning,
		What: "Some settings have no effect, because the app has no Anycast address for Postgres.",
		Data: "The image requests no certificate.",
		Next: "Add an Anycast endpoint with the ports 5432 and 80 on Magic Containers, or remove the settings above.",
	})
	OfficialIgnored = add(Message{
		Code: "MP104", Level: Warning,
		What: "The image ignores some options of the official Postgres image.",
		Data: "The options above have no effect.",
		Next: "Remove them. Use POSTGRES_CONFIG for the configuration, and SQL for your first tables.",
	})
	PasswordIsName = add(Message{
		Code: "MP105", Level: Refusal,
		What: "POSTGRES_PASSWORD is the name of a secret, and not its value. The file .env did not have this secret when the CLI sent the settings.",
		Next: "Give each setting above its real value. On Magic Containers, send it with bunny apps env push. If this is the real password of an existing database, remove the setting. The database keeps its password.",
	})

	Ready = add(Message{
		Code: "MP201", Level: Info,
		What: "The database accepts connections from the containers in the same app.",
		Data: "All data is available.",
		Next: "If there is a connection string above, connect with it.",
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
		Next: "Set PGDATA to the folder above, then start the container again.",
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
		Next: "Move the volume to /var/lib/postgresql. On Magic Containers, use Manage mounts in the dashboard. A deploy does not move it.",
	})
	VolumeInUse = add(Message{
		Code: "MP208", Level: Refusal,
		What: "A different container uses the volume.",
		Next: "Stop the other container. Run only one instance of this image for each volume.",
	})
	SortOrderNotReady = add(Message{
		Code: "MP209", Level: Refusal,
		What: "This version of the image creates databases only with the builtin collation provider.",
		Next: "Remove SORT_ORDER. You can select a collation for each column or query.",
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
		Next: "Correct the problem above, then start the container again. The creation then starts from zero.",
	})
	StoppedAlone = add(Message{
		Code: "MP212", Level: Error,
		What: "Postgres stopped unexpectedly.",
		Data: "The data stays on the volume. Postgres runs crash recovery at the next start.",
		Next: "Read the Postgres messages above this line, then start the container again.",
	})
	ConfigurationWrong = add(Message{
		Code: "MP213", Level: Refusal,
		What: "Postgres does not accept its configuration.",
		Next: "Correct POSTGRES_CONFIG or the command of the container, then start the container again.",
	})
	StartFailed = add(Message{
		Code: "MP214", Level: Error,
		What: "The image could not start the database.",
		Data: "The data stays on the volume.",
		Next: "Correct the problem above, then start the container again.",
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
		Next: "Make sure that the volume works, then start the container again.",
	})

	LargeChangeFiles = add(Message{
		Code: "MP217", Level: Info,
		What: "The database has large WAL segments, because a different image created it.",
		Data: "This has no effect on the data. With backups, an upload can block writes for a short time.",
		Next: "No action is necessary. For small segments, export the data and import it into a new database.",
	})

	RootFolder = add(Message{
		Code: "MP218", Level: Refusal,
		What: "The database is in the root folder of the volume. PGDATA cannot name this folder.",
		Next: "Attach the volume at /var/lib/postgresql/data, and set PGDATA to this folder. Then start the container again.",
	})
	JobsOff = add(Message{
		Code: "MP219", Level: Warning,
		What: "pg_cron is off, because the image did not find its database.",
		Data: "Scheduled jobs do not run. The image did not change them.",
		Next: "Correct the user and the database in the settings, then start the container again.",
	})

	SortOrderUnproven = add(Message{
		Code: "MP220", Level: Refusal,
		What: "The image cannot prove that text indexes match the collations of this system. Queries can miss rows.",
		Next: "Keep the volume. Start it with its old image, export the data with pg_dump, and import it into a new volume.",
	})
	SortOrderUnused = add(Message{
		Code: "MP221", Level: Warning,
		What: "Some collations in the database are from a different system. No index uses them.",
		Data: "The indexes are correct. If a new index uses such a collation, the next start refuses the database.",
		Next: "Before you use such a collation, run ALTER COLLATION with REFRESH VERSION for it.",
	})

	// MP320 is from an older version. Do not use it again.
	OthersFound = add(Message{
		Code: "MP321", Level: Warning,
		What: "The storage zone has other backups, but the image creates a new and empty database.",
		Data: "The other backups do not change. The new database has its own backup location in S3.",
		Next: "If you expected an empty database, do nothing. To replace a lost app, set BACKUP_NAME to its backup ID. To copy a database, set RESTORE_FROM to its backup ID. Both need a new and empty volume.",
	})
	OthersUnknown = add(Message{
		Code: "MP322", Level: Warning,
		What: "The image could not check the storage zone for other backups. It creates a new and empty database.",
		Data: "This has no effect on the new database.",
		Next: "If this app replaces a lost app, open the storage zone. The folder names in /magic-postgres are the backup IDs.",
	})

	ZoneWaiting = add(Message{
		Code: "MP323", Level: Warning,
		What: "The storage zone does not exist. A new zone can need some seconds, so the image tries again for up to one minute.",
		Data: "The existing data did not change.",
		Next: "If you made the zone now, wait. If not, make sure that S3_BUCKET has the name of the zone.",
	})

	EncryptionOff = add(Message{
		Code: "MP324", Level: Warning,
		What: "Backup encryption is off, because the settings have no passphrase.",
		Data: "Everybody who can read the storage zone can read your data in the backups.",
		Next: "To encrypt, set a real BACKUP_PASSPHRASE together with a new, random BACKUP_NAME. With only the passphrase, the next start refuses.",
	})
	EncryptionKnown = add(Message{
		Code: "MP325", Level: Warning,
		What: "The passphrase of the backups is the name of a secret, and not its value.",
		Data: "The backups continue, and a restore can read them. Everybody can know this name, so it does not protect them.",
		Next: "Keep BACKUP_PASSPHRASE for these backups. For a real passphrase, set it together with a new, random BACKUP_NAME.",
	})

	// MP301 said that the image cannot make backups. Do not use it again.
	BackupsOff = add(Message{
		Code: "MP302", Level: Warning,
		What: "Backups are off.",
		Data: "If you lose the volume, you lose all data.",
		Next: "Set the three S3 settings to turn backups on, or export your data with pg_dump.",
	})
	BackupUnknown = add(Message{
		Code: "MP303", Level: Refusal,
		What: "The volume is empty, and S3 can have a backup. With backups off, the image does not check S3.",
		Next: "Attach the volume with the data. For a new and empty database, remove the S3 settings.",
	})
	BackupUnreadable = add(Message{
		Code: "MP304", Level: Refusal,
		What: "Backups are on, but the image cannot read the backups in S3.",
		Next: "Correct the problem above, then start the container again.",
	})
	BackupWaiting = add(Message{
		Code: "MP305", Level: Warning,
		What: "S3 does not answer. The database starts when S3 answers.",
		Data: "The existing data did not change.",
		Next: "Wait. If this continues, make sure that S3_ENDPOINT is correct and that S3 works.",
	})
	BackupForeign = add(Message{
		Code: "MP306", Level: Refusal,
		What: "The backup location in S3 belongs to a different database.",
		Next: "Attach the volume of that database, or set BACKUP_NAME to a new, random backup ID.",
	})
	BackupUnclear = add(Message{
		Code: "MP307", Level: Refusal,
		What: "The backup location in S3 is in use, but it has no complete backup.",
		Next: "Attach the volume with the data, or set BACKUP_NAME to a new, random backup ID. Do not delete unknown files.",
	})
	BackupDone = add(Message{
		Code: "MP308", Level: Info,
		What: "A backup is complete, and the image found its files in S3.",
		Data: "S3 has the data up to the end of this backup. Only a restore proves that a backup is correct.",
		Next: "No action is necessary.",
	})
	BackupFailed = add(Message{
		Code: "MP309", Level: Warning,
		What: "The image could not make or confirm a backup. It tries again later.",
		Data: "The database continues to work. The newest changes can be without protection. The image did not delete a backup because of this.",
		Next: "Correct the problem above, then wait for the message MP308. If the log also has MP314, wait for MP315.",
	})
	BackupsImpossible = add(Message{
		Code: "MP310", Level: Error,
		What: "The image could not prepare the backups, so the database does not accept connections.",
		Data: "The data stays on the volume.",
		Next: "Correct the problem above, then start the container again.",
	})
	ChangesWait = add(Message{
		Code: "MP311", Level: Warning,
		What: "Some WAL segments wait too long for their upload to S3.",
		Data: "Their changes are only on the volume. If you lose the volume, you lose them.",
		Next: "Make sure that S3 works, and that the volume has free space. The image continues to try.",
	})
	ChangesArrive = add(Message{
		Code: "MP312", Level: Info,
		What: "WAL segments reach S3 again.",
		Data: "No WAL segment waits too long.",
		Next: "No action is necessary.",
	})
	ChangesMissing = add(Message{
		Code: "MP313", Level: Warning,
		What: "The image cannot prove that S3 has all WAL segments, so it makes a new full backup.",
		Data: "The database has all data. A restore to a time before the new backup can be impossible.",
		Next: "Wait for the message MP308.",
	})
	ChangesDropped = add(Message{
		Code: "MP314", Level: Warning,
		What: "S3 did not accept the WAL segments, and the volume was almost full. The image dropped the segments above without an upload.",
		Data: "The database has all data. If you lose the volume now, you lose all changes since the start of the gap.",
		Next: "Make sure that S3 works. The image then makes a new full backup. Wait for the message MP315.",
	})
	GapClosed = add(Message{
		Code: "MP315", Level: Info,
		What: "The backup tool read the new full backup, and found no error. It protects the database again.",
		Data: "A restore to a time in the gap is not possible.",
		Next: "No action is necessary.",
	})
	VolumeLow = add(Message{
		Code: "MP316", Level: Warning,
		What: "The volume is almost full.",
		Data: "Postgres stops when the volume is full. The data then stays on the volume.",
		Next: "Make the volume larger, or delete data that you do not need.",
	})
	BackupsDeleted = add(Message{
		Code: "MP317", Level: Info,
		What: "The image deleted backups that are older than BACKUP_DAYS.",
		Data: "The image checked all other backups before the deletion, and found them again after it.",
		Next: "No action is necessary.",
	})
	BackupsKept = add(Message{
		Code: "MP318", Level: Warning,
		What: "Some backups are older than BACKUP_DAYS, but the image does not delete them.",
		Data: "The database and the new backups continue to work. The storage and its cost grow until the reason above is gone.",
		Next: "Read the reason above, and watch the size of the storage zone. The image tries again after the next backup. Do not delete single files of the backups.",
	})
	DeletionWrong = add(Message{
		Code: "MP319", Level: Warning,
		What: "After a deletion of old backups, S3 is not as expected. The image deletes nothing more until its next start.",
		Data: "The database has all data. A restore can be impossible.",
		Next: "Do not delete the volume. Export your data with pg_dump, then check the backups.",
	})
	AutoRestoreOff = add(Message{
		Code: "MP402", Level: Refusal,
		What: "The volume is empty, a backup exists, and the automatic restore is off.",
		Next: "Attach the volume with the data. If it is lost, follow the message MP416 in this log.",
	})

	PasswordGenerated = add(Message{
		Code: "MP601", Level: Info,
		What: "The image generated a password. This connection string is for a container in the same app.",
		Data: "The log shows the password only this one time.",
		Next: "Copy the connection string now. To select your own password, set POSTGRES_PASSWORD.",
	})
	PasswordNotSet = add(Message{
		Code: "MP602", Level: Error,
		What: "The image could not set the password, because this user cannot log in to the database.",
		Data: "The data stays on the volume.",
		Next: "Set POSTGRES_USER to a user that exists, then start the container again.",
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
