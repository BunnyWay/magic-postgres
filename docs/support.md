# What is supported

This page is for the next private test image. The old test image `e8159a0` can do less: see the [README](../README.md).

| Proof | Meaning |
|---|---|
| **Local** | Tests with the real image, on a local computer with an S3 stand-in |
| **Old image** | A run on Magic Containers with the image `e8159a0`. It proves nothing about a newer image. |

**"Old image" is `e8159a0`.** The restore and the access from outside ran on Magic Containers with a newer private candidate image. The [test evidence](release-gates.md#evidence-ledger) has the exact scope of each run.

## Supported

| Subject | Proof |
|---|---|
| Start without settings, with a generated password | Local |
| Restart, clean stop, and crash on the same volume | Local. Restart and stop: old image. |
| App and database in one pod, with a password | Local, old image |
| Backups to Bunny Storage, also with a passphrase | Local. Without a passphrase: old image. |
| Writes continue without S3 | Local, old image |
| Restore of the newest data, a moment, or a copy, after an [approval](restore.md) | Local, and Magic Containers with some MB of data. The old image cannot do it: a test helper restored up to 10 GB. |
| Deletion of [old backups](backups.md#old-backups), up to 100 GB of backups | Local |
| Update and rollback with the same major version of Postgres | Local, with two builds of the same Postgres version. **Only for a database without load, backups, and an app.** For the rest, see [Not tested](#not-tested). |
| Volume of `postgres:19-trixie` | Local |
| Import from and export to a normal Postgres with `pg_dump` | Local. The export, and the import from version 18, had one manual check. |
| All extensions in [the list](extensions.md#list) | Local. After an update and a rollback: only `amcheck`, `hstore`, `pg_trgm`, `postgis`, and `vector`. |
| [Access from outside](outside.md) with TLS, a password, and a list of addresses, IPv4 and IPv6 | Local. IPv4 also on Magic Containers, with the newer candidate image. |
| Certificate from an authority (ACME) | Local, with a test authority |
| [Webhook](webhook.md) and status command | Local |

## Not supported

### Safety and recovery

| Not supported | What to do instead |
|---|---|
| Automatic restore, failover, and replicas | Stop the old instance. Then approve the [restore](restore.md). |
| Two instances of one database. The image finds a second one only on the same volume. | Run one instance. Approve only one volume. |
| Warning about a missing volume on Magic Containers. **`MP206` does not appear there, and a new deployment deletes the data.** | Before you write data, make sure that the app has a volume at `/var/lib/postgresql`. |
| Refusal of the old volume while a restore to a moment is open | Keep the old instance stopped until `MP407`. |
| Restore without a volume | Attach an empty volume first. |
| Restore past a missing change file | Restore to a moment before the gap. |
| Cancel of a restore | Let it end, or give it up with a new approval. |
| Adoption of a copy. Its scheduled jobs stay off. | Run the commands of the jobs yourself. For an independent database, use `pg_dump` and a new database. **The import also starts the jobs.** |
| Copy with a read-only key, or from a different storage zone. **The copy uses the key of the original. This key can change and delete the backups of the original.** | Make a copy only in an app that you trust. If not, use `pg_dump` and a new database with its own storage zone. |
| Restore with tablespaces, or a copy with logical subscriptions | Do not use tablespaces. Remove the subscriptions before the backup, or use `pg_dump`. |
| Deletion of old backups above 100 GB of backups. All full backups count together. | Watch the size and the cost of the storage zone. |
| S3 from a different provider | Use Bunny Storage, or set `BACKUPS=off` and make copies with `pg_dump`. |

### Versions and data from other systems

| Not supported | What to do instead |
|---|---|
| Update to a new major version of Postgres. The image refuses with `MP203`. | Export with `pg_dump` from the old image. Import into a new database. |
| Repair of indexes after a change of the operating system. The image refuses with `MP220`. | [Move the data](sort-order.md#move-the-data-mp220) with `pg_dump`. |
| Other values of `SORT_ORDER`. The image refuses with `MP209`. | Set the order in a query or a column, for example `order by name collate "sv-x-icu"`. |
| Import without downtime | Stop the writes, then use `pg_dump`. |
| Automatic update of an extension in your database, or a message about it | Follow [Extensions](extensions.md). |
| Extensions that are not in the list | Nothing. The image has no tool to add one. |
| Files in `/docker-entrypoint-initdb.d`, `POSTGRES_INITDB_ARGS`, and `--user` | See [Official Postgres image](official-image.md#ignored). |

### Operation

| Not supported | What to do instead |
|---|---|
| Volumes above 100 GB. This is a limit of the platform. | Keep the database smaller, with free space for the changes. |
| Templates in the dashboard | Use the [templates](magic-containers.md) for the Bunny CLI. |
| Warning about an almost full volume with `BACKUPS=off`. `MP316` needs the backups. | Turn the backups on, or watch the free space yourself. |
| Short write times at each moment. A volume writes about 10 MB each second. In normal operation, a write can wait up to 4 seconds. During a large load, and until the automatic cleanup after it ends, it can wait up to 16 seconds. Measured with the old image. | Load data outside of busy hours. In your app, set a timeout of 30 seconds or more for writes. |
| Settings that follow the memory and the CPU | Set the values in `POSTGRES_CONFIG`. |
| Health checks of the platform. They can stop a long restore. | Use no health check. Use the webhook, and a query from your app. |
| Connection pool in the image | Use the pool of your app. |
| Webhook to a private address or with plain HTTP | Use a public address with HTTPS. |
| Detection of the public address | Copy it from the platform into your connection text. |
| A volume directly at `PGDATA` | Attach it at `/var/lib/postgresql`. |

## Not tested

These can work. Do not depend on them before your own test.

| Subject | What we know |
|---|---|
| Failure of a real computer of the platform | We cannot cause one. The platform then gives an empty volume, and you approve a restore. |
| Loss of writes after a crash on Magic Containers | The target is 1 minute at most while S3 works. Nobody measured it there. |
| Larger volume for an existing database | Make a backup first, and wait for `MP308`. |
| Restore of more than 10 GB | Nobody finished a larger one yet. |
| Drivers for Node.js, Python, PHP, Ruby, and Java | The tests use only `psql` and the Go driver `pgx`. |
| Import from a managed service | Its extensions, users, and rights can be different. Try the import with a copy. |
| IPv6 from the internet | Only local tests. Use IPv4. |
| Certificate from a real authority, and its renewal | Use your own certificate. |
| Update or rollback with backups on, or with an app in the same pod | This is the normal setup, but no test changes the image there. Make a backup first, and wait for `MP308`. Keep the old digest. |
| Update or rollback under load, after a crash, while changes wait for S3, or during an S3 outage, a restore, or a backup | The tests restart only the same image in these cases. Stop the writes. Wait until `magic-postgres status` shows no waiting changes and no running backup. |
| Update from each older image | Only two builds are compared. Make a backup before an update. |
| Extensions after a restore, except `pg_cron` in a copy | A restore copies all files of the database. Test your queries after it. |
| `alter extension ... update` | No test updates an extension from an older image. Make a copy with `pg_dump` first. |
| Restore without `POSTGRES_PASSWORD` | The restore tests always set it. Set it for a restore. |
| Many connections, long transactions, large sorts, and cleanup of large tables | The image has no own tests for them. |
| Weeks of operation | No app runs all the time, and no weekly restore test exists. |
