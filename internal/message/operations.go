package message

// The messages about the webhook, and about the commands in the console. MP701
// is the code of the test call, which is never in the log.
var (
	CommandsOff = add(Message{
		Code: "MP702", Level: Warning,
		What: "The commands in the console do not work.",
		Data: "This has no effect on the database or on the backups.",
		Next: "Correct the problem above, then start the container again.",
	})
	WebhookMissed = add(Message{
		Code: "MP703", Level: Warning,
		What: "The webhook did not get an event.",
		Data: "This has no effect on the database. The log has all events.",
		Next: "Correct the problem above, then run `magic-postgres test webhook` in the console.",
	})
	CommandFailed = add(Message{
		Code: "MP704", Level: Warning,
		What: "The image could not answer a command from the console.",
		Data: "This has no effect on the database.",
		Next: "Run the command again. If this continues, report the problem.",
	})

	// The next ones are answers in the console, and never in the log.
	NoAnswer = add(Message{
		Code: "MP705", Level: Warning,
		What: "The command has no result.",
		Data: "The command did not change your data.",
		Next: "Correct the problem above, then run the command again.",
	})
	BackupAccepted = add(Message{
		Code: "MP706", Level: Info,
		What: "The image accepted the request for a backup.",
		Data: "There is no new backup yet.",
		Next: "Run `magic-postgres status` until the request is done.",
	})
	BackupAsked = add(Message{
		Code: "MP707", Level: Info,
		What: "A backup already waits or runs, so this request adds nothing.",
		Data: "There is no new backup yet.",
		Next: "Run `magic-postgres status` to see the result.",
	})
	BackupNotNow = add(Message{
		Code: "MP708", Level: Warning,
		What: "The image does not make a backup now.",
		Data: "The database and the backups did not change.",
		Next: "Read the reason above.",
	})
	WebhookWorks = add(Message{
		Code: "MP709", Level: Info,
		What: "The webhook accepted the test call.",
		Data: "This has no effect on the database.",
		Next: "Make sure that you see the event `webhook_test`.",
	})
	WebhookOff = add(Message{
		Code: "MP710", Level: Warning,
		What: "There is no webhook.",
		Data: "The events are only in the log.",
		Next: "Set WEBHOOK_URL, then start the container again.",
	})
	WebhookFails = add(Message{
		Code: "MP711", Level: Warning,
		What: "The test call to the webhook failed.",
		Data: "This has no effect on the database. The events are still in the log.",
		Next: "Correct the problem above, then run the command again.",
	})
	// The log has this one too, if the container starts with a wrong command.
	CommandUnknown = add(Message{
		Code: "MP712", Level: Warning,
		What: "The image does not have this command, and started nothing.",
		Data: "This has no effect on the database.",
		Next: "Use a command from the list below.",
	})
)
