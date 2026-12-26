# What is supported

This page is for the private candidate image `f9a7b1613b1c`, from commit `10e3089`. The old test image `e8159a0` can do less: see the [README](../README.md).

| Proof | Meaning |
|---|---|
| **Candidate** | A run with this image and test data on Magic Containers, on 25 December 2026. The region is DE, if the row names no other one. |
| **Local** | Tests with the real image, on a local computer with an S3 stand-in |
| **Old image** | A run on Magic Containers with the image `e8159a0`. It proves nothing about a newer image. |

Most cases ran one to four times. The numbers are measurements, and no guarantee. The [test evidence](maintainers/release-gates.md#evidence-ledger) has the runs.

## Supported

| Subject | Proof |
|---|---|
| Start without settings, with a generated password | Candidate, local |
| [Quick start](../README.md#quick-start) with the sidecar and the standalone template | Candidate, four starts. First query after 22 to 35 seconds, and first backup after 28 to 53 seconds. |
| Restart, and stop and start, on the same volume | Candidate, local |
| Clean stop in the 30 seconds of the platform | Candidate, in SE: 3.3 and 5.4 seconds, with 50 updates each second |
| Crash on the same volume | Local, old image |
| Warning about a missing volume, `MP206` | Candidate, local |
| Warning about an almost full volume, `MP316`, also with `BACKUPS=off` | Local |
| App and database in one pod, with a password | Candidate, local |
| Backups to Bunny Storage, also with a passphrase | Candidate with a passphrase, local. Without a passphrase: old image. |
| Writes continue without S3 | Candidate, local. The live test closed S3 for a little more than 1 minute, only in its own container. A long outage is not tested there. |
| Refusal of an empty volume if a backup exists | Candidate, local |
| Restore of the newest data, a moment, or a copy, after an [approval](restore.md) | Candidate, local. Up to 490 MB of data: see [the times](restore.md#how-long-it-takes). |
| Refusal of the old volume while a restore is open, and after it | Local |
| Deletion of [old backups](backups.md#old-backups), up to 100 GB of backups | Local. On Bunny Storage, only [the same code outside of the image](backups.md#what-is-tested). |
| Update and rollback with the same major version of Postgres, without load | Candidate, from `e8159a0` and back. Without the database: 3 to 5 seconds without backups, and 34 to 36 seconds with backups and an app in the pod. |
| Update and rollback after a crash, during an S3 outage, or during the first full backup | Local |
| Volume of `postgres:19-trixie` | Local |
| Import from and export to a normal Postgres with `pg_dump` | Local. The export, and the import from version 18, had one manual check. |
| All extensions in [the list](extensions.md#list) | Local, also after a restore of the newest data. Candidate, after a restore, an update, and a rollback: only `amcheck`, `hstore`, `pg_trgm`, `postgis`, and `vector`. |
| Scheduled jobs run again after a restore, and stay off in a copy | Candidate, local |
| [Access from outside](outside.md) with TLS, a password, and a list of IPv4 addresses | Candidate, local |
| [Automatic certificate](outside.md#certificate) from Let's Encrypt for the public address, without a setting | Local, only with a test authority. **No live proof yet.** Candidate: one certificate from the test directory, with settings that do not exist any more. |
| [Webhook](webhook.md) | Local |
| Status command | Candidate, local |

## Not supported

### Safety and recovery

| Not supported | What to do instead |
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

| Not supported | What to do instead |
|---|---|
| Update to a new major version of Postgres. The image refuses with `MP203`. | Export with `pg_dump` from the old image. Import into a new database. |
| The way back to `e8159a0` after a restore with an approval. The old image refuses the volume with `MP409`, and nobody can connect. The data stays. | Use the newer image again. Only local tests showed both. |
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
| Short write times at each moment. See [Write times](#write-times). | Load data outside of busy hours. In your app, set a timeout of 30 seconds or more for writes. |
| Fast return after a crash. The platform started the container again after 12 to 62 seconds, in 12 tests with the old image in SE. Postgres then needed 2 to 9 seconds. | Your app must connect again itself. |
| Settings that follow the memory and the CPU | Set the values in `POSTGRES_CONFIG`. |
| Health checks of the platform. They can stop a long restore. | Use no health check. Use the webhook, and a query from your app. |
| Connection pool in the image | Use the pool of your app. |
| Webhook to a private address or with plain HTTP | Use a public address with HTTPS. |
| The public address in the connection text of the log | Copy it from the platform. The image uses it only for the certificate. |
| Protection of a public address from DDoS attacks. Anycast has none. | Use the sidecar, without a public endpoint. |
| A volume directly at `PGDATA` | Attach it at `/var/lib/postgresql`. |
| Release notes, a support period, and a private address for security reports | Nothing. There is no public release. |

### Write times

A volume writes about 10 MB each second, so a write sometimes waits. The candidate ran one time in SE, with a load of 900,000 rows, and then 50 updates each second:

| Time | Longest wait |
|---|---|
| Directly after the load, 5 minutes | 10.0 seconds |
| The next 30 minutes | 8.4 seconds, during an automatic `ANALYZE` 14 minutes after the load |

In these 30 minutes, 95% of the updates needed less than 0.2 seconds, and 99% less than 2.6 seconds. No slow write waited for the backups.

The documented limits are 4 seconds in normal operation, and 16 seconds during and directly after a large load. They come from the old image. **The 8.4 seconds are above the first limit.**

## Not tested

These can work. Do not depend on them before your own test.

| Subject | What we know |
|---|---|
| Failure of a real computer of the platform | We cannot cause one. The platform then gives an empty volume, and you approve a restore. |
| The largest loss of writes after a crash | The target is 1 minute at most while S3 works. Three crashes of Postgres with the candidate lost 0.1, 4.9, and 25.2 seconds. This is [no upper limit](restore.md#what-you-can-lose). |
| Refusal of a second pod on the same volume, `MP208` | The candidate refused a second start in the same container. In the updates, the platform itself did not start the second container. |
| Two databases in one app, or two copies with the same `BACKUP_NAME` | Use one app and one storage zone for each database. |
| Deletion of old backups by the image itself on Bunny Storage, and after 14 real days | Look for `MP317` and `MP318`, and at the size of the storage zone. |
| Larger volume for an existing database | Make a backup first, and wait for `MP308`. |
| Restore of more than 10 GB | Nobody finished a larger one yet. |
| Restore of more than 490 MB by the image itself | A test helper restored 10 GB from the backups of the candidate. |
| Copy of a database that works at the same time | The live test stopped the original first. |
| Drivers for Node.js, Python, PHP, Ruby, and Java | The tests use only `psql` and the Go driver `pgx`. |
| Import from a managed service | Its extensions, users, and rights can be different. Try the import with a copy. |
| Automatic certificate from Let's Encrypt, its renewal, and a domain name | Only local tests with a test authority. No test got a certificate from the production directory. `sslmode=require` works also without a valid certificate. If your clients check the server, use your own certificate. |
| Your own certificate with a chain of several certificates, and the template with a public endpoint | The live test had one certificate, and its own configuration. |
| Update or rollback under load, or during a restore | Stop the writes. Wait until `magic-postgres status` shows no waiting changes and no running backup. |
| Update or rollback on Magic Containers after a crash, during an S3 outage, or during a backup | Only local tests. Do the same. |
| Update from each older image | Only `e8159a0` and the candidate are compared. Both have Postgres 19.0. Make a backup before an update. |
| The time until the database returns after an image with a wrong major version | The image refuses with `MP203`. Nobody measured the way back on Magic Containers. |
| Clean stop during a large load | If Postgres needs more than 30 seconds, the platform ends it. The next start then repairs the database. |
| `alter extension ... update` | No test updates an extension from an older image. Make a copy with `pg_dump` first. |
| Restore without `POSTGRES_PASSWORD` | The restore tests always set it. Set it for a restore. |
| Many connections, long transactions, large sorts, and cleanup of large tables | The image has no own tests for them. |
| Other regions than DE, SE, and AMS | Use the same region for the app and its storage zone. |
| Weeks of operation | No app runs all the time, and no weekly restore test exists. |
