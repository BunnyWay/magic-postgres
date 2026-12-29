package message

// The messages about a recovery that an operator approves. MP418 is from an older
// version. Do not use it again.
var (
	ApprovalOffered = add(Message{
		Code: "MP416", Level: Warning,
		What: "The volume is empty, and S3 has a backup. Only an operator can approve a recovery to this volume.",
		Data: "The image wrote only the ID of the approval to the volume. The backups did not change.",
		Next: "First look for the old volume. If it is lost, stop the old instance, and make sure that it cannot start again. Then set the approval, and start the container again with this volume.",
	})
	ApprovalWrong = add(Message{
		Code: "MP417", Level: Refusal,
		What: "The image does not accept the approval in the settings.",
		Next: "Remove RESTORE_APPROVAL, and start again. If this volume can have an approval, the log then shows it.",
	})
	ApprovalNoBackup = add(Message{
		Code: "MP419", Level: Refusal,
		What: "The settings have an approval for a recovery, but the backup location in S3 has no backup.",
		Next: "Make sure that BACKUP_NAME and the S3 settings are correct. For a new and empty database, remove RESTORE_APPROVAL.",
	})
	ApprovalNeeded = add(Message{
		Code: "MP420", Level: Refusal,
		What: "The volume is empty, and a restore needs the approval of an operator. No other setting replaces it.",
		Next: "Attach the volume with the data. If it is lost, follow the message MP416 in this log.",
	})
)
