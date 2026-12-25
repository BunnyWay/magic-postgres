package message

// VolumeUnclear is a message about a mount that hides what it is.
var VolumeUnclear = add(Message{
	Code: "MP223", Level: Warning,
	What: "The image cannot tell if a volume is attached. It continues as with a volume.",
	Data: "Without a volume, you lose all data when the container goes away.",
	Next: "Make sure that the app has a volume at /var/lib/postgresql.",
})

// LockEmpty is a message about the lock file of Postgres.
var LockEmpty = add(Message{
	Code: "MP222", Level: Refusal,
	What: "The lock file of the database is empty. Its last start was interrupted, or a different server starts now.",
	Next: "Make sure that no server uses the volume. Then delete only this empty file, and start the container again.",
})
