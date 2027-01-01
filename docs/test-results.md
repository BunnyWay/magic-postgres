# Test results and deployment limits

Magic Postgres is currently an unofficial bunny.net project. Use these results to check your configuration before you [deploy](../README.md#quick-start).

| Test results | What the tests check |
|---|---|
| [Magic Containers](#tested-on-magic-containers) | Deployment, connections, backups, recovery, and updates on the platform |
| [Debian and Docker](#tests-on-debian-and-docker) | Recovery on your own server and a comparison with the official PostgreSQL image |
| [Platform and local tests by feature](#platform-and-local-tests-by-feature) | Which cases passed on the platform and which passed in separate tests |

See also [design choices](#design-choices), [operating limits](#operating-limits), and [untested cases](#not-tested).

## Tested on Magic Containers

Unless a row names another image, the tests use `19.0-v3.rc1` in PL, ES or IT.
All storage zones are in DE. Timings describe individual runs.

| Subject | What the tests showed |
|---|---|
| Start without settings | In IT, the generated password worked. PostgreSQL refused a wrong password. |
| [Quick start](#quick-start) and [sidecar](magic-containers.md#your-app-and-the-database-sidecar) | In PL, the first query took 13 seconds for standalone and 27 seconds for the sidecar. An external client wrote a row over TLS. |
| First deploy with the [sidecar and standalone templates](magic-containers.md#deploy-with-a-template) | Three starts of `19.0-v1` with the copied templates. First query after 19 to 25 seconds, first backup after 23 to 32 seconds. |
| Secret name as the password | In ES, the image refused to start with [`MP105`](log-codes.md#settings) on an empty volume. |
| Pull from Docker Hub | Magic Containers pulled the image in PL, ES and IT. |
| Restart, stop and start on the same volume | In ES, all rows remained. |
| Clean stop during writes | In IT, PostgreSQL stopped in 2.5 seconds. The longest WAL archive delay was 10.3 seconds during a load of about 153 MB. All 2,007 confirmed orders survived recovery. |
| Missing volume or [wrong mount point](magic-containers.md#the-volume) | In IT, the image warned with `MP206` without a volume. See [volume checks](#platform-and-local-tests-by-feature) for PL and ES. |
| [Backups](backups.md) and loss of S3 access | In PL, ES and IT, writes continued while tests blocked S3 inside the container. In PL, all waiting WAL segments arrived later. In IT, the image dropped WAL segments on an almost full volume (`MP314`). A new full backup closed the gap (`MP315`). |
| Empty volume with an existing backup | In PL and ES, the image refused to start without approval (`MP420`). |
| [Approved recovery](restore.md) in ES | The first query succeeded 76 seconds after approval for the latest data. A copy took 240 seconds and point-in-time recovery took 223 seconds. These times include platform delays. The source stopped cleanly. Scheduled jobs ran after recovery and stayed off in the copy. The source files stayed unchanged. |
| Interrupted recovery in ES | The same approval resumed the restore on the same volume. The image refused the old volume during and after recovery (`MP409`). |
| Restore of the latest data of a larger database | `19.0-v3.rc1` restored 2 GB and 10 GB with apps in PL and storage zones in DE. The image `19.0-v1` restored 2 GB and 81 GB, with the app and the zone in DE. No confirmed order was missing. The sources stopped cleanly. See [restore times](#larger-restores). |
| Sudden loss with S3 available | The tests lost 10 of 55 confirmed orders in PL. They lost 1 of 56 in ES and 35 of 854 in IT. A script restored the backups. The loss windows were 27.5, 1.9 and 7.0 seconds respectively. These samples give no upper bound. |
| Update from `19.0-v2` and rollback in ES | With backups, a second container measured 33 seconds of downtime during update and 34 seconds during rollback. Without backups, the test did not measure client downtime. |
| Crash recovery and update in ES | After a PostgreSQL crash, downtime was about one minute each for update and rollback. During an update with S3 access blocked, the client measured 89 seconds of downtime. Both tests retained all confirmed rows. |
| [Extensions](extensions.md#list) | In IT, all 53 passed one query each after installation, a crash and a restore. In ES, updates checked five extensions and all B-tree indexes. |
| [External access and certificates](#access-from-outside) | In ES, tests covered IPv4 access, certificates and port 80. The second client ran in IT. The renewal test with `19.0-v3.rc1` uses a test authority. A separate test confirms one Let's Encrypt renewal with `19.0-v1`. |
| [Deletion of old backups](#deletion-of-old-backups) | In IT, ES and PL, the tests used backups of a simulated age. |
| Almost full volume without backups | In IT, `MP316` appeared with 172 MB of 920 MB free. |
| Volume from `postgres:19-trixie` | In IT, PostgreSQL kept the rows after a clean stop of the official image. |
| Import from PostgreSQL 18 and export to PostgreSQL 19 | In IT, `pg_dump` preserved the data of a small database. |
| Status command | In PL, ES and IT, the command reported the database and backup state. |
| [Webhook](webhook.md) | Public endpoints received all 23 events across IT, ES and PL. |
| [Read-only replica](read-only-replica.md) | With `19.0-v4.rc1` and a database of 42 MB in PL, the first query on the replica took 50 seconds. The primary completed a backup during replication. In IT, the replica continued after a short disconnection and after a restart of each app. The step with the restart of the replica took 9 minutes. Behind the WAL limit, it needed a new copy. No confirmed order was missing. Other tests used replicas in IT and PL with a primary in IT. PostgreSQL refused each one before its address was in `ALLOWED_IPS`. |
| [24 hours of operation](#24-hours-of-operation) | The result in PL covers `19.0-v2.rc1` only. |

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

| Feature | What Magic Containers tests verified | Scope of local tests |
|---|---|---|
| [Database firewall](firewall-allowed-ips.md#limits) | The default allowed external access on public port 5432 and refused it on 6432. On both ports, a restricted list allowed the listed TLS client and blocked the second client. | Docker simulated both port mappings. Only the platform tests used Anycast. |
| [TLS within the app](firewall-allowed-ips.md#who-can-connect) | With default access, PostgreSQL required TLS with public port 5432 in IT and disabled TLS without it in PL. In ES, the private client used no TLS before update, after update and after rollback. | Docker also checked the configuration without a public port when the user supplies a certificate. |
| [Automatic certificates off](lets-encrypt-certificates.md#turn-off-automatic-certificates) | In ES, NGINX kept port 80 through restarts. PostgreSQL accepted TLS and refused plaintext with self-signed and supplied certificates. | A local test authority counted requests and received none. Docker also checked [reuse after an update](#access-from-outside). |
| [Backup retention](#deletion-of-old-backups) | The image deleted old backups after a restore and refused further deletion after an interruption. | Local containers prepared both states. Local S3 tests also stopped the image during deletion and checked deletion after two restores. |
| [Backup location](backups.md#the-backup-location-is-not-clear-mp307) | In ES, the image refused to start on an empty volume with an incomplete backup (`MP307`). All eight storage entries stayed unchanged. | A simulated S3 service also returned empty folders after deletion. The platform test used an incomplete backup instead. |
| [Backup encryption](backups.md#encryption) | In ES, recovery worked with a passphrase and with a missing secret (`MP324`, no encryption). After an update from `19.0-v2` with a secret name, encryption continued (`MP325`). Recovery restored all 1,000 rows. | Only local S3 tests restored all three passphrase configurations after update. They also changed the passphrase and `BACKUP_NAME` together. |
| Updates and rollback | Update and rollback preserved the volume. Both interrupted the first full backup in separate tests. In each case, pgBackRest resumed it under its original label. The next incremental backup used it as its base. In ES, `19.0-v4.rc1` restored the resumed backup after an update from `19.0-v3`. After a rollback, `19.0-v3` restored it. All rows were present. | Docker tests slow the S3 upload. After an update or rollback, pgBackRest 2.60.2 resumes the first full backup. Both tests select a recovery point before the first incremental backup. With approval, the image restores all confirmed rows to an empty volume. |
| [Webhook alerts](webhook.md) | All 23 events of `19.0-v3.rc1` arrived, including `backups_kept` and `deletion_wrong` with their reasons. | Local tests check individual `facts` fields. The platform tests did not compare every field. Only local tests cover the events of a replica. |
| [Volume location](magic-containers.md#the-volume) | At `/data`, the image refused an empty volume in ES and a database in PL (`MP207`). With unrelated files in ES, it warned (`MP206`) and started. | Local tests used recorded mount data. Neither test changed the mount point in the dashboard. |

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
| `pg_wal` links outside the database directory | In local tests, a restore gives all archived rows and makes `pg_wal` a normal directory (`MP421`). `19.0-v2` and `19.0-v3` refuse this restore. With other links, a backup can complete with `MP308`, but its restore refuses with `MP408`. [Check imported volumes](magic-containers-optimizations.md#use-a-volume-of-the-official-image). |
| New `BACKUP_NAME` after a restore on `19.0-v2` | The new location has no timeline history file. In local tests, `19.0-v4` copied the file at the next start (`MP326`), and recovery restored all rows. Without a safe copy, each start showed `MP327`. [Do the step for the cause](backups.md#new-backup-location-after-a-restore). Nobody tested this on Magic Containers. |
| Missing WAL segment | Restore to a time before the gap. |
| [Copy](restore.md#a-copy-restore_from) | Use the same zone and a key with write access. **This key can delete the original backups.** |
| Tablespaces or logical subscriptions | Avoid tablespaces for restores. Remove subscriptions before you back up a database for a copy, or use `pg_dump`. |
| More than 100 GB of backups | [Automatic deletion stops](backups.md#when-old-backups-stay-mp318). Check storage costs. |
| Access to the S3 key | Keep the key secret. Anyone with it can delete all backups. Keep a separate export from `pg_dump`. |

### Updates and availability

| Condition | Action |
|---|---|
| Read replicas and failover | The image can run one [read-only replica](read-only-replica.md) for each primary, in a second app. [Tests on Magic Containers](#tested-on-magic-containers) cover the copy, the address rule, short disconnections, restarts and the WAL limit. Local Docker tests also cover a stop during the copy, refused volumes, promotion, a restored primary and the rollback to `19.0-v3`. No test covers a primary with tablespaces, so avoid them. This release has no manual or automatic failover. [Run one instance per app](standalone-or-sidecar.md). |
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
| Restore of more than 81 GB, and point-in-time recovery or a copy of a large database | The restore of 81 GB used `19.0-v1`. The largest restore with `19.0-v3.rc1` covered 10 GB. The tests of point-in-time recovery and of a copy had some MB of data. |
| Copy of a running database | The test on the platform stopped the original first. |
| Drivers for Node.js, Python, PHP, Ruby, and Java | The tests use only `psql` and the Go driver `pgx`. |
| Import from a managed service | Its extensions, users, and rights can be different. Try the import with a copy. |
| Failed renewal with Let's Encrypt and production issuance for a domain | Only a test authority covers failed renewal. The domain test uses staging. The [production renewal result](#access-from-outside) covers only `19.0-v1`. Neither `19.0-v2` nor `19.0-v3` has a result for this test. |
| A chain of several certificates directly in the setting `TLS_CERTIFICATE` | No test, also no local one. The chain from files passed. |
| The template with a public endpoint | The tests on the platform had their own configuration. |
| The suggestions of the dashboard for this image | No test checked the dashboard. Verify the [public port and access list](firewall-allowed-ips.md#who-can-connect) before deployment. |
| The command that adds a [public endpoint for your app](magic-containers.md#a-public-endpoint-for-your-app) | No test |
| The steps in the dashboard to [move or add a volume](magic-containers.md#the-volume) | They come from the documentation of bunny.net. |
| Update or rollback under sustained load, during a later backup or during a restore | Stop the writes. Wait until `magic-postgres status` shows no waiting WAL segments and no running backup. |
| Update to a new minor version of Postgres, and from each older image | The updates from `19.0-v2` to `19.0-v3.rc1` and from `19.0-v3` to `19.0-v4.rc1` used PostgreSQL 19.0 on both sides. Make a backup before an update. |
| The downtime after an update to an image with a wrong major version | The image refuses with `MP203`. Nobody measured the rollback on Magic Containers. |
| Clean stop during a large load | If Postgres needs more than 30 seconds, the platform ends it. The next start then runs crash recovery. `bunny.jsonc` has no field for this time. |
| `alter extension ... update` | No test updates an extension from an older image. Export the data with `pg_dump` first. |
| Restore without `POSTGRES_PASSWORD` | The restore tests always set it. Set it for a restore. |
| Many connections, long transactions, large sorts, and vacuum of large tables | The image has no own tests for them. |
| Other regions than PL, ES, IT, DE, SE, and AMS | Use the same region for the app and its storage zone. |
| Weeks of operation | The [24-hour tests](#24-hours-of-operation) use `19.0-v2.rc1` in PL and `19.0-v1` in DE. No app runs all the time, and no weekly restore test exists. |

## Details of some tests

### Quick start

The tests in PL used the README, deployment guide and templates from `19.0-v3.rc1`.
The deployment guide now includes the port 80 result. The commands are unchanged.
The tool enabled backups on the existing database and checked a row from before the change.
It also changed settings with `env set` and `env push`.
Each time starts with the first command. The storage zones were in DE.

| Automated run | First query in the container | External login | First backup |
|---|---|---|---|
| [Standalone](../README.md#quick-start) | 13 seconds | 28 seconds | 75 seconds |
| Standalone with the default retention period | 21 seconds | 36 seconds | 83 seconds |
| [Sidecar](magic-containers.md#your-app-and-the-database-sidecar) | 27 seconds | No public endpoint | 40 seconds |

The tool used its own app names, region and image tag. These times exclude reading and manual setup.
On `19.0-v2` in IT, the first external connection failed with `No route to host`.
The login worked after retries. If you see this error, wait a few seconds and try again.

An earlier walkthrough used `19.0-v2.rc1` in DE without backups.
An agent pasted the commands and ran the first query after 142 seconds, including a 124-second image download.
No test measures how long a person needs to read and type the commands.

### Larger restores

On Magic Containers, `19.0-v3.rc1` made a scheduled full backup during writes.
The test deleted the source app and volume. The image restored to an empty volume after approval.
The tests checked rows, checksums and indexes. Neither measures crash losses.

| Data | Backup | Approval to first query | Delete command to first query | Confirmed orders present |
|---|---|---|---|---|
| 2.01 GB | 83 seconds | 317 seconds | 424 seconds | 29 of 29 |
| 10.13 GB | 376 seconds | 24.5 minutes | 27.3 minutes | 31 of 31 |

The 10 GB test also ran a separate 2 GB restore first. All 26 confirmed orders survived.
See [earlier measurements](restore.md#how-long-it-takes) for the 81 GB restore.

### Access from outside

The tests with `19.0-v3.rc1` use apps in ES and a second computer in IT.

**[IPv4 access](firewall-allowed-ips.md).** Without a list on port 5432, both computers connected with TLS and the password.
On public port 6432, the default refused external connections with and without TLS.
A restricted list allowed the first computer and refused the second on both ports.
On port 5432, PostgreSQL also refused plaintext and a wrong password.

**Supplied certificate on port 5432.** A client trusted only the root and verified a chain of two certificates from files.
PostgreSQL loaded replacement files without a restart. A mismatched key left the previous certificate in use.

| Automatic certificate | Authority | Result |
|---|---|---|
| Public address, default settings | Let's Encrypt production | First certificate 46 seconds after deployment |
| Public address | Let's Encrypt staging | First certificate after 141 seconds |
| Domain | Let's Encrypt staging | First certificate after 62 seconds |
| Automatic renewal for a public IPv4 address on Magic Containers with `19.0-v1` | Let's Encrypt production | One test measures 79.8 hours from the first certificate to renewal. A client connects with `verify-full` before and after renewal. PostgreSQL reports the same start time. The test finds port 80 closed inside and outside the app after each request. It does not check the port immediately before either request. |
| Renewal and failed renewal | Test authority with five-minute certificates | An open connection survived renewal. During an outage, the alert arrived and the certificate expired. Clients with `verify-full` refused it, even after restart. A new certificate arrived 418 seconds after the authority returned. |
| No port 80 | None | `MP614` and no request during the test |
| `TLS_AUTO_CERTIFICATE=off` | None | NGINX served HTTP on port 80 before and after each restart. PostgreSQL required TLS with both supplied and self-signed certificates. |

**Update from `19.0-v2` in Docker.** The default keeps and renews the certificate from the test authority.
With `TLS_AUTO_CERTIFICATE=off`, PostgreSQL serves the self-signed certificate. Both updates preserve the test data.
Removing the setting restores the stored certificate and renewal with the same account.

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
| Only the app ID: the backup location has this ID | Passed | Passed in ES |
| Same backup location after a restart, a changed setting, and an undeploy with a new deploy | A new container on the same volume passed | Passed in DE, with an earlier version of the image |
| `BACKUP_NAME` | Passed | Passed in ES |
| No name and no app ID: `MP101` | Passed | Not tested |
| New app, old volume, old backup ID: same backup location | Passed | Not tested |
| New app, empty volume, old backup ID: refused, S3 unchanged | Passed | Passed in ES with `MP420` |
| The restore after this refusal, with an approval | Passed | Passed in ES |
| New app, empty volume, no name: new empty database, with `MP321` | Passed | Not tested |
| Copy with a `BACKUP_NAME` | Passed | Passed in ES |
| Copy only with the ID of its own app | Passed | Not tested |
| Two copies with the same `BACKUP_NAME` | Not tested | Not tested |
| Two databases in one app | Not tested | Not tested |

### Deletion of old backups

Tests of [old backups](backups.md#old-backups) used simulated ages and a retention period of 14 days.
The standalone test in PL confirmed the default in the status. No test waited 14 real days.

| Environment | Result |
|---|---|
| Local S3 service | Recovery worked at both ends of the retention period. Tests also covered a crash during deletion and deletion after one or two restores. |
| Local containers with Bunny Storage, with and without encryption | After an early interruption, the image refused further deletion (`MP318`). It kept 22 of 24 old files. After a later interruption, the next deletion removed all old files. Recovery to three targets worked after each interruption and each retry. |
| Magic Containers in IT | The image deleted 24 old files (`MP317`). All 88 required files stayed unchanged. |
| Magic Containers in ES after a restore | The image deleted 28 old files (`MP317`). All 89 required files stayed unchanged. |
| Magic Containers in IT after an interrupted deletion | The image refused further deletion (`MP318`) and sent `backups_kept`. All 113 files stayed unchanged. |
| Magic Containers in PL after loss of a required WAL segment | The image reported `MP319` and sent `deletion_wrong`. The other 95 required files stayed unchanged. A test command removed the segment. |

Local containers performed the earlier restore and interrupted the deletion before upload to Bunny Storage.
After both successful platform deletions, local containers verified recovery to three targets.
The tests did not interrupt a deletion on Magic Containers or share a backup location between two active databases.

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
