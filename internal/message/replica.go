package message

var (
	ReplicaPasswordShort = add(Message{
		Code: "MP501", Level: Refusal,
		What: "REPLICA_PASSWORD has fewer than 16 characters.",
		Next: "Use a separate random password of at least 16 characters for each primary.",
	})
	ReplicaPasswordIsName = add(Message{
		Code: "MP502", Level: Refusal,
		What: "REPLICA_PASSWORD contains the name of a secret.",
		Next: "Set REPLICA_PASSWORD to the value of the secret. Check the name in .env.",
	})
	ReplicaUnused = add(Message{
		Code: "MP503", Level: Warning,
		What: "REPLICA_PASSWORD has no effect because the database has no access from outside.",
		Data: "The database runs with the WAL limit for replication slots.",
		Next: "Check access from outside or remove REPLICA_PASSWORD.",
	})
	ReplicaCertificate = add(Message{
		Code: "MP504", Level: Warning,
		What: "The Ed25519 certificate prevents the replication login.",
		Data: "The database still accepts ordinary connections.",
		Next: "Use an RSA or ECDSA certificate for replication.",
	})
	ReplicaConflict = add(Message{
		Code: "MP505", Level: Warning,
		What: "A role or slot already uses the name magic_postgres_replica.",
		Data: "The image leaves it unchanged and permits no replication login.",
		Next: "Check the role and slot before you use REPLICA_PASSWORD.",
	})
	ReplicaLost = add(Message{
		Code: "MP506", Level: Warning,
		What: "The replication slot lost WAL at the limit. The replica needs a new copy.",
		Data: "The primary keeps its data.",
		Next: "Make a new copy on an empty volume.",
	})
	ReplicaLow = add(Message{
		Code: "MP507", Level: Warning,
		What: "The primary needs the space that the replication slot uses. The replica needs a new copy.",
		Data: "The primary drops the slot to free space.",
		Next: "Check the free space on the primary. Make a new copy on an empty volume.",
	})
	ReplicaBackups = add(Message{
		Code: "MP508", Level: Refusal,
		What: "REPLICA_OF makes this app a read-only replica, but the settings turn backups on. Only the primary makes backups.",
		Next: "Remove the S3 settings and BACKUPS from this app. Keep them on the primary.",
	})
	ReplicaRestore = add(Message{
		Code: "MP509", Level: Refusal,
		What: "REPLICA_OF makes this app a read-only replica, and a replica cannot restore a backup.",
		Next: "For a replica, remove the restore settings above. For a restore, remove REPLICA_OF and use a different volume.",
	})
	ReplicaNoPassword = add(Message{
		Code: "MP510", Level: Refusal,
		What: "REPLICA_OF has a value, but REPLICA_PASSWORD has none.",
		Next: "Set REPLICA_PASSWORD to the same value as on the primary.",
	})
	ReplicaVolume = add(Message{
		Code: "MP511", Level: Refusal,
		What: "The volume and REPLICA_OF do not match. A replica needs an empty volume, or its own complete copy.",
		Next: "Keep the volume and check REPLICA_OF. After promotion, create a new replica app with an empty volume.",
	})
	ReplicaIgnored = add(Message{
		Code: "MP512", Level: Warning,
		What: "Some settings have no effect on a read-only replica.",
		Data: "Users, passwords, and databases come from the primary.",
		Next: "Remove the settings above. Use the passwords of the primary.",
	})
	ReplicaWaits = add(Message{
		Code: "MP513", Level: Warning,
		What: "The copy cannot start, because the replica has no connection to the primary. The image tries again.",
		Data: "The volume has no database yet.",
		Next: "Correct the problem above. The copy then starts without a restart of this app.",
	})
	ReplicaInUse = add(Message{
		Code: "MP514", Level: Refusal,
		What: "A different replica is connected to the primary. Each primary has one replica at most.",
		Next: "Keep the other replica, or stop it first. Then start this container again.",
	})
	ReplicaCopying = add(Message{
		Code: "MP515", Level: Info,
		What: "The volume has no database, so the image copies the database of the primary.",
		Data: "The primary continues to accept writes.",
		Next: "Wait for the message MP520. Do not stop the container.",
	})
	ReplicaCopyContinues = add(Message{
		Code: "MP516", Level: Info,
		What: "The copy of the primary continues.",
		Data: "This app does not accept connections yet.",
		Next: "Wait for the message MP520.",
	})
	ReplicaCopied = add(Message{
		Code: "MP517", Level: Info,
		What: "The copy of the primary is complete.",
		Data: "The copy is on the volume. The next start does not copy again.",
		Next: "Wait for the message MP520.",
	})
	ReplicaCopyFailed = add(Message{
		Code: "MP518", Level: Error,
		What: "The copy of the primary failed.",
		Data: "The primary did not lose data. No database starts from an incomplete copy.",
		Next: "Correct the problem above, then start the container again.",
	})
	ReplicaCopyStopped = add(Message{
		Code: "MP519", Level: Info,
		What: "The container stopped before the copy of the primary was complete.",
		Data: "The primary did not lose data. No database starts from an incomplete copy.",
		Next: "Start the container again. The copy then starts from zero.",
	})
	ReplicaReady = add(Message{
		Code: "MP520", Level: Info,
		What: "The read-only replica accepts connections from the containers in the same app.",
		Data: "It can be behind the primary. Only the primary runs scheduled jobs and makes backups.",
		Next: "Connect with a user, a password, and a database of the primary. Give clients a user without administrator rights.",
	})
	ReplicaUser = add(Message{
		Code: "MP521", Level: Error,
		What: "POSTGRES_USER is not an administrator of the primary who can log in, so the replica does not start.",
		Data: "The complete copy stays on the volume.",
		Next: "Set POSTGRES_USER to the same value as on the primary, then start the container again.",
	})
	ReplicaStopped = add(Message{
		Code: "MP522", Level: Error,
		What: "The image cannot confirm standby mode and stops PostgreSQL on the replica.",
		Data: "You lose any rows that clients write after promotion. Promotion does not affect the primary.",
		Next: "Create a new replica app with an empty volume. Give readers a user without administrator rights.",
	})
	ReplicaDisplaced = add(Message{
		Code: "MP523", Level: Warning,
		What: "Another replica uses the replication slot on the primary.",
		Data: "This replica stays in standby mode. Its data can be old.",
		Next: "Use the connected replica for reads. Keep only one replica for each primary.",
	})
	ReplicaOffline = add(Message{
		Code: "MP524", Level: Warning,
		What: "The replica cannot confirm the identity of the primary at startup.",
		Data: "The replica starts with its existing copy. Its data can be old.",
		Next: "Correct the problem above. Postgres tries to connect again.",
	})
	ReplicaIdentity = add(Message{
		Code: "MP525", Level: Refusal,
		What: "REPLICA_OF points to a different database. Its system identifier does not match the copy on this volume.",
		Next: "Set REPLICA_OF to the primary of this replica. For a different primary, use an empty volume.",
	})
	ReplicaAway = add(Message{
		Code: "MP526", Level: Warning,
		What: "The read-only replica has no connection to the primary. The image tries again.",
		Data: "The replica gives old data until it connects.",
		Next: "Correct the problem above. The replica then continues without a restart of this app.",
	})
	ReplicaOutdated = add(Message{
		Code: "MP527", Level: Warning,
		What: "The replica cannot continue from the primary. It needs a new copy.",
		Data: "The replica gives old data. The image deletes nothing.",
		Next: "Start a new replica app with an empty volume. Move the clients to it, then delete this app.",
	})
	ReplicaBehindSetting = add(Message{
		Code: "MP528", Level: Warning,
		What: "The replica applies no more changes, because a PostgreSQL setting is smaller than on the primary.",
		Data: "The replica gives old data.",
		Next: "Set at least the value of the primary in POSTGRES_CONFIG of the replica. This starts the app again.",
	})
	ReplicaSetting = add(Message{
		Code: "MP529", Level: Error,
		What: "The replica cannot start, because a PostgreSQL setting is smaller than on the primary.",
		Data: "The complete copy stays on the volume.",
		Next: "Set at least the value of the primary in POSTGRES_CONFIG of the replica. This starts the app again.",
	})
	ReplicaNoSpace = add(Message{
		Code: "MP530", Level: Error,
		What: "The volume is too small for the copy of the primary.",
		Data: "The primary did not lose data. No database starts from an incomplete copy.",
		Next: "Use a volume of the same size as on the primary, or a larger one. Then start the container again.",
	})
	ReplicaLink = add(Message{
		Code: "MP531", Level: Refusal,
		What: "The path to the replica has a symbolic link or a file. The image changed nothing.",
		Next: "Use an empty volume at /var/lib/postgresql without this link or file. Keep the files behind the link.",
	})
)
