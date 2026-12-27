# What works

Magic Postgres is not an official bunny.net project at the moment, so nobody commits to support, maintenance, or a response time. It is tested, and you can use it. For a problem or a question, open an [issue](https://github.com/BunnyWay/magic-postgres/issues). This page shows what the tests proved, and no more.

| Group | Meaning |
|---|---|
| [Tested on Magic Containers](#tested-on-magic-containers) | It passed there with test data, and most of it also in local tests. The region is DE, if the row names no other one. An "earlier build" is an image from before `19.0-v1`: this version has no newer value. |
| [Tested only locally](#tested-only-locally) | It passed with the real image on a local computer, with a stand-in for the storage. |
| [Does not work](#does-not-work) | The image cannot do it, or refuses it. |
| [Not tested](#not-tested) | It can work, but nobody proved it. |

Most cases ran one to four times. The numbers are measurements, and no guarantee.

## Tested on Magic Containers

| Subject | What the tests showed |
|---|---|
| Start without settings, with a generated password | The password from the log works, and a wrong one is refused. |
| First deploy with the [sidecar and the standalone template](magic-containers.md#deploy-with-a-template) | Three starts, with the copied templates. First query after 19 to 25 seconds, and first backup visible after 23 to 32 seconds. |
| Restart, and stop and start, on the same volume | All rows stay. |
| Clean stop in the 30 seconds of the platform | 2.3 seconds, during writes. An earlier build in SE: 3.3 and 5.4 seconds, with 50 updates each second. |
| Crash of Postgres on the same volume | All confirmed rows stay. |
| Warning about a missing volume, `MP206` | It comes only without a volume. |
| Your app and the database as two containers of one app, with a password | A wrong password is refused. |
| Backups to Bunny Storage, with and without a passphrase | Both could be restored. |
| Writes continue without S3 | The tests closed S3 only in their own container, for some minutes at most. A real outage of Bunny Storage is not tested. |
| Refusal of an empty volume if a backup exists | `MP420` |
| Restore of the newest data, a moment, or a copy, after an [approval](restore.md) | With up to 2 GB of data: see [the times](restore.md#how-long-it-takes). A restore also continued after a stop of the container. |
| Refusal of the old volume while a restore is open, and after it | `MP409` |
| Update and rollback with the same major version of Postgres, without load | From an earlier build to this version, and back. With backups, a second container of the app was without the database for 34 seconds. Without backups, the downtime for clients is not known: the log had 4 to 5 seconds between the clean stop and the next start. |
| Update and rollback after a crash, and an update while S3 is closed | One run each. All confirmed rows stay. The database was away for about 1 minute after a crash, and for 1.5 minutes in the update while S3 is closed. |
| All extensions in [the list](extensions.md#list) | Each one gives a correct answer to one question, also after a crash and a restore. `amcheck`, `hstore`, `pg_trgm`, `postgis`, and `vector` also work after an update and a rollback. |
| Scheduled jobs are on after a restore, and stay off in a copy | The copy had one run. |
| [Access from outside](outside.md) with TLS, a password, and a list of IPv4 addresses | A client that is not on the list, a wrong password, and a connection without TLS are refused. |
| [Your own certificate](outside.md#change-your-certificate) from files, with a chain of 2 certificates | A client got the complete chain. New files replaced the certificate without a stop of Postgres. A wrong pair changed nothing. |
| [Automatic certificate](outside.md#certificate) from Let's Encrypt for the public address, without a setting | One run got it after 144 seconds. The test directory of Let's Encrypt gave one for the address after 55 seconds, and one for a domain after 166 seconds. In two of these three runs, Let's Encrypt could not connect to port 80 first. |
| Renewal of the automatic certificate, **only with a test authority** | Postgres did not stop, and an open connection continued. Without the authority, the access stayed open with the old certificate, and an alert arrived. The new certificate came 13 minutes after the authority was back. |
| Deletion of [old backups](backups.md#old-backups) | One run. The image deleted all old files on Bunny Storage, and all others stayed the same. The age of these backups was invented. |
| Warning about an almost full volume, `MP316`, also with `BACKUPS=off` | It came with 172 MB of 920 MB free. |
| Volume of `postgres:19-trixie` | It continues with its rows and settings, after a clean stop. |
| Import from Postgres 18, and export to a normal Postgres 19, with `pg_dump` | The same data, in a small database |
| Status command | It shows the state of the database and of the backups. |
| [Webhook](webhook.md): 21 of the 23 events | They arrived at a public address. |

## Tested only locally

| Subject | What is open |
|---|---|
| Deletion of old backups after a restore, and after an interruption by a crash | The same by the image on the platform. With the code of the image on a local computer and real Bunny Storage, an early interruption gave [`MP318`](backups.md#when-old-backups-stay-mp318), and the old files stayed. |
| [Access from outside](outside.md#who-can-connect) without a list: everybody with TLS and the password | The same with an Anycast address on the platform |
| [Unclear place in S3](backups.md#the-place-in-s3-is-not-clear-mp307), `MP307` | The same on Bunny Storage |
| Update and rollback during the first full backup | The same on the platform |
| The events `backups_kept` and `deletion_wrong` of the [webhook](webhook.md) | The same on the platform |
| [Restore on your own PostgreSQL server](own-server.md), on Debian 13 | The same with Bunny Storage, and with a large database |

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
| Fast return after a crash. The platform started the container again after 12 to 62 seconds, in 12 tests of an earlier build in SE. Postgres then needed 2 to 9 seconds. | Your app must connect again itself. |
| Settings that follow the memory and the CPU | Set the values in `POSTGRES_CONFIG`. |
| Health checks of the platform. They can stop a long restore. | Use no health check. Use the webhook, and a query from your app. |
| Connection pool in the image | Use the pool of your app. |
| Webhook to a private address or with plain HTTP | Use a public address with HTTPS. |
| The public address in the connection text of the log | Copy it from the platform. The image uses it only for the certificate. |
| Protection of a public address from DDoS attacks. Anycast has none. | Use the sidecar, without a public endpoint. |
| A volume directly at `PGDATA`. A new database refuses with `MP207`. An existing one starts, but each new container makes a new full backup. | Attach it at `/var/lib/postgresql`. |
| Release notes, and a private address for security reports | Nothing. There is none yet. |

### Write times

A volume writes about 10 MB each second, so a write sometimes waits. A test of an earlier build ran in SE, with 3 new databases and the default settings. Each had a load of 900,000 rows, and then 50 updates each second. The table shows the highest value of the 3 databases:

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
| The largest loss of writes after a crash | The target is 1 minute at most while S3 works. Three crashes of Postgres lost 6.5, 24.0, and 27.9 seconds. This is [no upper limit](restore.md#what-you-can-lose). |
| Refusal of a second instance on the same volume, `MP208` | The image refused a second start in the same container. In the updates, the platform itself did not start the second container. |
| Two databases in one app, or two copies with the same `BACKUP_NAME` | Use one app and one storage zone for each database. |
| Deletion of old backups after 14 real days | Look for `MP317` and `MP318`, and at the size of the storage zone. |
| Larger volume for an existing database | Make a backup first, and wait for `MP308`. |
| Restore of more than 2 GB by the image itself | A test script restored 10 GB and 80 GB from the backups of earlier builds. |
| Copy of a database that works at the same time | The test on the platform stopped the original first. |
| Drivers for Node.js, Python, PHP, Ruby, and Java | The tests use only `psql` and the Go driver `pgx`. |
| Import from a managed service | Its extensions, users, and rights can be different. Try the import with a copy. |
| Renewal with Let's Encrypt, and a domain with its production directory | The certificate is valid for about 6 days, and no test ran so long. See [Certificate](outside.md#certificate). |
| A chain of several certificates directly in the setting `TLS_CERTIFICATE` | No test, also no local one. The chain from files passed. |
| The [quick start](../README.md#quick-start), and [backups turned on later](magic-containers.md#turn-on-backups) | The new steps passed only with a stand-in for the platform. A local test turns on backups for a database with data. |
| The [steps for your app and the database](magic-containers.md#your-app-and-the-database-sidecar), without a copy of the repository | Their configuration is equal to the sidecar template, which passed. The commands that write and check the files passed only with a stand-in. |
| The template with a public endpoint | The tests on the platform had their own configuration. |
| Update or rollback under load, or during a restore | Stop the writes. Wait until `magic-postgres status` shows no waiting changes and no running backup. |
| Update to a new minor version of Postgres, and from each older image | The tests compared only two builds, both with Postgres 19.0. Make a backup before an update. |
| The time until the database returns after an image with a wrong major version | The image refuses with `MP203`. Nobody measured the way back on Magic Containers. |
| Clean stop during a large load | If Postgres needs more than 30 seconds, the platform ends it. The next start then repairs the database. |
| `alter extension ... update` | No test updates an extension from an older image. Make a copy with `pg_dump` first. |
| Restore without `POSTGRES_PASSWORD` | The restore tests always set it. Set it for a restore. |
| Many connections, long transactions, large sorts, and cleanup of large tables | The image has no own tests for them. |
| Other regions than DE, SE, and AMS | Use the same region for the app and its storage zone. |
| Weeks of operation | No app runs all the time, and no weekly restore test exists. |
