# Test results and deployment limits

Magic Postgres is currently an unofficial bunny.net project. Use these results to check your configuration before you [deploy](../README.md#quick-start).

| Test results | What the tests check |
|---|---|
| [Magic Containers](#tested-on-magic-containers) | Deployment, connections, backups, recovery, and updates on the platform |
| [Debian and Docker](#tests-on-debian-and-docker) | Recovery on your own server and a comparison with the official PostgreSQL image |
| [Platform and local tests by feature](#platform-and-local-tests-by-feature) | Which cases passed on the platform and which passed in separate tests |

See also [design choices](#design-choices), [operating limits](#operating-limits), and [untested cases](#not-tested).

## Tested on Magic Containers

Unless a row says otherwise, the tests used `19.0-v2.rc1` in DE. This candidate became `19.0-v2`.
All storage zones for `19.0-v2.rc1` and `19.0-v1` were in DE. Tests without backups used no storage zone.
An earlier build predates `19.0-v1`. Most cases ran one to four times. Timings describe those runs.

| Subject | What the tests showed |
|---|---|
| Start without settings, with a generated password | IT: the password from the log works, and a wrong one is refused. |
| The [quick start](../README.md#quick-start), with the login from your own computer, and [backups turned on later](magic-containers.md#turn-on-backups) | [The present quick start](#quick-start): three runs of a test tool in IT. The login needed several tries. The earlier quick start: two runs of the tool in PL, and one by hand in DE, without the backups. |
| [Your app and the database](magic-containers.md#your-app-and-the-database-sidecar), without a copy of the repository | [Three runs](#quick-start) of a test tool: two in IT with the present guide, and one in PL with an earlier version |
| First deploy with the [sidecar and the standalone template](magic-containers.md#deploy-with-a-template) | Three starts of `19.0-v1`, with the copied templates. First query after 19 to 25 seconds, and first backup visible after 23 to 32 seconds. |
| Refusal of the name of a secret as the password, [`MP105`](log-codes.md#settings) | One new app in DE, without `.env` |
| Pull of the image from Docker Hub | It passed in PL, ES, IT, and DE. |
| Restart, and stop and start, on the same volume | ES: all rows stay. |
| [Changed settings](magic-containers.md#change-something-later) with `env set` and `env push` | Both passed in PL. |
| Clean stop in the 30 seconds of the platform | App in IT, storage zone in DE: 1.5 seconds, during writes. An earlier build in SE: 3.3 and 5.4 seconds, with 50 updates each second. |
| Crash of Postgres on the same volume | ES: all confirmed rows stay. |
| Warning about a missing volume, `MP206` | IT: it comes only without a volume. |
| Refusal of a new volume in a folder outside `/var/lib/postgresql`, [`MP207`](magic-containers.md#the-volume) | ES: the message names the folder. With a second volume at `/var/lib/postgresql`, the database starts without a message. |
| Your app and the database as two containers of one app, with a password | PL: a wrong password is refused. |
| [Backups](backups.md) to Bunny Storage, with and without a passphrase | Both could be restored: with a passphrase in PL, ES, and IT, and without one in ES. |
| Writes continue without S3 | PL, ES, and IT: the tests closed S3 only in their own container, for some minutes at most. All WAL segments arrived later. On an almost full volume in IT, the image dropped the waiting WAL segments with `MP314`, and closed the gap with `MP315`. |
| Refusal of an empty volume if a backup exists | `MP420`, in PL, ES, and IT |
| Restore of the latest data, point-in-time recovery, or a copy, after an [approval](restore.md) | The latest data in ES and IT, point-in-time recovery and a copy in PL, with a small database. The old app stopped cleanly. In ES, a restore also continued after a stop of the container, but without encrypted backups. |
| Restore of the latest data of a larger database | The test image `19.0-v2.rc1` restored 2 GB and 10 GB, with the app in ES and the storage zone in DE. The image `19.0-v1` restored 2 GB and 81 GB, with the app and the zone in DE. Each of these four restores had one run. No confirmed order was missing. The old app stopped cleanly, so the loss of writes after a sudden failure is not measured. See [the times and their limits](restore.md#how-long-it-takes). |
| Refusal of the old volume while a restore is open, and after it | `MP409`, in ES |
| Update and rollback with the same major version of Postgres, without load | ES: from `19.0-v1` to `19.0-v2.rc1`, and back, with a small database. With backups and the storage zone in DE, a second container of the app measured a downtime of 34 and 35 seconds. Without backups, the downtime for clients is not known: the log had about 2 seconds between the clean stop and the next start. |
| Update and rollback after a crash, and an update while S3 is closed | App in ES, storage zone in DE: one run each, from `19.0-v1` to `19.0-v2.rc1`. Only the run with the crash went back. All confirmed rows stay. The downtime was about 1 minute after a crash, and 1.5 minutes in the update while S3 is closed. |
| All extensions in [the list](extensions.md#list) | IT: each one gives a correct answer to one question, also after a crash and a restore. ES: `amcheck`, `hstore`, `pg_trgm`, `postgis`, and `vector` also work after an update and a rollback. |
| Scheduled jobs are on after a restore, and stay off in a copy | PL. The copy had one run. |
| [Access from outside](firewall-allowed-ips.md#who-can-connect) without a list: everybody with TLS and the password | [One run](#access-from-outside): the app in ES, and a second computer in IT |
| [Access from outside](firewall-allowed-ips.md) with TLS, a password, and a list of IPv4 addresses | [One run](#access-from-outside): the app in ES, and the refused computer in IT |
| [Your own certificate](lets-encrypt-certificates.md#use-your-own-certificate) from files, with a chain of 2 certificates | [The same run](#access-from-outside) as for the list, in ES |
| [Automatic certificate](lets-encrypt-certificates.md) from Let's Encrypt for the public address, without a setting | [One run](#access-from-outside), and two with the test directory of Let's Encrypt, all in ES |
| Renewal of the automatic certificate, **only with a test authority** | [One run](#access-from-outside) in ES |
| Deletion of [old backups](backups.md#old-backups) | [One run](#deletion-of-old-backups) in IT, with backups of a simulated age |
| Warning about an almost full volume, `MP316`, also with `BACKUPS=off` | IT: it came with 172 MB of 920 MB free. |
| Volume of `postgres:19-trixie` | IT: it continues with its rows and settings, after a clean stop. |
| Import from Postgres 18, and export to a normal Postgres 19, with `pg_dump` | IT: the same data, in a small database |
| Status command | PL, ES, and IT: it shows the state of the database and of the backups. |
| [Webhook](webhook.md): 21 of the 23 events | IT: they arrived at a public address. The test did not compare the `facts` in the calls. |
| 24 hours of operation with small writes | [One run](#24-hours-of-operation), with the app in PL and the storage zone in DE |

## Tests on Debian and Docker

**[Restore to your own PostgreSQL server](restore-backup-to-your-own-server.md).**
The test restores a Magic Postgres backup on a clean Debian 13 system without the Magic Postgres image.
It checks both the latest data and recovery to a specific time.
See [restore results](#own-postgresql-server) for the storage setup and failure cases.

**[PostgreSQL settings](postgres-settings.md).**
The test compares the settings of Magic Postgres and `postgres:19-trixie` in Docker.
It checks each row in the guide against both images.
It also tries to override each setting except `wal_segment_size` and settings left by a restore.
A separate test checks scheduled jobs in a copy.

## Platform and local tests by feature

Use the last column to see which cases still need a test on Magic Containers or Bunny Storage.

| Feature | What the platform tests verified | What separate tests verified |
|---|---|---|
| [Database firewall](firewall-allowed-ips.md#limits) | On public port 5432, clients connected with the default policy. A restricted list blocked an unlisted client. | A Docker test simulated public port 6432. With `ALLOWED_IPS=0.0.0.0/0`, the database refused external connections. |
| [TLS within the app](firewall-allowed-ips.md#who-can-connect) | Containers in the same app connected. The tests did not record whether they used TLS. | With the default policy, clients in the app need TLS when port 5432 is public. Otherwise, TLS is optional. |
| [Automatic certificates off](lets-encrypt-certificates.md#turn-off-automatic-certificates) | The Magic Containers test is pending. | In Docker, a web server keeps port 80 through a PostgreSQL restart. The test authority receives no requests. With supplied and self-signed certificates, PostgreSQL accepts TLS and refuses plaintext. |
| [Backup retention](#deletion-of-old-backups) | The image deleted old backups on Bunny Storage. | With a local S3 service, the image also handled deletion after a restore and after a crash during deletion. |
| [Backup location](backups.md#the-backup-location-is-not-clear-mp307) | The image refused to start on an empty volume when a backup already existed (`MP420`). | With a local S3 service, the image refused to start when it could not identify the backup location (`MP307`). |
| [Backup encryption](backups.md#encryption) | See [Tested on Magic Containers](#tested-on-magic-containers). No run had only the name of a secret. | With a local S3 service, databases of `19.0-v2` with a passphrase, without one, and with only the name of a secret continued their backups after an update. Each one was restored to an empty volume. |
| Updates and rollback | Both passed on the same volume without load. | After an update or rollback interrupted the first full backup, the replacement image completed a new backup. |
| [Webhook alerts](webhook.md) | The endpoint received 21 of the 23 events. | Local tests covered the two remaining events, `backups_kept` and `deletion_wrong`. |
| [Volume location](magic-containers.md#the-volume) | The image refused an empty volume outside `/var/lib/postgresql` with `MP207`. | Tests with recorded platform data verified refusal for a volume with a database and a warning for other files. |

## Design choices

### Database and recovery

- **One writable primary.** Magic Postgres does not support sharding or multi-master replication. Give each database its own [backup ID](backup-identity.md).
- **Manual approval.** Stop the old instance before you [approve a restore](restore.md). The image cannot [check that the old instance stopped](restore.md#what-the-image-cannot-prove).
- **One restore at a time.** Wait for it to finish or replace the request with a new approval.
- **Separate copies.** A copy cannot take over as the original. Its [scheduled jobs stay off](restore.md#the-jobs-of-a-copy-stay-off).
- **Bunny Storage for backups.** To use another provider, set `BACKUPS=off` and manage your own exports with `pg_dump`.

### Installation and updates

- **Fixed [extension list](extensions.md).** The image has no installer for other extensions. Check for updates yourself and update each extension in your database.
- **Builtin [collation provider](sort-order.md#a-new-database).** Other values of `SORT_ORDER` cause `MP209`. Select a different collation in a query or column.
- **Bunny CLI templates.** Deploy the [templates](magic-containers.md#deploy-with-a-template) with the CLI. The dashboard cannot use them.
- **Startup options.** See [which options the image ignores](magic-containers-optimizations.md#ignored-startup-options) for `/docker-entrypoint-initdb.d`, `POSTGRES_INITDB_ARGS`, and `--user`.

### Connections and monitoring

- **Connection pooling.** Use the pool in your app.
- **Resource settings.** Adjust `POSTGRES_CONFIG` yourself when you change the memory or CPU allocation.
- **Alerts.** The [webhook](webhook.md) needs a public HTTPS address.
- **Public address.** Copy the address from Magic Containers. The image uses it for the certificate and omits it from the connection string in the log.

## Operating limits

### Storage and recovery

| Condition | Action |
|---|---|
| No volume (`MP206`) | **A new container loses all data.** [Attach a volume](magic-containers.md#the-volume) before writing data. A restore needs an empty volume. |
| Volume at `PGDATA` | Mount it at `/var/lib/postgresql`. A new database refuses to start with `MP207`. An existing database makes a full backup with each new container. |
| [Volume size](https://bunny.net/docs/magic-containers/persistent-volumes) | Allow space for data, indexes, and write-ahead logs. One volume holds up to 100 GB on standard accounts and 30 GB on trial accounts. |
| [Volume throughput](https://bunny.net/docs/magic-containers/persistent-volumes) | Each volume allows 10 MB/s for reads and 10 MB/s for writes. See [write times](#write-times). |
| Missing WAL segment | Restore to a time before the gap. |
| [Copy](restore.md#a-copy-restore_from) | Use the same zone and a key with write access. **This key can delete the original backups.** |
| Tablespaces or logical subscriptions | Avoid tablespaces for restores. Remove subscriptions before you back up a database for a copy, or use `pg_dump`. |
| More than 100 GB of backups | [Automatic deletion stops](backups.md#when-old-backups-stay-mp318). Check storage costs. |
| Access to the S3 key | Keep the key secret. Anyone with it can delete all backups. Keep a separate export from `pg_dump`. |

### Updates and availability

| Condition | Action |
|---|---|
| Read replicas and failover | This release does not manage replicas or provide manual or automatic failover. [Run one instance per app](standalone-or-sidecar.md). |
| Volume from another PostgreSQL major version ([`MP203`](log-codes.md)) | The image refuses to start and leaves the volume unchanged. Use the original image. To change major versions, stop writes, export with `pg_dump`, and import into a new database. |
| Rollback after an approved restore | Check [which images can open the volume](magic-containers.md#the-image). |
| Text indexes do not match the collations of a new operating system (`MP220`) | [Move the data](sort-order.md#move-the-data-mp220) with `pg_dump`. |
| Variable write times | See [write times](#write-times) before you set timeouts. |
| Restart after a crash | Configure your app to reconnect. In 12 tests of an earlier build in SE, the platform took 12 to 62 seconds to restart the container. PostgreSQL then needed 2 to 9 seconds. |
| Platform health checks | Disable them because they can interrupt a long restore. Use the webhook and a query from your app. |
| DDoS attacks | Anycast provides no DDoS protection. Use a [sidecar](standalone-or-sidecar.md) without a public endpoint. |

### Write times

A volume writes about 10 MB each second, so a write sometimes waits. A test of an earlier build ran in SE, with 3 new databases and the default settings. Each had a load of 900,000 rows, and then 50 updates each second. The table shows the highest value of the 3 databases:

| Time | 95% of the updates | 99% of the updates | Longest wait |
|---|---|---|---|
| Directly after the load, 5 minutes | Up to 6.1 seconds | Up to 8.9 seconds | 10.8 seconds |
| Normal operation, 17 minutes, after `ANALYZE` | Up to 0.02 seconds | Up to 1.4 seconds | 3.1 seconds |

**These numbers are no upper limits.** In this test, each update waited less than 16 seconds directly after the load, and less than 4 seconds in normal operation. But one update in an earlier run waited 8.4 seconds in normal operation, during an automatic `ANALYZE` 14 minutes after the load. The tests did not measure other writes during a load.

In normal operation in the earlier run, 95% of the updates needed less than 0.2 seconds, and 99% less than 2.6 seconds. No slow write waited for the backups.

Load data outside of busy hours. In your app, set a timeout of 30 seconds or more for writes.

### Security reports

Report a vulnerability through the private form in the [security policy](../SECURITY.md), and not in a public issue. The project promises no response time.

## Not tested

These can work. Do not depend on them before your own test.

| Subject | What we know |
|---|---|
| Failure of a real computer of the platform | A test cannot cause one, or a sudden loss of the volume. See [A lost volume](restore.md#a-lost-volume-restore_approval). |
| A real outage of Bunny Storage, and an outage of hours | See [S3 does not answer](backups.md#s3-does-not-answer). |
| The largest loss of writes after a crash | [What you can lose](restore.md#what-you-can-lose) has the measured values, and no upper limit. |
| Refusal of a second instance on the same volume, `MP208` | The image refused a second start in the same container. In the updates, the platform itself did not start the second container. |
| Two databases in one app, or two copies with the same `BACKUP_NAME` | Use one app and one storage zone for each database. |
| Deletion of old backups after 14 real days | Check the log for `MP317` and `MP318`, and check the size of the storage zone. |
| Larger volume for an existing database | Make a backup first, and wait for `MP308`. |
| Restore of more than 81 GB, and point-in-time recovery or a copy of a large database | The restore of 81 GB used `19.0-v1`. The largest one with `19.0-v2.rc1` had 10 GB. The tests of point-in-time recovery and of a copy had some MB of data. |
| Copy of a running database | The test on the platform stopped the original first. |
| Drivers for Node.js, Python, PHP, Ruby, and Java | The tests use only `psql` and the Go driver `pgx`. |
| Import from a managed service | Its extensions, users, and rights can be different. Try the import with a copy. |
| Renewal with Let's Encrypt, and a domain with its production directory | No test ran for the about 6 days of a [certificate](lets-encrypt-certificates.md). |
| A chain of several certificates directly in the setting `TLS_CERTIFICATE` | No test, also no local one. The chain from files passed. |
| The template with a public endpoint | The tests on the platform had their own configuration. |
| The suggestions of the dashboard for this image | Nobody checked the dashboard. In a dry run of a deploy, the answer of the platform had all settings and their defaults, but no [descriptions](../README.md#settings). It had the public port 5433, and the database [opens only with 5432](firewall-allowed-ips.md#who-can-connect). |
| The command that adds a [public endpoint for your app](magic-containers.md#a-public-endpoint-for-your-app) | No test |
| The steps in the dashboard to [move or add a volume](magic-containers.md#the-volume) | They come from the documentation of bunny.net. |
| Update or rollback under load, during a backup, or during a restore | Stop the writes. Wait until `magic-postgres status` shows no waiting WAL segments and no running backup. |
| Update to a new minor version of Postgres, and from each older image | The tests compared only `19.0-v1` and `19.0-v2.rc1`, both with Postgres 19.0. Make a backup before an update. |
| The downtime after an update to an image with a wrong major version | The image refuses with `MP203`. Nobody measured the rollback on Magic Containers. |
| Clean stop during a large load | If Postgres needs more than 30 seconds, the platform ends it. The next start then runs crash recovery. `bunny.jsonc` has no field for this time. |
| `alter extension ... update` | No test updates an extension from an older image. Export the data with `pg_dump` first. |
| Restore without `POSTGRES_PASSWORD` | The restore tests always set it. Set it for a restore. |
| Many connections, long transactions, large sorts, and vacuum of large tables | The image has no own tests for them. |
| Other regions than PL, ES, IT, DE, SE, and AMS | Use the same region for the app and its storage zone. |
| Weeks of operation | The longest tests had 24 hours: one run of `19.0-v2.rc1` in PL, and one of `19.0-v1` in DE. No app runs all the time, and no weekly restore test exists. |

## Details of some tests

### Quick start

All runs in the table used `19.0-v2.rc1`. The [present quick start](../README.md#quick-start) asks you to save the configuration file. The setup command of the earlier one wrote this file. A result counts only for the quick start of its row. Each time starts with the first command.

| Run | Quick start | App | Storage zone | First query in the container | Login from the own computer | First backup |
|---|---|---|---|---|---|---|
| Test tool, run 1 | Present | IT | DE | 16 seconds | 37 seconds | 84 seconds |
| Test tool, run 2 | Present | IT | DE | 22 seconds | 36 seconds | 82 seconds |
| Test tool, run 3 | Present | IT | DE | 16 seconds | 37 seconds | 87 seconds |
| By hand, one time | Earlier | DE | None | 142 seconds | 191 seconds | Not tested |
| Test tool, run 4 | Earlier | PL | DE | 16 seconds | 23 seconds | 79 seconds |
| Test tool, run 5 | Earlier | PL | DE | 22 seconds | 40 seconds | 86 seconds |

**If `psql` shows `No route to host`, wait some seconds and run it again.** The present quick start has this step now. Runs 1 to 3 used it before it got the step. No command changed. In runs 1 to 3, the first `psql` command failed with this error, because the new address did not accept connections yet. The tool tried again, and the login worked 11 to 18 seconds after the first try.

**The release `19.0-v2` passed the present quick start too,** with the step, in IT with the storage zone in DE. In two runs of the test tool, the login from the own computer worked after 29 and 43 seconds. The first `psql` command failed there too.

**Not tested with the present quick start:** a run by hand, and the time of a person. The tool used its own values for the image, the name, and the region. Of runs 1 to 3, only run 3 did the first query of the README, `SELECT version();`, from the own computer.

**The run by hand** used the earlier quick start, and is one measurement. It was less than five minutes, and needed no manual change of a file.

- **Included:** paste each command, run the first query again until it works, copy the address and the password, and write the address into the last command.
- **The longest part:** the first download of the image in the region needed 124 seconds. The query worked with attempt 31.
- **A fault of the test:** the login includes about 35 seconds from an extra key press of the test terminal.
- **Not included:** the time to read, because a software agent pasted the commands. Also not the account, the installation of the CLI and its login, and the installation of `psql`. All of these existed before.

**Your app and the database,** with the [steps of the guide](magic-containers.md#your-app-and-the-database-sidecar) and the test tool. The zone existed before:

| Run | Guide | App | Storage zone | First query | First backup |
|---|---|---|---|---|---|
| Run 1 | Present | IT | DE | 19 seconds | 28 seconds |
| Run 2 | Present | IT | DE | 19 seconds | 44 seconds |
| Run 3 | Earlier | PL | DE | 16 seconds | 32 seconds |

### Access from outside

This is about [Connect from outside](firewall-allowed-ips.md).

**Update from `19.0-v2` in Docker.** The default keeps and renews the certificate from the test authority.
With `TLS_AUTO_CERTIFICATE=off`, PostgreSQL serves the self-signed certificate. Both updates preserve the test data.
Removing the setting restores the stored certificate and renewal with the same account.

**Without a list:** one run in ES with an Anycast address and without `ALLOWED_IPS`. Two computers with different IPv4 addresses, one of them in IT, logged in with TLS and the password. The server refused a connection without TLS, and a wrong password.

**A list of addresses:** one run on Magic Containers with an Anycast address and an own certificate. The client on the list logged in with TLS and `sslmode=verify-full`. The server saw its real address. It refused the same client without TLS and with a wrong password, and refused a second computer in IT, which was not on the list. The app ran only in ES, with no load, and no domain in DNS. The first login worked about 20 seconds after the platform gave the address.

**Your own certificate,** in the same run: it was in files, with a chain of 2 certificates. A client that had only the root certificate logged in. New files replaced the certificate without a stop of Postgres, and an open connection continued. A wrong pair changed nothing.

**The automatic certificate,** with one run on Magic Containers in ES for each row:

| Case | Authority | Result |
|---|---|---|
| The address, without a setting | Let's Encrypt, production | Certificate 33 seconds after the deploy, with the first request |
| The address | Let's Encrypt, test directory ("staging") | Certificate after 134 seconds, with the second request. Let's Encrypt could not connect to port 80 first. |
| A domain | Let's Encrypt, test directory | Certificate after 56 seconds |
| Renewal, and a failed renewal | **Only a test authority**, with certificates for 5 minutes | Postgres did not stop, and an open connection continued. Without the authority, an alert arrived, and the certificate expired. Then only clients that ignored its expiry could connect. Clients with `verify-full` failed. Both stayed so after a restart. The new certificate came 12 minutes after the authority was back. |
| No port 80 | None | `MP614`, and no request |

### 24 hours of operation

One run of the test image `19.0-v2.rc1` on Magic Containers, with the app in PL and the storage zone in DE. One connection wrote small orders all the time. The test closed S3 one time, for about 2 minutes, only in its own container.

| Subject | Result |
|---|---|
| Orders | 423,000 confirmed, and none missing, also after a clean stop and a new start |
| Restarts | None before the planned stop |
| Age of the oldest WAL segment that waited for S3 | At most 1 second while S3 was open, and 121 seconds while it was closed. The test checked the age every 2 minutes, and did not time each upload. The app and its storage zone were in different regions. |
| [Webhook](webhook.md) | The 3 expected events arrived, and no other: `webhook_test`, and `changes_wait` and `changes_arrive` for the closed S3. |
| Memory of all programs in the container | It grew from 93 MB to 187 MB in 20 hours, and then stayed there. In the last 2 hours, it did not grow. The cause of the growth is not known. |
| Console commands of the test | 1 had no normal end. The test does not record which one, or why. |

Not tested: the load of a real app, and a growth that needs more than a day to show.

### Backup ID

This is about [The backup ID](backup-identity.md). "Local" is the real image with a simulated S3 service and app ID. "Magic Containers" is a run there with Bunny Storage. The cell names the region of the app, and the storage zone was in DE.

| Case | Local | Magic Containers |
|---|---|---|
| Only the app ID: the backup location has this ID | Passed | Passed in PL, ES, and IT |
| Same backup location after a restart, a changed setting, and an undeploy with a new deploy | A new container on the same volume passed | Passed in DE, with an earlier version of the image |
| `BACKUP_NAME` | Passed | Passed in PL, ES, and IT |
| No name and no app ID: `MP101` | Passed | Not tested |
| New app, old volume, old backup ID: same backup location | Passed | Not tested |
| New app, empty volume, old backup ID: refused, S3 unchanged | Passed | Passed in PL, ES, and IT, with `MP420` |
| The restore after this refusal, with an approval | Passed | Passed in PL, ES, and IT, see [Restore](restore.md#how-long-it-takes) |
| New app, empty volume, no name: new empty database, with `MP321` | Passed | Not tested |
| Copy with a `BACKUP_NAME` | Passed | Passed in PL |
| Copy only with the ID of its own app | Passed | Not tested |
| Two copies with the same `BACKUP_NAME` | Not tested | Not tested |
| Two databases in one app | Not tested | Not tested |

### Deletion of old backups

This is about [Old backups](backups.md#old-backups).

| Where | What passed |
|---|---|
| Local, with the simulated S3 service | The normal image with the default settings deletes old backups. Recovery to the first and to the last time of the 14 days works. The same after the container dies during a deletion, and after the next deletion. The deletion after one restore, and after two. |
| Bunny Storage in DE, one run with a passphrase and one without | **The code of the deletion ran on a local computer, and not in the image.** 13 backups from 34 simulated days, and 14 days stay. The files that must stay did not change, also after two interruptions. Recovery to three different times worked after each step. After the early interruption, the next deletion refused with `MP318`, and 22 of 24 old files stayed. |
| Magic Containers in IT with Bunny Storage in DE, one run | The image deleted all 24 old files in two steps, each with `MP317`. The 88 files that must stay did not change. Recovery to three different times worked after it, in local containers. The age of the backups was simulated. |

Not tested: a deletion after a restore on Bunny Storage, an interruption of the image itself there, and two containers that use the same backup location.

### Own PostgreSQL server

The automated test runs the [restore commands](restore-backup-to-your-own-server.md) in a fresh Debian 13 container on `amd64`.
The source stops cleanly. The test reads backups and write-ahead log (WAL) segments from a local S3 service.
The destination runs PostgreSQL 19.0, pgBackRest 2.60.2, pg_cron 1.6.8, pgvector 1.0.0, and PostGIS 3.7.1.

| Case | Result |
|---|---|
| Latest data, with and without a backup passphrase | Row counts, row hashes and file checksums match. |
| A different administrator | The Linux user `postgres` connects as the original database administrator through a user name map. |
| The source uses `max_connections = 150` | PostgreSQL refuses to start with a lower limit. Recovery succeeds with 150. |
| A scheduled job that runs every second on the source | The job stays active in `cron.job` but writes no rows after promotion or a restart with `pg_cron`. |
| Recovery to a specific time | Only the expected rows remain. The next transaction ends in a commit in one case and a rollback in the other. |
| A missing WAL segment during recovery to the latest data | PostgreSQL stays in recovery with `complete=f`. Replay continues when the segment arrives. |
| A damaged record in the last WAL segment | PostgreSQL stays in recovery with `complete=f`. Recovery to an earlier time succeeds. |
| S3 has only the first part of the last WAL record | PostgreSQL reports `closed=t`, `complete=t` and `rest>0`. It refuses writes. |
| [Start again](restore-backup-to-your-own-server.md#start-again) after the incomplete record | Recovery to an earlier time in a new folder gives the expected rows. The first cluster keeps its data and configuration files unchanged. |
| Old `ALTER SYSTEM` settings for the network and subscriptions | They have no effect. |
| A missing WAL segment before the target time | The server stops without opening the database. |
| Source and other data | The read-only password works. No file in S3 changes. Another database on the server remains available. pgBackRest refuses a second restore to the same folder. |

**Not tested:** a running source, a source restart with the original volume, a source crash, Bunny Storage with these steps, a database that was restored before, logical subscriptions, other Linux distributions, ARM, a database with tablespaces, a volume of the official Docker image, and a large database.
