package message

// LockEmpty is a message about the lock file of Postgres.
var LockEmpty = add(Message{
	Code: "MP222", Level: Refusal,
	What: "The lock file of the database is empty. Its last start was interrupted, or a different server starts now.",
	Next: "Make sure that no server uses the volume. Then delete only this empty file, and start the container again.",
})
