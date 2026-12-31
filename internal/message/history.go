package message

// The messages about the timeline history in the backup location. The restore
// needs it. See restore.Lineage.
var (
	HistoryRepaired = add(Message{
		Code: "MP326", Level: Info,
		What: "The backup location in S3 had no timeline history of an earlier restore. The image copied it from the volume.",
		Data: "The image read the copy in S3 again, and it is correct. No existing file in S3 changed.",
		Next: "No action is necessary. Keep BACKUP_NAME.",
	})
	HistoryWrong = add(Message{
		Code: "MP327", Level: Warning,
		What: "The timeline history in the backup location is missing or wrong. If you lose the volume, the image cannot restore from this location.",
		Data: "The database runs. The data on the volume did not change. No existing file in S3 changed.",
		Next: "Keep the volume, and do the step for the cause above.",
	})
)

// HistoryCause is why the image did not repair the timeline history.
type HistoryCause struct {
	// Text is a detail of the message, and Step is what to do next.
	Text, Step string
}

var (
	HistoryConflict = HistoryCause{
		Text: "The cause is a conflict: the backup location does not match the timeline history on the volume.",
		Step: "Keep the volume. Set BACKUP_NAME to a new, random backup ID. Then wait for the message MP308.",
	}
	// HistoryConflictName is for backups that an older image encrypted with the name
	// of a secret. In a new location, this name does not encrypt.
	HistoryConflictName = HistoryCause{
		Text: HistoryConflict.Text,
		Step: "Keep the volume. A new BACKUP_NAME alone turns the encryption off. " +
			"So set a new, real BACKUP_PASSPHRASE and a new, random BACKUP_NAME together. Then wait for the message MP308.",
	}
	// HistoryConflictOnly is for a volume that cannot give a new location the history.
	HistoryConflictOnly = HistoryCause{
		Text: "The cause is a conflict: the history file in S3 is wrong, and the volume has no valid one.",
		Step: HistoryNoSource.Step,
	}
	HistoryNoSource = HistoryCause{
		Text: "The cause is no source: the backup location needs a history file, but the volume has no valid one.",
		Step: "Keep the volume, and export your data with pg_dump. A new BACKUP_NAME does not help.",
	}
	HistoryUpload = HistoryCause{
		Text: "The cause is the upload: the image could not copy the history file to S3, or check it there.",
		Step: "Keep the volume. Make sure that S3 works, and that the key can write. Then start the container again.",
	}
)

// For returns the message with the step for one cause.
func (m Message) For(c HistoryCause) (Message, string) {
	m.Next = c.Step
	return m, c.Text
}
