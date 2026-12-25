package message

// The messages about a recovery that an operator approves. The image itself
// only checks an approval: it has no proof that the old instance ended.
var (
	ApprovalOffered = add(Message{
		Code: "MP416", Level: Warning,
		What: "The volume is empty, and S3 has a backup. Only an operator can approve a recovery to this volume.",
		Data: "The image wrote only the ID of the approval to the volume. The backups did not change.",
		Next: "First look for the old volume. Before you set the approval, stop the old instance, and make sure that it cannot start again.",
	})
	ApprovalWrong = add(Message{
		Code: "MP417", Level: Refusal,
		What: "The image does not accept the approval in the settings.",
		Next: "Remove RESTORE_APPROVAL, and start again. If this volume can have an approval, the log then shows it.",
	})
	ApprovalNotReady = add(Message{
		Code: "MP418", Level: Refusal,
		What: "The approval fits this volume, but this version of the image cannot restore with it.",
		Next: "Attach the old volume if you have it. If not, keep this volume and the backups, and wait for an image that can restore.",
	})
	ApprovalNoBackup = add(Message{
		Code: "MP419", Level: Refusal,
		What: "The settings have an approval for a recovery, but the place in S3 has no backup.",
		Next: "Make sure that BACKUP_NAME and the S3 settings are correct. For a new and empty database, remove RESTORE_APPROVAL.",
	})
	ApprovalNeeded = add(Message{
		Code: "MP420", Level: Refusal,
		What: "The volume is empty, and a restore needs the approval of an operator. No other setting replaces it.",
		Next: "Attach the volume with the data. If it is lost, follow the message MP416 in this log.",
	})
)
