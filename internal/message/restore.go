package message

// The messages of a restore. MP402 is in the list of all messages. MP401 and
// MP403 are from an older version. Do not use them again.
var (
	RestoreNeedsBackups = add(Message{
		Code: "MP404", Level: Refusal,
		What: "The settings ask for a restore, but backups are off.",
		Next: "Set BACKUPS to auto or on, then start the container again.",
	})
	RestoreInterrupted = add(Message{
		Code: "MP405", Level: Refusal,
		What: "An earlier restore on this volume did not end, and the image does not find its backup.",
		Next: "Correct the S3 settings, BACKUP_NAME, and RESTORE_FROM, then start the container again.",
	})
	Restoring = add(Message{
		Code: "MP406", Level: Info,
		What: "The volume is empty, so the image restores the database from S3.",
		Data: "The volume has no database until the restore is complete. The backups do not change.",
		Next: "Wait for the message MP407. Do not stop the container.",
	})
	Restored = add(Message{
		Code: "MP407", Level: Info,
		What: "The restore is complete. Postgres replayed the WAL up to the end above, and stopped cleanly.",
		Data: "Changes that did not reach S3 are lost. The image cannot see if there were any.",
		Next: "Wait for the message MP201. Then remove RESTORE_APPROVAL, because it does not work again.",
	})
	RestoreFailed = add(Message{
		Code: "MP408", Level: Error,
		What: "The image did not restore the database, so nobody can connect.",
		Data: "The volume has no database. The backups in S3 did not change.",
		Next: "Do not delete the backups. Correct the problem above, remove RESTORE_APPROVAL, and start the container again. The log then shows the approval for a new restore.",
	})
	RestoreUnsettled = add(Message{
		Code: "MP409", Level: Error,
		What: "The database is on the volume, but the record of its restore is not clear. So nobody can connect.",
		Data: "The data stays on the volume.",
		Next: "Do not delete the volume or the backups. Correct the problem above, then start the container again.",
	})
	RestoreContinues = add(Message{
		Code: "MP410", Level: Info,
		What: "The restore continues.",
		Data: "The volume has no database until the restore is complete.",
		Next: "Wait for the message MP407.",
	})
	CopyHeld = add(Message{
		Code: "MP411", Level: Warning,
		What: "This database is a copy, so its scheduled jobs are off.",
		Data: "All data is available. The copy has its own backup location in S3.",
		Next: "If you need a job, run its command yourself. This version cannot turn the jobs of a copy on.",
	})
	RestoreStopped = add(Message{
		Code: "MP412", Level: Info,
		What: "The container stopped during the restore.",
		Data: "The volume has no database. The backups in S3 did not change.",
		Next: "Start the container again. The restore then starts from zero.",
	})
	PlaceRestored = add(Message{
		Code: "MP413", Level: Refusal,
		What: "S3 has no backup, but it has the record of a restore. So the image creates no empty database.",
		Next: "Attach the volume with the data, or set BACKUP_NAME to a new, random backup ID.",
	})
	RestoreWaits = add(Message{
		Code: "MP414", Level: Warning,
		What: "One WAL segment is missing in S3, but there are later changes. The image checks S3 again for 2 minutes.",
		Data: "The volume and the backups do not change.",
		Next: "Wait. The missing segment can still arrive.",
	})
	RestoreGap = add(Message{
		Code: "MP415", Level: Refusal,
		What: "The image does not restore the database, because a WAL segment is missing in S3 before later changes.",
		Next: "Do not delete the backups. To accept the loss of all later changes, set RESTORE_TO to a time before the gap.",
	})
	RestoredWAL = add(Message{
		Code: "MP421", Level: Info,
		What: "In the old database, pg_wal was a link. It is now a normal directory in the database directory.",
		Data: "The WAL is now on the volume of the database. The restore did not create the old link target.",
		Next: "If the WAL had its own volume, make sure that the database volume has sufficient space for it.",
	})
)
