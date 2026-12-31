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
)
