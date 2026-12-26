# What works

This project is an alpha and an experiment. It is not for production, and bunny.net does not support or maintain it. This page shows what the tests proved, and no more.

| Group | Meaning |
|---|---|
| [Tested on Magic Containers](#tested-on-magic-containers) | It passed there with test data, and most of it also in local tests. These runs used builds from before `19.0-v1`. The region is DE, if the row names no other one. |
| [Tested only locally](#tested-only-locally) | It passed with the real image on a local computer, with a stand-in for the storage. |
| [Does not work](#does-not-work) | The image cannot do it, or refuses it. |
| [Not tested](#not-tested) | It can work, but nobody proved it. |

Most cases ran one to four times. The numbers are measurements, and no guarantee.

## Tested on Magic Containers

| Subject | What the tests showed |
|---|---|
| Start without settings, with a generated password | The password is in the log one time, and works. |
| [Quick start](../README.md#quick-start) with the sidecar and the standalone template | Seven starts. First query after 19 to 36 seconds, and first backup visible after 26 to 41 seconds. |
| Restart, and stop and start, on the same volume | All rows stay. |
| Clean stop in the 30 seconds of the platform | In SE: 3.3 and 5.4 seconds, with 50 updates each second |
| Crash of Postgres on the same volume | All confirmed rows stay. |
| Warning about a missing volume, `MP206` | It comes only without a volume. |
| App and database in one pod, with a password | A wrong password is refused. |
| Backups to Bunny Storage, with and without a passphrase | Both could be restored. |
| Writes continue without S3 | The tests closed S3 only in their own container, for some minutes at most. A real outage of Bunny Storage is not tested. |
| Refusal of an empty volume if a backup exists | `MP420` |
| Restore of the newest data, a moment, or a copy, after an [approval](restore.md) | With up to 490 MB of data: see [the times](restore.md#how-long-it-takes). |
| Refusal of the old volume while a restore is open, and after it | `MP409` |
| Update and rollback with the same major version of Postgres, without load | Without the database: 3 to 5 seconds without backups, and 34 to 36 seconds with backups and an app in the pod. |
| Update and rollback after a crash, and an update while S3 is closed | One or two runs. All confirmed rows stay. |
| The extensions `amcheck`, `hstore`, `pg_trgm`, `postgis`, and `vector` | They work after a restore, an update, and a rollback. |
| Scheduled jobs run again after a restore, and stay off in a copy | One run each |
| [Access from outside](outside.md) with TLS, a password, and a list of IPv4 addresses | With an own certificate. A client that is not on the list, a wrong password, and a connection without TLS are refused. |
| Status command | It shows the state of the database and of the backups. |
| [Webhook](webhook.md): the events `webhook_test`, `changes_wait`, and `changes_arrive` | They arrived at a public address. |

## Tested only locally

| Subject | What is open |
|---|---|
| [Automatic certificate](outside.md#certificate) from Let's Encrypt for the public address, its renewal, and a domain name | **No live proof yet.** The tests used a test authority. No test got a certificate from the production directory. The certificate needs one Anycast endpoint with the public ports 5432 and 80. |
| Deletion of [old backups](backups.md#old-backups), up to 100 GB of backups | **On Bunny Storage, an earlier build deleted the first old full backup, and then no more (`MP318`).** The backups that must stay did not change. The correction has no run there yet. Watch the size and the cost of the storage zone. |
| Warning about an almost full volume, `MP316`, also with `BACKUPS=off` | A full volume on the platform |
| Update and rollback during the first full backup | The same on the platform |
| Volume of `postgres:19-trixie` | The same on the platform |
| Import from and export to a normal Postgres with `pg_dump` | The export, and the import from version 18, had one manual check. |
| All other extensions in [the list](extensions.md#list) | The same on the platform. Locally, they also work after a restore of the newest data. |
| All other events of the [webhook](webhook.md) | The same on the platform |

## Does not work

### Safety and recovery

| Subject | What to do instead |
|---|---|
| Automatic restore, failover, and replicas | Stop the old instance. Then approve the [restore](restore.md). |
| Two instances of one database. The image finds a second one only on the same volume. | Run one instance. Approve only one volume. |
| Data without a volume. The image starts, and only warns with `MP206`. **A new container loses all data.** | Before you write data, make sure that the app has a volume at `/var/lib/postgresql`. |
| Restore without a volume | Attach an empty volume first. |
| Restore past a missing change file | Restore to a moment before the gap. |
| Cancel of a restore | Let it end, or give it up with a new approval. |
| Adoption of a copy. Its scheduled jobs stay off. | Run the commands of the jobs yourself. For an independent database, use `pg_dump` and a new database. **The import also starts the jobs.** |
| Copy with a read-only key, or from a different storage zone. **The copy uses the key of the original. This key can change and delete the backups of the original.** | Make a copy only in an app that you trust. If not, use `pg_dump` and a new database with its own storage zone. |
| Restore with tablespaces, or a copy with logical subscriptions | Do not use tablespaces. Remove the subscriptions before the backup, or use `pg_dump`. |
| Deletion of old backups above 100 GB of backups. All full backups count together. | Watch the size and the cost of the storage zone. |
| Protection of the backups from a person with the S3 key. This key can delete all of them. | Keep the key secret. Keep a copy from `pg_dump` in a different place. |
| S3 from a different provider | Use Bunny Storage, or set `BACKUPS=off` and make copies with `pg_dump`. |

### Versions and data from other systems

| Subject | What to do instead |
|---|---|
| Update to a new major version of Postgres. The image refuses with `MP203`. | Export with `pg_dump` from the old image. Import into a new database. |
| The way back to an older image after a restore with an approval. The older image can refuse the volume with `MP409`, and nobody can connect. The data stays. | Use the newer image again. Only local tests showed both. |
| Repair of indexes after a change of the operating system. The image refuses with `MP220`. | [Move the data](sort-order.md#move-the-data-mp220) with `pg_dump`. |
| Other values of `SORT_ORDER`. The image refuses with `MP209`. | Set the order in a query or a column, for example `order by name collate "sv-x-icu"`. |
| Import without downtime | Stop the writes, then use `pg_dump`. |
| Automatic update of an extension in your database, or a message about it | Follow [Extensions](extensions.md). |
| Extensions that are not in the list | Nothing. The image has no tool to add one. |
| Files in `/docker-entrypoint-initdb.d`, `POSTGRES_INITDB_ARGS`, and `--user` | See [Official Postgres image](official-image.md#ignored). |

### Operation

| Subject | What to do instead |
|---|---|
| Volumes above 100 GB. This is a limit of the platform. | Keep the database smaller, with free space for the changes. |
| Templates in the dashboard | Use the [templates](magic-containers.md) for the Bunny CLI. |
| Short write times at each moment. See [Write times](#write-times). | Load data outside of busy hours. In your app, set a timeout of 30 seconds or more for writes. |
| Fast return after a crash. The platform started the container again after 12 to 62 seconds, in 12 tests in SE. Postgres then needed 2 to 9 seconds. | Your app must connect again itself. |
| Settings that follow the memory and the CPU | Set the values in `POSTGRES_CONFIG`. |
| Health checks of the platform. They can stop a long restore. | Use no health check. Use the webhook, and a query from your app. |
| Connection pool in the image | Use the pool of your app. |
| Webhook to a private address or with plain HTTP | Use a public address with HTTPS. |
| The public address in the connection text of the log | Copy it from the platform. The image uses it only for the certificate. |
| Protection of a public address from DDoS attacks. Anycast has none. | Use the sidecar, without a public endpoint. |
| A volume directly at `PGDATA`. A new database refuses with `MP207`. An existing one starts, but each new container makes a new full backup. | Attach it at `/var/lib/postgresql`. |
| Release notes, and a private address for security reports | Nothing. This is an experiment. |

### Write times

A volume writes about 10 MB each second, so a write sometimes waits. A test ran in SE, with 3 new databases and the default settings. Each had a load of 900,000 rows, and then 50 updates each second. The table shows the highest value of the 3 databases:

| Time | 95% of the updates | 99% of the updates | Longest wait |
|---|---|---|---|
| Directly after the load, 5 minutes | Up to 6.1 seconds | Up to 8.9 seconds | 10.8 seconds |
| Normal operation, 17 minutes, after `ANALYZE` | Up to 0.02 seconds | Up to 1.4 seconds | 3.1 seconds |

**These numbers are no upper limits.** In this test, each update waited less than 16 seconds directly after the load, and less than 4 seconds in normal operation. But one update in an earlier run waited 8.4 seconds in normal operation, during an automatic `ANALYZE` 14 minutes after the load. The tests did not measure other writes during a load.

In normal operation in the earlier run, 95% of the updates needed less than 0.2 seconds, and 99% less than 2.6 seconds. No slow write waited for the backups.

Load data outside of busy hours. In your app, set a timeout of 30 seconds or more for writes.

## Not tested

These can work. Do not depend on them before your own test.

| Subject | What we know |
|---|---|
| Failure of a real computer of the platform | A test cannot cause one. The platform then gives an empty volume, and you approve a restore. |
| The largest loss of writes after a crash | The target is 1 minute at most while S3 works. Three crashes of Postgres lost 0.1, 4.9, and 25.2 seconds. This is [no upper limit](restore.md#what-you-can-lose). |
| Refusal of a second pod on the same volume, `MP208` | The image refused a second start in the same container. In the updates, the platform itself did not start the second container. |
| Two databases in one app, or two copies with the same `BACKUP_NAME` | Use one app and one storage zone for each database. |
| Deletion of old backups after 14 real days | Look for `MP317` and `MP318`, and at the size of the storage zone. |
| Larger volume for an existing database | Make a backup first, and wait for `MP308`. |
| Restore of a large database by the image itself | A test script restored 10 GB and 80 GB from the backups of the image. |
| Copy of a database that works at the same time | The test on the platform stopped the original first. |
| Drivers for Node.js, Python, PHP, Ruby, and Java | The tests use only `psql` and the Go driver `pgx`. |
| Import from a managed service | Its extensions, users, and rights can be different. Try the import with a copy. |
| Your own certificate with a chain of several certificates, and the template with a public endpoint | The test on the platform had one certificate, and its own configuration. |
| Update or rollback under load, or during a restore | Stop the writes. Wait until `magic-postgres status` shows no waiting changes and no running backup. |
| Update to a new minor version of Postgres, and from each older image | The tests compared only two builds, both with Postgres 19.0. Make a backup before an update. |
| The time until the database returns after an image with a wrong major version | The image refuses with `MP203`. Nobody measured the way back on Magic Containers. |
| Clean stop during a large load | If Postgres needs more than 30 seconds, the platform ends it. The next start then repairs the database. |
| `alter extension ... update` | No test updates an extension from an older image. Make a copy with `pg_dump` first. |
| Restore without `POSTGRES_PASSWORD` | The restore tests always set it. Set it for a restore. |
| Many connections, long transactions, large sorts, and cleanup of large tables | The image has no own tests for them. |
| Other regions than DE, SE, and AMS | Use the same region for the app and its storage zone. |
| Weeks of operation | No app runs all the time, and no weekly restore test exists. |
