# Release gates and test evidence

This checklist governs the releases of Magic Postgres. Nothing here authorizes a release or changes Bunny’s public docs. **Docker Hub is the public registry for candidates and releases, and a candidate is not a release.** A candidate is public for the tests, before its approval. See [Publish images](publishing.md). The newest release is `19.0-v4`, from the [candidate below](#evidence-of-the-candidate). The [history](#history-of-older-images) includes all earlier releases.

## What must pass

1. **Build and local regression.** Pin the source revision and image digest. Run formatting/diff checks, `go vet ./...`, the full uncached Go and Docker suites, and the release-workflow checks. Cover startup, data safety, backup/replay, fail-closed behavior, access, operational commands, and upgrade compatibility. Investigate intermittent failures instead of rerunning until green. A known failure, skip, or test that ran against a different artifact does not count as a pass.
2. **Public artifact.** Push the candidate with the workflow "Candidate". Its job "Verify" must download the exact digest from Docker Hub without a login, and find the source revision and the image of the build. Verify that Magic Containers pulls that digest without a registry credential. Record the GitHub run, source and digest; do not promote automatically. A wrong image gets a new version, and never a changed fixed tag.
3. **Live regression on Magic Containers.** For the candidate, verify standalone startup and same-volume restart/stop/start; a sidecar with password enforcement and no public endpoint by default; a backup on real Bunny Storage; a controlled latest and point-in-time restore with independent data validation; writes during a scoped storage interruption and verified WAL archive recovery afterward; empty-volume refusal when a backup exists without approval or storage cannot be checked; and normal initialization against a conclusively empty repository. Also verify a real update and rollback from the previous image on the same volume, preserving data, indexes and extensions. A simulated or local check is not a platform pass. Every live run must verify deletion of its disposable resources.
4. **Load, size, and change-specific checks.** The live tests check the logic, and not the speed. A time blocks promotion only if it breaks a promise: a clean stop within 30 s, one minute of lost writes at most, normal archive lag at most 60 s, and the first query of the quick start within 300 s. Measure and distinguish healthy conditions from intentional outage and long restore. For each candidate, verify a 2 GB backup and restore on Magic Containers with the image itself. Run larger restores [separately](../../test/platform/README.md#sizes-of-the-restore). A small local fixture does not replace these tests. Completed controlled restores do not measure crash write loss, which needs an external acknowledgement journal and an evidenced abrupt stop with no later archive writes.
5. **Gates for advertised features.** For operator-approved new-volume recovery, prove the actual product flow, same approval retry and later reuse refusal, and explicit clone source/destination isolation. Keep it gated while ownership safety cannot be established; do not advertise unattended new-volume takeover. External access requires trusted TLS, actual client-IP allowlist proof (including a denied client), and no plaintext. Automated ACME issuance and renewal need their own live evidence, and the guide names the authority of each proof. The image accepts the terms of the authority without a setting, and the guide must say so. Webhooks need live delivery and safe logs. The image deletes old backups by default, after 14 days. Tests on real Bunny Storage must show that the oldest and the newest kept moment restore after a deletion and after an interruption. The guide names each case that only local tests cover. A one-minute crash-loss claim requires a passing live crash test under its stated conditions. Missing evidence cannot silently turn a claim into a pass.
6. **Release decision.** Record the decision, operating limits, rollback digest, and recovery and upgrade paths. Require evidence for each release check. Verify certificate renewal with the short test authority case. Name the authority in the results.

### Live record

From v3, [record the results](publishing.md#record-the-live-results) in `docs/maintainers/live-TAG.tsv` on `main`.
Use the release tag for `TAG`. Each required run needs one pass and cleanup proof for the candidate commit and digest.

### Long tests on main

From v3, the release checks exclude live runs with an estimated duration over 120 minutes.
Run the [long tests](../../test/platform/README.md#long-tests) independently on the latest published candidate from `main`.
Record the source, digest, results and cleanup for each run. Keep earlier release results with their original images.
A pending or failed long test does not hold a release. Investigate defects separately under the usual safety rules.
Scheduled checks must never publish an image or leave resources running indefinitely.

## Evidence of the candidate

**State: `19.0-v4.rc1` is released, as `19.0-v4` and `19`.**
The full suite, build and all 49 required runs pass for the source and image below.
The owner approved the release of this digest. See [Publication of `19.0-v4`](#publication-of-190-v4) for the checks after it.

| Value | Candidate |
|---|---|
| Image | `bunnyway/magic-postgres:19.0-v4.rc1` |
| Commit | `a68cec09c6892d8fa0e841ce5183df1b10d02e89` |
| Digest | `sha256:a9cfa566092a2287ac534aafba3b676af77923ab1aab8f85545f7b8cb4e6bbfc` |
| GitHub run | [53061138021](https://github.com/BunnyWay/magic-postgres/actions/runs/53061138021) |
| Release tags | `bunnyway/magic-postgres:19.0-v4` and `bunnyway/magic-postgres:19`, both with the digest above |
| Release run | [53120494617](https://github.com/BunnyWay/magic-postgres/actions/runs/53120494617) |
| Git tag | `19.0-v4`, points to the commit above |
| GitHub Release | [19.0-v4](https://github.com/BunnyWay/magic-postgres/releases/tag/19.0-v4) |
| Base image | `postgres@sha256:a3b48114862b375a73475637947e96ac529f8833eb805f85e9b3c7257e5f03e8` |
| PostgreSQL, Debian, pgBackRest | 19.0 (19.0-2.pgdg13+1), 13.8, 2.60.2 |
| Extensions | pg_cron 1.6.8, pgvector 1.0.0, PostGIS 3.7.1 |
| Image for rollback | [`19.0-v3`](#release-190-v3), `sha256:d5c5aae567d353c637acbfd189c28ea270c84119451b439495ca0bb18b39866f` |
| Skipped tests | None |
| Long tests without results | `restore-size/80gb` and `soak/24h` have no result yet. `production-renewal` has no result for this image. |
| Known limits | All 246 packages match the local suite. The only renewal result for this image uses a test authority. Backup ages are simulated. Only local tests cover the repair of timeline history (`MP326`, `MP327`), the restore of a linked `pg_wal` (`MP421`), and the webhook events of a replica. Only local tests cover a rollback to `19.0-v3` after replication was on. No test updates a primary and its replica to a later image. The replica guide at the image commit says that replicas have no result on Magic Containers. The three platform runs finished after this text. |

### Required results

The [live record](live-19.0-v4.tsv) combines the folders of the required runs. Each run started in its own folder.
Each entry names a [live run](../../test/platform/live/tests). Its attempt folder contains the results and cleanup proof.
All attempts have cleanup proof, including the [failed attempts](#failed-attempts-and-scope).
Regions give the app first and the storage zone second. The second computer for external access ran in IT.
Most tests of updates, TLS and certificates first run `update/persistence` in their own folder. It passed in each folder.

| Gate | Required proof | Entry | App / zone | Result | Limit |
|---|---|---|---|---|---|
| 1 | Full suite, vet and workflow checks | Full suite on the source commit | Local | pass | Exit code 0, 60 packages passed. The suite used a local build. |
| 2 | Build, push, anonymous pull and revision check | Candidate run above, Authorize, Publish and Verify | Docker Hub | pass | One build. All 246 packages match. Scans before and after the push exclude the official base layers. |
| 2 | Pull without registry credentials | `quick-start/readme`, sidecar | ES / DE | pass | Candidate tag and digest only. |
| 3 | Standalone, sidecar, external TLS write and backups | `quick-start/readme` | ES / DE | pass | First query after 16.7 s and 18.8 s respectively. First backup after 79.4 s and 24.6 s. Automated commands, no manual timing. |
| 3 | Refuse a secret name as password | `quick-start/secret-name` | ES / none | pass | `MP105` on an empty volume only. |
| 3 | Restart, stop and start | `update/persistence`, `update/persistence-previous` | ES / none | pass | Same volume. The second run tests only `19.0-v3`. |
| 3 | Password and TLS within the app | `basic/sidecar`, `basic/sidecar-public-port` | IT / none, ES / none | pass | TLS off without an endpoint, mandatory with public port 5432. Separate apps with default access. |
| 3 | Writes and WAL archiving | `basic/s3-outage` | IT / DE | pass | Only the container lost S3 access. All waiting WAL segments arrived later. |
| 3 | Empty volume and existing backup | `basic/guard`, `basic/native-guard` | PL / DE | pass | `MP420` without approval. Only the controlled start checked `MP304`, the wait with `MP305` and initialization in an empty location. |
| 3 | Ambiguous backup location | `basic/unclear-place` | ES / DE | pass | `MP307`, eight entries unchanged. Incomplete backup only. |
| 3 | Missing volume | `basic/no-volume` | ES / none | pass | `MP206` without a volume. No data loss test. |
| 3 | Wrong mount point | `basic/wrong-folder`, `basic/wrong-folder-database`, `basic/wrong-folder-files` | PL and IT, IT, PL / none | pass | `MP207` for empty and database volumes. `MP206` for other files. No dashboard correction. |
| 3 | Update and rollback on the same volume | `update/plain`, `update/backups` | ES / none, ES / DE | pass | PostgreSQL 19.0, no load. With backups, downtime was 34.5 s and 33.1 s. The private client used no TLS at all three stages. |
| 3 | Interrupted first full backup | `update/first-update`, `update/first-rollback` | ES / DE | pass | pgBackRest resumed both under their original labels. The candidate restored the first backup and `19.0-v3` the second one, with 1,000 and 1,500 rows. No restore of the next incremental backup. |
| 3 | Encryption with a secret name from `19.0-v2` | `update/legacy` | ES / DE | pass | `MP325`, encryption continued. Recovery restored 1,000 rows on a new volume. The initial image is `19.0-v2`. No rollback. |
| 3 | Update and rollback after a crash | `crash-restart/update-and-rollback` | ES / DE | pass | All confirmed rows survived. The test killed PostgreSQL only. |
| 3 | Update and crash without S3 | `long-outage/update-and-crash` | ES / DE | pass | All confirmed rows survived. No rollback. |
| 3 | Official volume, import, export and `MP316` | `moves/all` | PL / none | pass | Small database, clean stop, no backups. |
| 3 | Start without settings, refusals and 53 extensions | `events/all` | PL / DE | pass | One query per extension after installation, crash and restore. Updates checked five extensions. |
| 4 | Archive delay, stop and replay | `load/load-and-replay` | ES / DE | pass | 12.9 s archive delay, 2.8 s stop, 1,910 of 1,910 orders. About 153 MB. |
| 4 | Scheduled backup during writes and recovery after volume loss | `restore-size/2gb` | PL / DE | pass | 2.01 GB, backup 66 s, two orders during the backup. First query 455 s after the loss. All 35 confirmed orders survived a clean stop. Two more runs for the long tests [failed](#failed-attempts-and-scope). |
| 5 | Encrypted recovery, approval retry and reuse refusal | `restore/lost` | ES / DE | pass | First query 89 s after approval. Another app received `MP417` for the used approval. |
| 5 | Isolated copy and point-in-time recovery | `restore/copy` | ES / DE | pass | 47 s and 48 s after approval. Source stopped, files unchanged. Jobs stayed off in the copy. |
| 5 | Interrupted restore, missing passphrase secret | `restore/interrupted` | PL / DE | pass | `MP324`, unencrypted backup. Same approval and volume resumed recovery. `MP409` on the old volume during and after recovery. No fencing. |
| 5 | Crash loss within 60 s | `crash/slow`, `crash/slow-later`, `crash/fast` | IT, PL, ES / DE | pass | 0.1 s, 1.4 s and 10.6 s respectively. Three samples with S3 available. A script restored the data. |
| 5 | Replica setup and a backup during replication | `replica/setup` | PL / DE | pass | First query on the replica after 50 s, 42 MB. Attempt 2. Two apps in one region. |
| 5 | Address rule of a replica | `replica/address` | IT and PL / DE | pass | One replica in the region of the primary and one in another region. PostgreSQL refused each one before its address was in `ALLOWED_IPS`. Attempt 2. |
| 5 | Interruptions, restarts, WAL limit and a new copy of a replica | `replica/faults` | IT / DE | pass | No confirmed order was missing. The primary kept 144 MB of WAL at most, below its limit of 188 MB. The step with the restart of the replica took 546 s. Attempt 2. No promotion and no failover. |
| 5 | Restricted list and supplied certificate | `tls/outside` | ES / none | pass | IPv4 on port 5432. Listed TLS login, unlisted client refused. Rotation and wrong key tested with files only. |
| 5 | Public port 6432 to container port 5432 | `tls/port-6432` | ES / none | pass | Default refused external clients. Only the listed TLS client connected with the restricted list. After the change of the list, the database stopped cleanly and was off for about four minutes. The cause is not known. |
| 5 | Default access and production certificate | `certificate/production` | ES / none | pass | Let's Encrypt issued an address certificate after 122 s. Two IPv4 clients connected. Plaintext and wrong password failed. |
| 5 | Address and domain | `certificate/staging`, `certificate/domain` | ES / none | pass | Let's Encrypt staging, 155 s and 45 s. No production domain test. |
| 5 | Missing port 80 | `certificate/no-port-80` | ES / none | pass | `MP614`, no request during the test. |
| 5 | Automatic certificates off | `certificate/web` | ES / none | pass | NGINX kept port 80 through restarts. PostgreSQL required TLS with supplied and self-signed certificates. |
| 5 | Renewal, outage and recovery | `certificate/renewal` | ES / none | pass | Test authority, five-minute certificates. An alert arrived. Renewal succeeded 764 s after the authority returned. Only [`19.0-v1`](#release-190-v1) has a renewal result with Let's Encrypt. |
| 5 | Webhook delivery and secret checks | `events/all`, `retention/after-interruption`, `events/deletion-wrong` | PL, IT, IT / DE | pass | 23 event types arrived. No platform test checks the events of a replica. The tests did not compare every fact. |
| 5 | Default retention | `retention/default-days` | PL / DE | pass | Status showed 14 days. No test waited 14 real days. |
| 5 | Normal deletion and deletion after recovery | `retention/image`, `retention/after-restore` | IT / DE, ES / DE | pass | `MP317`. Removed 24 and 28 files, kept 88 and 89 unchanged. Local containers prepared the history and checked three recovery targets. |
| 5 | Refusal after interrupted deletion | `retention/after-interruption` | IT / DE | pass | Local interruption. The platform run reported `MP318` and sent `backups_kept`. All 113 files stayed unchanged. |
| 5 | Missing required WAL segment | `events/deletion-wrong` | IT / DE | pass | A test command removed it. `MP319` and `deletion_wrong` followed. The other 95 required files stayed unchanged. |
| 5 | Interrupted deletion with and without encryption | `retention/passphrase`, `retention/plain` | Local / DE | pass | Local containers with Bunny Storage. Three recovery targets passed after each interruption and retry. |
| 6 | Update, rollback and approved recovery | [Upgrade steps](../../CHANGELOG.md#before-you-update-from-190-v3), [rollback steps](../../CHANGELOG.md#before-you-go-back-to-190-v3), [restore](../restore.md), [limits](../test-results.md#operating-limits) | ES / DE | pass | Rollback to `19.0-v3` on the same volume, without a replica. No automatic takeover. Promotion needs the owner's decision. |

The workflow files at the image commit equal those on `main`.
The program, the image inputs, the README, the guides and the templates did not change between the image commit and the live runs.

### Publication of `19.0-v4`

The workflow ran one time and built nothing. No step was done by hand.
The reads of the image tags, the Git tag, the release and the page used no login.

| Check | Result | Scope and limit |
|---|---|---|
| Release run | pass, attempt 1 | Check, Tag, Verify, Page and GitHub Release passed. The workflow files at the image commit equal those on `main` at the start of the run. |
| Docker Hub tags | pass | `19.0-v4` and `19` have the digest above. `19.0-v3`, `19.0-v2` and `19.0-v1` keep their digests. No tag `latest` exists. |
| Git tag and GitHub Release | pass | The tag points directly to the image commit. One release without attached files. Its text equals the notes from Check. |
| Docker Hub page | pass | Both texts equal the output of `page-text.sh` for the image commit. The page has 10,687 characters, below the limit of 25,000. |

### Failed attempts and scope

Each failure below comes from a test tool. No attempt lost a confirmed order.

- `basic/wrong-folder`, attempt 1 in IT. The image refused correctly with `MP207`, but the platform showed the stopped app as active.
  The repaired tool also reads the log at the end. Attempts 3 and 4 passed with it in PL and IT.
- `replica/setup`, `replica/address` and `replica/faults`, attempt 1. The platform lists log lines in a mixed order, so the tool could not read the certificate.
  The repaired tool sorts the lines by their own time. Each second attempt passed in the same regions.
- `restore-size/2gb`, two more runs in PL, each before a long test and outside the live record.
  The first order came after the end of the backup, so the check for writes during the backup failed.
  Both restores were complete, with 27 of 27 and 28 of 28 confirmed orders. The required run passed on its first attempt.
- The repaired tools are on `main`, after the image commit. They change only files in `test/platform`.
- `go test -short -race ./test/platform/reliability`, a local run on the image commit outside the full suite.
  `TestSoakSlowSamples` ran for more than 10 minutes on a busy host. Alone, it failed in 2 of 16 runs.
  The test uses a sample step of one microsecond, and the loop for late samples adds one step at a time.
  The normal step is 10 minutes. The image does not contain this code. The package passed in the full suite without `-race`.
  This failure is open.
- The complete package `test/image` with the candidate image, a second local run outside the full suite. It reached its limit of 45 minutes after 142 tests passed.
  The 26 unfinished tests passed in a separate run. The complete run stays a failure. The same package passed in the full suite.

### Separate long tests for this digest

These runs do not affect the verdict or the live record.

| Entry | App / zone | Result | Scope and cleanup |
|---|---|---|---|
| `restore-size/10gb` | ES / DE | pass | Attempt 1. Backup of 10.13 GB took 1,128 s during writes. The image restored it in 1,525 s after approval. It was ready 1,632 s after the command to delete the source. The next full backup took 373 s. The data check passed, and all 59 confirmed orders survived. Highest measured use was 10.75 GB on the old volume and 10.35 GB on the new one, of 29.35 GB each. One run with the newest data and a clean stop of the source. It does not measure the loss of writes. The 2 GB run before it passed on attempt 2 in PL, after the [tool failure above](#failed-attempts-and-scope). Separate reads verified the cleanup of all apps, volumes and zones. |
| `restore-size/80gb` | None | not started | Selected, because the restore checks and the upload of the timeline history changed since `19.0-v1.rc1`. The 2 GB run before it failed, as above. Its cleanup is complete. A new 2 GB run comes first. |
| `soak/24h` | IT / DE | running | No result or cleanup proof yet. |
| `production-renewal` | — | running | It runs on `19.0-v3`. The pass for [`19.0-v1`](#release-190-v1) applies only to that image. |

## History of older images

Record each run as: case ID, source revision and digest, platform/region, time, result (`pass`, `fail`, `running`, `blocked`, or `not run`), scope, relevant measurements, evidence handle, and verified cleanup. A pass is for that artifact and scope. Keep compact sanitized evidence, not credentials or raw logs. A failed run and its follow-up are separate records.

**No entry below is evidence for the candidate.**

### Release `19.0-v3`

**State: `19.0-v3.rc1` is released, as `19.0-v3` and `19`.**
The full suite, build and all 46 required runs pass for the source and image below.
The owner approved the release of this digest. See [Publication](#publication) for the checks after it.

| Value | Release |
|---|---|
| Image | `bunnyway/magic-postgres:19.0-v3.rc1` |
| Commit | `67ba0a7b76c91f44af98f30e6071f6010b98498e` |
| Digest | `sha256:d5c5aae567d353c637acbfd189c28ea270c84119451b439495ca0bb18b39866f` |
| GitHub run | [52640893412](https://github.com/BunnyWay/magic-postgres/actions/runs/52640893412) |
| Release tags | `bunnyway/magic-postgres:19.0-v3` and `bunnyway/magic-postgres:19`, both with the digest above |
| Release run | [52734637942](https://github.com/BunnyWay/magic-postgres/actions/runs/52734637942) |
| Git tag | `19.0-v3`, points to the commit above |
| GitHub Release | [19.0-v3](https://github.com/BunnyWay/magic-postgres/releases/tag/19.0-v3) |
| Base image | `postgres@sha256:a3b48114862b375a73475637947e96ac529f8833eb805f85e9b3c7257e5f03e8` |
| PostgreSQL, Debian, pgBackRest | 19.0 (19.0-2.pgdg13+1), 13.8, 2.60.2 |
| Extensions | pg_cron 1.6.8, pgvector 1.0.0, PostGIS 3.7.1 |
| Image for rollback | [`19.0-v2`](#release-190-v2), `sha256:16f40cdcd0e8e118b7c31c499a3996f2560fad2ad0a8a0713b080f763a8c00d3` |
| Skipped tests | `restore-size/80gb`. No material change affects this test since the last pass on `19.0-v1.rc1`. |
| Long tests without results | `soak/24h` is running. `production-renewal` runs on `19.0-v3` and has no result yet. |
| Known limits | All 246 packages match the local suite. The only renewal result for this image uses a test authority. Backup ages are simulated. No test restores a resumed full backup. Local tests show restore failures when `pg_wal` links outside the database directory. A new `BACKUP_NAME` after a restore on `19.0-v2` leaves a backup location without the required timeline history file. |

#### Required results of `19.0-v3`

The [live record](live-19.0-v3.tsv) uses `19.0-v3.rc1-short` and `19.0-v3.rc1-2gb`.
Each entry names a [live run](../../test/platform/live/tests). Its attempt folder contains the results and cleanup proof.
The 45 short runs and the separate 2 GB test ran on 29 and 30 December 2026 UTC.
All required attempts have cleanup proof, including the three failed attempts below.
Regions give the app first and the storage zone second. The second computer for external access ran in IT.

| Gate | Required proof | Entry | App / zone | Result | Limit |
|---|---|---|---|---|---|
| 1 | Full suite, vet and workflow checks | Full suite on the source commit | Local | pass | Exit code 0, 58 packages passed. The suite used a local build. |
| 2 | Build, push, anonymous pull and revision check | Candidate run above, Authorize, Publish and Verify | Docker Hub | pass | One build. All 246 packages match. Scans before and after the push exclude the official base layers. |
| 2 | Pull without registry credentials | `quick-start/readme`, sidecar | PL / DE | pass | Candidate tag and digest only. |
| 3 | Standalone, sidecar, external TLS write and backups | `quick-start/readme` | PL / DE | pass | First query after 13 s and 27 s respectively. First backup after 75 s and 40 s. Automated commands, no manual timing. |
| 3 | Refuse a secret name as password | `quick-start/secret-name` | ES / none | pass | `MP105` on an empty volume only. |
| 3 | Restart, stop and start | `update/persistence`, `update/persistence-previous` | ES / none | pass | Same volume. The second run tests only `19.0-v2`. |
| 3 | Password and TLS within the app | `basic/sidecar`, `basic/sidecar-public-port` | PL / none, IT / none | pass | TLS off without an endpoint, mandatory with public port 5432. Separate apps with default access. |
| 3 | Writes and WAL archiving | `basic/s3-outage` | PL / DE | pass | Only the container lost S3 access. All waiting WAL segments arrived later. |
| 3 | Empty volume and existing backup | `basic/guard`, `basic/native-guard` | ES / DE, PL / DE | pass | `MP420` without approval. Only the controlled start checked `MP304`, the wait with `MP305` and initialization in an empty location. |
| 3 | Ambiguous backup location | `basic/unclear-place` | ES / DE | pass | `MP307`, eight entries unchanged. Incomplete backup only. |
| 3 | Missing volume | `basic/no-volume` | IT / none | pass | `MP206` without a volume. No data loss test. |
| 3 | Wrong mount point | `basic/wrong-folder`, `basic/wrong-folder-database`, `basic/wrong-folder-files` | ES, PL, ES / none | pass | `MP207` for empty and database volumes. `MP206` for other files. No dashboard correction. |
| 3 | Update and rollback on the same volume | `update/plain`, `update/backups` | ES / none, ES / DE | pass | PostgreSQL 19.0, no load. With backups, downtime was 33 s and 34 s. The private client used no TLS at all three stages. |
| 3 | Interrupted first full backup | `update/first-update`, `update/first-rollback` | ES / DE | pass | pgBackRest resumed both under their original labels. The next incremental backups used them. No restore from either backup. |
| 3 | Encryption with a secret name from `19.0-v2` | `update/legacy` | ES / DE | pass | `MP325`, encryption continued. Recovery restored 1,000 rows on a new volume. No rollback. |
| 3 | Update and rollback after a crash | `crash-restart/update-and-rollback` | ES / DE | pass | All confirmed rows survived. The test killed PostgreSQL only. |
| 3 | Update and crash without S3 | `long-outage/update-and-crash` | ES / DE | pass | All confirmed rows survived. No rollback. |
| 3 | Official volume, import, export and `MP316` | `moves/all` | IT / none | pass | Small database, clean stop, no backups. |
| 3 | Start without settings, refusals and 53 extensions | `events/all` | IT / DE | pass | One query per extension after installation, crash and restore. Updates checked five extensions. |
| 4 | Archive delay, stop and replay | `load/load-and-replay` | IT / DE | pass | 10.3 s archive delay, 2.5 s stop, 2,007 of 2,007 orders. About 153 MB. |
| 4 | Scheduled backup during writes and recovery after volume loss | `restore-size/2gb`, attempt 2 | PL / DE | pass | 2.01 GB, backup 83 s. First query 317 s after approval and 424 s after the delete command. All 29 confirmed orders survived a clean stop. |
| 5 | Encrypted recovery, approval retry and reuse refusal | `restore/lost` | ES / DE | pass | First query 76 s after approval. Another app received `MP417` for the used approval. |
| 5 | Isolated copy and point-in-time recovery | `restore/copy` | ES / DE | pass | 240 s and 223 s after approval, including platform delays. Source stopped, files unchanged. Jobs stayed off in the copy. |
| 5 | Interrupted restore, missing passphrase secret | `restore/interrupted` | ES / DE | pass | `MP324`, unencrypted backup. Same approval and volume resumed recovery. `MP409` on the old volume during and after recovery. No fencing. |
| 5 | Crash loss within 60 s | `crash/slow`, `crash/slow-later`, `crash/fast` | PL, ES, IT / DE | pass | 27.5 s, 1.9 s and 7.0 s respectively. Three samples with S3 available. A script restored the data. |
| 5 | Restricted list and supplied certificate | `tls/outside` | ES / none | pass | IPv4 on port 5432. Listed TLS login, unlisted client refused. Rotation and wrong key tested with files only. |
| 5 | Public port 6432 to container port 5432 | `tls/port-6432` | ES / none | pass | Default refused external clients. Only the listed TLS client connected with the restricted list. |
| 5 | Default access and production certificate | `certificate/production` | ES / none | pass | Let's Encrypt issued an address certificate after 46 s. Two IPv4 clients connected. Plaintext and wrong password failed. |
| 5 | Address and domain | `certificate/staging`, `certificate/domain` | ES / none | pass | Let's Encrypt staging, 141 s and 62 s. No production domain test. |
| 5 | Missing port 80 | `certificate/no-port-80` | ES / none | pass | `MP614`, no request during the test. |
| 5 | Automatic certificates off | `certificate/web` | ES / none | pass | NGINX kept port 80 through restarts. PostgreSQL required TLS with supplied and self-signed certificates. |
| 5 | Renewal, outage and recovery | `certificate/renewal` | ES / none | pass | Test authority, five-minute certificates. An alert arrived. Renewal succeeded 418 s after the authority returned. Only [`19.0-v1`](#release-190-v1) has a renewal result with Let's Encrypt. |
| 5 | Webhook delivery and secret checks | `events/all`, `retention/after-interruption`, `events/deletion-wrong` | IT, IT, PL / DE | pass | All 23 events arrived. The tests did not compare every fact. |
| 5 | Default retention | `retention/default-days` | PL / DE | pass | Status showed 14 days. No test waited 14 real days. |
| 5 | Normal deletion and deletion after recovery | `retention/image`, `retention/after-restore` | IT / DE, ES / DE | pass | `MP317`. Removed 24 and 28 files, kept 88 and 89 unchanged. Local containers prepared the history and checked three recovery targets. |
| 5 | Refusal after interrupted deletion | `retention/after-interruption` | IT / DE | pass | Local interruption. The platform run reported `MP318` and sent `backups_kept`. All 113 files stayed unchanged. |
| 5 | Missing required WAL segment | `events/deletion-wrong` | PL / DE | pass | A test command removed it. `MP319` and `deletion_wrong` followed. The other 95 required files stayed unchanged. |
| 5 | Interrupted deletion with and without encryption | `retention/passphrase`, `retention/plain`, attempt 2 | Local / DE | pass | Local containers with Bunny Storage. Three recovery targets passed after each interruption and retry. |
| 6 | Update, rollback and approved recovery | [Upgrade steps](../../CHANGELOG.md#before-you-update-from-190-v2), [restore](../restore.md), [limits](../test-results.md#operating-limits) | ES / DE | pass | Rollback to `19.0-v2` on the same volume. No automatic takeover. Promotion needs the owner's decision. |

#### Publication

All reads used no login. The workflow built nothing.

| Check | Result | Scope and limit |
|---|---|---|
| Release run | pass, attempt 3 | Check, Tag, Verify and Page passed on attempt 1. GitHub Release failed on attempts 1 and 2. |
| Docker Hub tags | pass | `19.0-v3` and `19` have the digest above. `19.0-v2` and `19.0-v1` keep their digests. No tag `latest` exists. |
| Git tag and GitHub Release | pass, created by hand | One release without attached files. Its text equals the notes from Check. All ten links open. |
| Docker Hub page | pass | Both texts equal the output of `page-text.sh` for the image commit. Both settings tables and the project status appear. All 11 links open. Links to repository files use the image commit. |

The workflow token received HTTP 403 for the Git tag on attempt 1, and for the GitHub Release on attempt 2.
The workflow files on `main` differ from those at the image commit.
[GitHub does not permit](https://docs.github.com/en/rest/releases/releases#create-a-release) this token to create a release for such a commit.
A maintainer created both by hand, with the notes from the run. Attempt 3 then confirmed them.

#### Failed attempts and scope of `19.0-v3`

- `restore-size/2gb`, attempt 1 in PL. The test waited for the platform to show an active app.
  The backup finished before any concurrent order. Attempt 2 started writes earlier and verified six orders during backup.
- `retention/plain` and `retention/passphrase`, attempt 1 in local containers with zones in DE.
  Bunny Storage returned HTTP 404 or 500 for verified uploads before any deletion request.
  The image refused with `MP318` and deleted nothing. Both second attempts passed.
- The live record keeps the results for the README, deployment guide and templates at the image commit.
  Three more runs used the text at `786644b22564bddcded2568217004cb1112973e3` with the same image digest.
  Each passed on its first attempt with cleanup proof on 30 December 2026 UTC. The results count only for that text.
  They are in `19.0-v3.rc1-main-text`, outside the live record.
  The deployment guide at that revision also reports the port 80 result. The commands are unchanged.
  The guide on `main` no longer has this sentence. The [test results](../test-results.md#access-from-outside) give the outcome.

  | Entry | App / zone | Result | Scope and limit |
  |---|---|---|---|
  | `quick-start/readme` | PL / DE | pass | Standalone: first query after 14.3 s and first backup after 81.7 s. Six external `psql` attempts failed with `No route to host`. The next one logged in 23 s after the first attempt, 38.5 s after the first command. Sidecar: 16.1 s and 25.4 s. Automated commands, no manual timing. |
  | `quick-start/secret-name` | ES / none | pass | `MP105` on an empty volume only. |
  | `retention/default-days` | PL / DE | pass | Status showed 14 days. No test waited 14 real days. |

#### Separate long tests of `19.0-v3`

These runs do not affect the verdict or the live record.

| Entry | App / zone | Result | Scope and cleanup |
|---|---|---|---|
| `restore-size/10gb` | PL / DE | pass | A separate 2 GB run passed first. Backup of 10.13 GB took 376 s during writes. First query after 24.5 minutes from approval and 27.3 minutes from the delete command. All 31 confirmed orders survived. Both runs verified cleanup. |
| `restore-size/80gb` | None | not run | No material change since `19.0-v1.rc1` in the base image, PostgreSQL, pgBackRest, recovery, WAL limits, disk I/O or layout. The test uses a real passphrase and one backup location for a new database. Neither backup change affects it. No resources created. |
| `soak/24h` | ES / DE | running | No result or cleanup proof yet. |
| `production-renewal` | — | running | No result yet for `19.0-v3`. The pass for [`19.0-v1`](#release-190-v1) applies only to that image. |

### Release `19.0-v2`

**State: `19.0-v2.rc1` is released, as `19.0-v2` and `19`. Each gate has evidence for this image,** with the limits and gaps below.

The owner sets the [Docker Hub overview](https://hub.docker.com/r/bunnyway/magic-postgres) and short description by hand after the release.
The overview uses the README at `a7c7d827e57323f0de62a8643cadb90e7b3226b9`.
The short description lists features. The overview gives the project status.

Reads without a login confirm that both fields match the prepared text.
All 31 links to repository files open at the overview commit.
Both settings tables appear. `ALLOWED_IPS` has the default `0.0.0.0/0`.

The [changelog](../../CHANGELOG.md#190-v2) keeps the earlier release README at `f166a9fb0cebf3ea51814597f38dde7fbf6c2f47`.
The page check in the results table records the initial publication from the image commit.

**Do not repeat the job "Page" for `19.0-v2`.** It writes the README from the image commit again.

| Value | Release |
|---|---|
| Image | `bunnyway/magic-postgres:19.0-v2.rc1` |
| Digest | `sha256:16f40cdcd0e8e118b7c31c499a3996f2560fad2ad0a8a0713b080f763a8c00d3` |
| Commit | `b1c836028b6a2a0cd36e58da17b75005df4ba57d` |
| Build time | 2026-12-28 08:48:08 UTC |
| Base image | `sha256:a3b48114862b375a73475637947e96ac529f8833eb805f85e9b3c7257e5f03e8` |
| GitHub run | [52259600429](https://github.com/BunnyWay/magic-postgres/actions/runs/52259600429) |
| Release tags | `bunnyway/magic-postgres:19.0-v2` and `bunnyway/magic-postgres:19`, both with the digest above |
| Release run | [52501431824](https://github.com/BunnyWay/magic-postgres/actions/runs/52501431824) |
| PostgreSQL, Debian, pgBackRest | 19.0 (19.0-2.pgdg13+1), 13.8, 2.60.2 |
| Extensions | pg_cron 1.6.8-2.pgdg13+1, pgvector 1.0.0-1.pgdg13+1, PostGIS 3.7.1+dfsg-1.pgdg13+1 |
| Commit of the live test tools | `489630598669fd37d9cfde3736a95c2ec80e8e6a`. The second attempt of `restore/copy` records `2e6f05125203f498c41fc5d78470f3fe695bf45c`. Its files are equal to those of `dbdd50b0434fb891fae7873b0668cf408ee908ef` on `main`. The runs with [the text of `main`](#texts-of-the-quick-start) record `8179b26355cb69437f5d2c988472c2f41a65f149`, and `650c06293dd3db723062cf67444db4692a0b0196` for the second run of `quick-start/readme`. The files of the second one are equal to those of `d4e674d0ba4a530aea316821d799c074867d6d18` on `main`, except one README. The runs with the public image record `4e67a97947cfd9f82b8399f96e8cdb7bf649613c` with the text of `main`, and `28896d886a8eae691a0836e9a4f5e6e61500dd59` with the new text. |
| Image for a rollback | The release [`19.0-v1`](#release-190-v1), `sha256:e8e23bd4bd6801e7d0dbe5d93c409aaa26aa7679a6f9c0f4cf205cdde39a25e6` |

The short live runs were on 28 December 2026, between 08:55 and 10:19 UTC. The restores of 2 GB and 10 GB ran one after the other on the same day, between 08:56 and 11:03 UTC. The soak ran from 28 December, 08:57 UTC, to 29 December, 09:05 UTC. The three runs with the text of `main` were on 29 December, between 09:29 and 09:50 UTC. The four runs with the public image were on the same day, between 10:34 and 11:02 UTC, after the release. Each run had its apps and volumes in one region: PL, ES, or IT. The column "App / zone" names the region of the app, and then the one of its storage zone. **All zones were in DE,** so each time and delay with a zone is between two regions. A run with "none" had no zone. The platform refused no deploy, so no run changed its region. `retention/plain` and `retention/passphrase` had their containers on a local computer.

The two runs by hand are not in the live list: `QUICK-START-WALK` and `SECRET-NAME-REFUSED`. Both were in DE, and had no storage zone.

Each run of the list passed in its first attempt, except `restore/copy`. With the text of `main`, `quick-start/readme` passed two times with the tag of the candidate: the second run added the first query from the own computer. With the public tag, it passed one time with each text of `main`. All resources of these runs are gone. A name such as `basic/guard` is a run of the [live list](../../test/platform/live/tests). Its evidence is in the folder of this run, in the private state root of the runner. Each row has a result, or `not selected` with its reason.

#### Texts of the quick start

The quick start of the README changed after the commit of the image. `quick-start/readme` and `retention/default-days` ran with each text, and each result counts only for its own text:

| Name in the table | Commit of the text | Where a reader finds it |
|---|---|---|
| Text of the image | `b1c836028b6a2a0cd36e58da17b75005df4ba57d` | The page that "Release" wrote |
| Text of `main` | `73733d40fe0e2b628f5d5cb9ac15bf4d0aea88f0` | The README at this commit |
| New text of `main` | `28896d886a8eae691a0836e9a4f5e6e61500dd59` | The README on `main`, and the page after the change by hand |

The live tool compares the complete text of the README, the guide for deploys, and the templates. After a change of one of them, it does not count the earlier results of these two runs. To see the results for the text of the image, use `-repo` with a checkout of its commit.

**The new text of `main` has one sentence more than the text of `main`:** a step for `No route to host`. No command is different. In all seven standalone runs with these two texts, the first `psql` command from the own computer gave this error, because the address did not accept connections yet. The tool tried again, and the login worked 11 to 18 s after the first try. The text of the image has this step too.

#### Results

| Gate | Required proof | Entry | App / zone | Result | Limit |
|---|---|---|---|---|---|
| 1 | Full suite and `go vet` on the commit | Full suite on the test host, exit code 0 | Local | pass | It tests the commit, and not this image file. Three GDAL packages in the image are newer: 3.13.4+dfsg-1 instead of 3.13.3+dfsg-2. The other 243 packages and the program are the same (`CANDIDATE-PACKAGES`). |
| 2 | One build and one push | GitHub run, "Authorize" and "Publish" | None | pass | |
| 2 | Download without a login, commit, versions | GitHub run, "Verify" | None | pass | First attempt |
| 2 | Pull by Magic Containers without a login | `quick-start/readme`, sidecar | PL / DE | pass | The quick start of the README names no registry, and the CLI can select one with a login. It did so in the walk by hand. |
| 2 | Release tags with the digest of the candidate, without a login | Release run, "Check", "Tag", "Verify", and "Page" | None | pass | One run, first attempt. Nothing was built again. A pull without a login gave the same digest for both tags. `19.0-v1` keeps its digest. |
| 2 | Page on Docker Hub, without a login | Comparison with the text of `page-text.sh` | None | pass | It is equal to the README at the commit of the image, with all 22 settings. All links open. Not the text of `main`. |
| 2 | Quick start with the public image `19.0-v2` | `quick-start/readme`, `19.0-v2-public/quick-start-readme/1/runs/run/evidence/summary.json` | IT / DE | pass, text of `main` | The live test ran the commands, and not a person. No registry credential, and no `ALLOWED_IPS`. Standalone: first query after 16.2 s, login after 33.8 s with 4 more tries in 15 s, first backup after 91.0 s. Sidecar from the guide: 19.9 s and 33.2 s. The platform sometimes needed 5 to 6 minutes for the new container after a change of a setting, in all four runs with the public image. |
| 2 | The same | `quick-start/readme`, `19.0-v2-public-retry-step/quick-start-readme/1/runs/run/evidence/summary.json` | IT / DE | pass, new text of `main` | Standalone: 15.6 s, login after 29.4 s with 3 more tries in 11 s, first backup after 98.0 s. Sidecar: 21.9 s and 37.7 s. |
| 2 | The same | `retention/default-days`, `19.0-v2-public/retention-default-days/1/runs/run/evidence/summary.json` | IT / DE | pass, text of `main` | The status shows 14 days, and the run deletes no old backup. Standalone: 17.2 s, login after 32.2 s with 3 more tries in 11 s, first backup after 82.2 s. |
| 2 | The same | `retention/default-days`, `19.0-v2-public-retry-step/retention-default-days/1/runs/run/evidence/summary.json` | IT / DE | pass, new text of `main` | The same limit. Standalone: 22.1 s, login after 43.1 s with 5 more tries in 18 s, first backup after 89.8 s. |
| 2 | Local start of the README with the public image | `docker run` on the test host | Local | pass | One time: status, `psql`, and stop |
| 2 | Settings that the platform suggests for the image | Answer of the platform to a dry run of a deploy, `19.0-v2.rc1-config-suggestions/answer.json` | None | pass | All 22 settings of the image and `PGDATA`, with the same defaults, for the same digest. `ALLOWED_IPS` has `0.0.0.0/0`. The suggested public port for 5432 is 5433. No setting in this answer has a description. **Gap: the dashboard.** Nobody looked at it. |
| 2 | The same for the public image `19.0-v2` | Answer of the platform, `19.0-v2-public-config-suggestions/answer.json` | None | pass | The same settings, defaults, and digest, with `0.0.0.0/0` for `ALLOWED_IPS`. **Gap: none of the 23 has a description.** **Gap: the instructions in this answer still say "alpha" and "not for production".** The page and the image do not say this. The platform gives the same text for `19.0-v1`. |
| 2 | No secret and no internal data in the image | Scan before and after the push, `CANDIDATE-SCAN` | None | pass | Not the layers of the official base image |
| 3 | Restart, stop, and start on the same volume | `update/persistence` | ES / none | pass | `MP208` only for a second start in the same container |
| 3 | Sidecar with a password, and no endpoint | `basic/sidecar` | PL / none | pass | The same image stands in for the app. **Gap: no run records if a connection in the app has TLS.** |
| 3 | Quick start with the commands of the README, also from the own computer | `quick-start/readme` | PL / DE | pass, text of the image | Standalone: first query after 16.1 s, login after 22.7 s, first backup after 78.8 s. Sidecar from the guide: 15.8 s and 32.5 s. Not the time of a person. The tool put the image and the region into the text. |
| 3 | The same | `quick-start/readme`, two runs | IT / DE | pass, text of `main` | Standalone: first query in the console after 15.9 s and 16.2 s, login after 36.8 s and 37.2 s, first backup after 83.6 s and 86.6 s. **Each login needed 5 more tries,** in 17 s and 18 s. Only the second run did the first query of the README from the own computer. Sidecar from the guide: first query after 18.5 s and 19.0 s, first backup after 27.7 s and 43.8 s. Not the time of a person. The tool put the image, the name, and the region into the text. |
| 3 | Quick start by hand, from a clean start | `QUICK-START-WALK` | DE / none | pass, text of the image | One walk. First query after 142 s, of which the first download of the image needed 124 s. Login from the own computer after 191 s, with about 35 s from a fault of the test terminal. No manual edit of a file. An agent pasted the commands, so there is no time to read. Not the installation, and not the logins of the CLI. |
| 3 | Refusal of the name of a secret as the password, `MP105` | `SECRET-NAME-REFUSED`, in the walk by hand | DE / none | pass | One app without `.env`, with an empty volume. Not an existing database. |
| 3 | Start without settings | `events/all` | IT / DE | pass | A loop in the container starts the image |
| 3 | Writes while S3 is closed, and all change files later | `basic/s3-outage` | PL / DE | pass | S3 is closed only in the container. No real outage of Bunny Storage. |
| 3 | Empty volume: refusal with `MP420` and `MP304`, a wait with `MP305` while S3 does not answer, and a normal start in an empty place | `basic/guard`, `basic/native-guard` | ES / DE, PL / DE | pass | The start by the platform has only `MP420`, and only the log proves it. `MP305` is no refusal: the image waited, and did not start Postgres. The test then stopped it. |
| 3 | Warning without a volume, `MP206` | `basic/no-volume` | IT / none | pass | Not the loss of the data |
| 3 | Refusal of a volume in a wrong folder, `MP207` | `basic/wrong-folder` | ES / none | pass | A new volume only at `/data`. With a second volume for the database, the image starts without a message. **Gap: a volume with files or a database, and the correction in the dashboard.** |
| 3 | Update from the release `19.0-v1` and rollback, without and with backups | `update/plain`, `update/backups`, `update/persistence-previous` | ES / DE with backups, and none without | pass | The same PostgreSQL, no load. `update/persistence-previous` tests only `19.0-v1`. With backups, a second container of the app was without the database for 34 s in the update, and 35 s in the rollback. Without backups, the log had 2 s from `MP215` to `MP201`. This is not the downtime for clients, which is unknown. The run gives only an upper limit from the command: 45 s. |
| 3 | Crash of Postgres, also with an update from `19.0-v1` and a rollback | `crash-restart/update-and-rollback` | ES / DE | pass | 247 of 247 confirmed rows. SIGKILL of Postgres, and not the loss of a computer. |
| 3 | Update from `19.0-v1` and crash while S3 is closed | `long-outage/update-and-crash` | ES / DE | pass | 368 of 368 confirmed rows. No rollback, and not a full volume. |
| 3 | Official volume, import, export, `MP316` without backups | `moves/all` | IT / none | pass | Small data, and a clean stop of the official image |
| 3 | All extensions, after a crash and a restore | `events/all` | IT / DE | pass | 53 extensions, one simple question each. Only 5 of them in the updates. |
| 3 | Refusals `MP203`, `MP209`, `MP220`, `MP402`, `MP602` | `events/all` | IT / DE | pass | A loop in the container starts the image |
| 4 | Load, archive delay, clean stop, and all rows later | `load/load-and-replay` | IT / DE | pass | 12.1 s and 1.5 s. 1,852 of 1,852 confirmed orders. About 150 MB, and no large load. |
| 4 | Restore of 2 GB by the image itself | `restore-size/2gb` | ES / DE | pass | 2.01 GB: backup 99 s with writes at the same time, first query 317 s after the approval and 423 s after the command to delete the source, next full backup 142 s. None of the 25 confirmed orders is missing, and all data is correct. Highest use in repeated looks: 3.04 GB on the old volume and 2.14 GB on the new one, of 9.74 GB each. One run without a continue, the newest data, and a clean stop of the source: the loss of writes is not measured. |
| 4 | Restore of 10 GB by the image itself | `restore-size/10gb` | ES / DE | pass | 10.13 GB: backup 566 s with writes at the same time, first query 1,488 s after the approval and 1,595 s after the command to delete the source, next full backup 506 s. None of the 39 confirmed orders is missing, and all data is correct. Highest use in repeated looks: 10.75 GB on the old volume and 10.35 GB on the new one, of 29.35 GB each. One run without a continue, the newest data, and a clean stop of the source: the loss of writes is not measured. |
| 4 | Restore of 80 GB by the image itself | `restore sizes` | None | not selected | No material change in backup, restore, WAL, disk I/O, or volume layout since `19.0-v1.rc1`, which passed 80 GB. PostgreSQL, pgBackRest, all 246 packages, the base image, and the default configuration of Postgres are the same. |
| 5 | Restore of a lost volume, the same approval again, and refusal of a used one | `restore/lost` | ES / DE | pass | First query 46.7 s after the approval. Some MB. The used approval is refused in a different app, and only a local test has the same app. |
| 5 | Copy, and a moment | `restore/copy`, attempt 2 | PL / DE | pass | 67.4 s and 100.8 s after the approval. Some MB. The source was stopped. Attempt 1 failed in the same region: a console session closed during the last status check, and the test tool did not look again. Both restores had passed before. The tool now looks again. An end of the container as the cause is not excluded. |
| 5 | Interrupted restore, and refusal of the old volume | `restore/interrupted` | ES / DE | pass | 900 change files, without a passphrase. No fencing. |
| 5 | Lost writes after a sudden loss: 60 s at most | `crash/slow`, `crash/slow-later`, `crash/fast` | PL / DE, ES / DE, IT / DE | pass | 27.7 s (10 of 55 orders), 1.2 s (1 of 56), 7.4 s (37 of 854). Three moments, and no upper limit. The backup tool did the restore, and not the image. |
| 5 | Access by default, without `ALLOWED_IPS`: everybody with TLS and the password | `certificate/production` | ES / none; second computer in IT | pass | Two computers with different IPv4 addresses. No TLS and a wrong password are refused. **Gap: a different public port than 5432.** |
| 5 | Access with a list: TLS, password, denied client | `tls/outside` | ES / none; second computer in IT | pass | IPv4 and Anycast. No load. |
| 5 | Own certificate: chain from files, change, wrong pair | `tls/outside` | ES / none | pass | 2 certificates. **Gap: a chain in the setting `TLS_CERTIFICATE` has no test.** |
| 5 | First certificate of Let's Encrypt | `certificate/production` | ES / none | pass | 33 s after the deploy, with the first request |
| 5 | The same with staging, for the address and for a domain | `certificate/staging`, `certificate/domain` | ES / none | pass | 134 s and 56 s after the change of the setting. The address had one failed check of port 80. **Gap: a domain with the production directory.** |
| 5 | No request without port 80 | `certificate/no-port-80` | ES / none | pass | `MP614`, and no request in a minute |
| 5 | Renewal, failed renewal, and the way back | `certificate/renewal` | ES / none | pass | Test authority, certificates of 5 minutes. New certificate 701 s after the authority was back. After the end of the old certificate, a client that ignored the end connected, and `verify-full` refused, also after a restart. Only [`19.0-v1`](#release-190-v1) has a renewal result with Let's Encrypt. |
| 5 | Webhook: delivery, and no secret in a call | `events/all`, `certificate/renewal` | IT / DE, ES / none | pass | 21 events. The run saves the facts in each call, but does not compare them. **Gap: `backups_kept` and `deletion_wrong`.** |
| 5 | Deletion of old backups by the image | `retention/image` | IT / DE | pass | 24 of 24 old files are gone, 88 of 88 others are the same, no `MP318`. Three moments restored in local containers. The age of the backups is invented. |
| 5 | Interrupted deletion | `retention/plain`, `retention/passphrase` | Local / DE | pass | The code ran on a local computer, with real Bunny Storage. After the early interruption, the next deletion refuses with `MP318`, and 22 of 24 old files stay. |
| 5 | The default of 14 days for old backups, without a setting | `retention/default-days` | PL / DE | pass, text of the image | Only the status. **Gap: 14 real days, and a deletion after a restore on Bunny Storage.** The run also did the standalone quick start: 22.2 s, 39.5 s, and 85.5 s. |
| 5 | The same | `retention/default-days` | IT / DE | pass, text of `main` | Only the status, with the same gap. The run also did the standalone quick start: 21.7 s, 35.6 s, and 81.9 s. The login needed 3 more tries, in 11 s. |
| 6 | Soak of 24 hours | `soak/24h` | PL / DE | pass | 423,000 confirmed orders, none missing, also after a clean stop and a start. No restart before the stop. The 3 expected webhooks arrived, and no other. Oldest waiting change file in the looks, one each 2 minutes: 1 s outside of the planned outage, and 121 s in it. Memory of the programs: 93 MB to 187 MB in 20 hours, then stable, with -0.07 MB in the last 2 hours. 1 console command had no normal end, and the run does not record which one. Small writes from one connection. The run cannot show a growth that needs more than a day. |

The [README](../../README.md#non-goals-and-limits) links to [test results and deployment limits](../test-results.md).

### Release `19.0-v1`

Each gate has evidence in the table, with its limits and gaps. All short tests and both long tests for the release pass. The owner accepted this image as the release. The tag `19.0-v1` gives the digest below. The guides still use its values where the candidate has no newer ones. For the restores, the lost writes, and the archive delay, they show the values of both images.

| Value | Release |
|---|---|
| Image | `bunnyway/magic-postgres:19.0-v1.rc1` |
| Digest | `sha256:e8e23bd4bd6801e7d0dbe5d93c409aaa26aa7679a6f9c0f4cf205cdde39a25e6` |
| Commit | `428cc99363f4b3a62cda588bc2052958f7fa480b` |
| Build time | 2026-12-27 03:15:36 UTC |
| Base image | `sha256:a3b48114862b375a73475637947e96ac529f8833eb805f85e9b3c7257e5f03e8` |
| GitHub run | [52049058923](https://github.com/BunnyWay/magic-postgres/actions/runs/52049058923) |
| Release tags | `bunnyway/magic-postgres:19.0-v1` and `bunnyway/magic-postgres:19`, both with the digest above |
| Release run | [52256795774](https://github.com/BunnyWay/magic-postgres/actions/runs/52256795774) |
| PostgreSQL, Debian, pgBackRest | 19.0 (19.0-2.pgdg13+1), 13.8, 2.60.2 |
| Extensions | pg_cron 1.6.8-2.pgdg13+1, pgvector 1.0.0-1.pgdg13+1, PostGIS 3.7.1+dfsg-1.pgdg13+1 |
| Commit of the live test tools | `8bf825a96f0a6034a9e0f589819b7dcaae462847` |
| Image for a rollback | The earlier private build from commit `10e3089`, `sha256:f9a7b1613b1c483dd578d8f3cb18cb260881dbe36522299f93100e69b11af120`. No release exists before `v1`. |

The following summary excludes the separate `production-renewal` test. Its row gives the times and cleanup result.

The live runs were on Magic Containers in DE. The short ones ran on 27 December 2026, between 06:11 and 08:41 UTC. The restore of 80 GB ended on 28 December at 01:34 UTC, and the soak at 07:06 UTC. The quick start with the public tag ran after the release. Only `retention/plain` and `retention/passphrase` ran on a local computer, with zones in DE. Each run passed in its first attempt, and its resources are gone. A name such as `basic/guard` is a run of the [live list](../../test/platform/live/tests). Its evidence is in the folder of this run, in the private state root of the runner.

| Gate | Required proof | Entry | Result | Limit |
|---|---|---|---|---|
| 1 | Full suite and `go vet` on the commit | Full suite on the test host, exit code 0 | pass | It tests the commit, and not this image file. Three GDAL packages in the image are newer: 3.13.4+dfsg-1 instead of 3.13.3+dfsg-2. |
| 2 | One build and one push | GitHub run, "Authorize" and "Publish" | pass | |
| 2 | Download without a login, commit, versions | GitHub run, "Verify", attempt 2 | pass | Attempt 1 failed before the download: Docker Hub showed the new tag, but a count of 0. Only "Verify" ran again. Nothing was built or pushed again. |
| 2 | Pull by Magic Containers without a login | `quick-start/readme` | pass | With the tag of the candidate and its digest. The next rows have the tag `19.0-v1`. |
| 2 | Release tags with the digest of the candidate, without a login | Release run, "Check", "Tag", "Verify", and "Page" | pass | One run. Nothing was built again. A pull without a login gave the same digest for both tags. |
| 2 | Quick start with the public image `19.0-v1` | `quick-start/readme`, `19.0-v1-public/quick-start-readme/1/runs/run/evidence/summary.json` | pass | The live test ran the commands, and not a person. It used the commit of the live test tools. The README and the templates there are equal to those of the image. No registry credential. Sidecar: first query after 25.5 s, first backup after 30.1 s. Standalone: 23.4 s and 38.2 s. |
| 2 | Settings that the platform suggests for the image | Answer of the platform, `19.0-v1.rc1-config-suggestions/answer.json` | pass | All 22 settings of the image, with the same defaults, for the same digest. The descriptions are missing. The page on Docker Hub was empty at that time. It does not prove what the dashboard shows. |
| 2 | The same for the public image `19.0-v1` | Answer of the platform, `19.0-v1-public-checks/answer-later.json` | pass | All 22 settings and `PGDATA`, with the same defaults and the same digest. **Gap: none of the 23 has a description**, about 10 minutes after the page on Docker Hub had them. The reason is not known. The suggested public port for the container port 5432 is now 5433, and was 5432 before. |
| 2 | No secret and no internal data in the image | Scan before and after the push | pass | Not the layers of the official base image |
| 3 | Restart, stop, and start on the same volume | `update/persistence` | pass | `MP208` only for a second start in the same container |
| 3 | Sidecar with a password, and no endpoint | `basic/sidecar` | pass | The same image stands in for the app |
| 3 | Quick start with the commands of the README | `quick-start/readme` | pass | First query after 18.5 s and 24.7 s, first backup after 22.9 s and 32.4 s. Not the template with a public endpoint, and not the time of a person. |
| 3 | Start without settings | `events/all` | pass | A loop in the container starts the image |
| 3 | Writes while S3 is closed, and all change files later | `basic/s3-outage` | pass | S3 is closed only in the container. No real outage of Bunny Storage. |
| 3 | Empty volume: refusal with `MP420` and `MP304`, a wait with `MP305` while S3 does not answer, and a normal start in an empty place | `basic/guard`, `basic/native-guard` | pass | The start by the platform has only `MP420`, and only the log proves it |
| 3 | Warning without a volume, `MP206` | `basic/no-volume` | pass | Not the loss of the data |
| 3 | Update and rollback, without and with backups | `update/plain`, `update/backups`, `update/persistence-previous` | pass | One older build, the same PostgreSQL, no load. `update/persistence-previous` tests only this older build. With backups, a second container of the app was without the database for 34 s. Without backups, the log had 4 s and 5 s from `MP215` to `MP201`. This is not the downtime for clients, which is unknown. The run gives only an upper limit from the command: 55 s. |
| 3 | Crash of Postgres, also with an update and a rollback | `crash-restart/update-and-rollback` | pass | 250 of 250 confirmed rows. SIGKILL of Postgres, and not the loss of a computer. |
| 3 | Update and crash while S3 is closed | `long-outage/update-and-crash` | pass | 365 of 365 confirmed rows. Not a full volume. |
| 3 | Official volume, import, export, `MP316` without backups | `moves/all` | pass | Small data, and a clean stop of the official image |
| 3 | All extensions, after a crash and a restore | `events/all` | pass | 53 extensions, one simple question each. Only 5 of them in the updates. |
| 3 | Refusals `MP203`, `MP209`, `MP220`, `MP402`, `MP602` | `events/all` | pass | A loop in the container starts the image |
| 4 | Load, archive delay, clean stop, and all rows later | `load/load-and-replay` | pass | 12.2 s and 2.3 s. 1,774 of 1,774 confirmed orders. About 150 MB, and no large load. |
| 4 | Restore of 2 GB by the image itself | `restore-size/2gb` | pass | 2.01 GB: backup 91 s, restore 309 s after the approval, first query 414 s after the command to delete the source, next full backup 74 s. No order is missing. |
| 4 | Restore of 80 GB by the image itself | `restore-size/80gb` | pass | 81.19 GB: backup 15,258 s with writes at the same time, restore 9,001 s after the approval, first query 9,108 s after the command to delete the source, next full backup 15,319 s. The test read all data during both backups. None of the 451 confirmed orders is missing, and all data is correct. At most 81.42 GB used on the new volume of 97.83 GB. One run, the newest data, and a clean stop of the source: the loss of writes is not measured. |
| 5 | Restore of a lost volume, the same approval again, and refusal of a used one | `restore/lost` | pass | First query 74.8 s after the approval. Some MB. The used approval is refused in a different app, and only a local test has the same app. |
| 5 | Copy, and a moment | `restore/copy` | pass | 45.0 s and 100.4 s after the approval. Some MB. The source was stopped. |
| 5 | Interrupted restore, and refusal of the old volume | `restore/interrupted` | pass | 900 change files, without a passphrase. No fencing. |
| 5 | Lost writes after a sudden loss: 60 s at most | `crash/slow`, `crash/slow-later`, `crash/fast` | pass | 24.0 s (8 of 54 orders), 27.9 s (10 of 56), 6.5 s (32 of 849). Three moments, and no upper limit. The backup tool did the restore, and not the image. |
| 5 | Access from outside: TLS, password, list, denied client | `tls/outside` | pass | IPv4 and Anycast. No load. |
| 5 | Own certificate: chain from files, change, wrong pair | `tls/outside` | pass | 2 certificates. **Gap: a chain in the setting `TLS_CERTIFICATE` has no test.** |
| 5 | First certificate of Let's Encrypt | `certificate/production` | pass | 144 s after the deploy, after one failed check of port 80 |
| 5 | The same with staging, for the address and for a domain | `certificate/staging`, `certificate/domain` | pass | 55 s and 166 s after the change of the setting. The domain also had one failed check of port 80. **Gap: a domain with the production directory.** |
| 5 | No request without port 80 | `certificate/no-port-80` | pass | `MP614`, and no request in more than a minute |
| 5 | Renewal, failed renewal, and the way back | `certificate/renewal` | pass | Test authority, certificates of 5 minutes. New certificate 786 s after the authority was back. The next row has the renewal with Let's Encrypt. |
| 5 | Automatic renewal with Let's Encrypt on Magic Containers | `production-renewal`, a separate long run | pass | One public IPv4 certificate on `19.0-v1`. First certificate on 27 December 2026 at 10:15:51 UTC. Renewal on 30 December 2026 at 18:06:14 UTC. This gives one measurement of 79.8 hours. A client logs in with `verify-full` and the password before and after renewal. PostgreSQL reports the same start time and database system identifier. The log shows no failed request. Two of 478 monitoring checks fail. The test finds port 80 closed inside and outside the app after each request. It does not check port 80 immediately before either request. It does not test failed renewal or a domain. Cleanup removes the app, volume and endpoint. |
| 5 | Webhook: delivery, and no secret in a call | `events/all`, `certificate/renewal` | pass | 21 events. The run saves the facts in each call, but does not compare them. **Gap: `backups_kept` and `deletion_wrong`.** |
| 5 | Deletion of old backups by the image | `retention/image` | pass | 24 of 24 old files are gone, 88 of 88 others are the same, no `MP318`. Three moments restored in local containers. The age of the backups is invented. |
| 5 | Interrupted deletion | `retention/plain`, `retention/passphrase` | pass | The code ran on a local computer, with real Bunny Storage. After the early interruption, the next deletion refuses with `MP318`, and 22 of 24 old files stay. |
| 5 | The default of 14 days for old backups, without a setting | `retention/default-days` | pass | Only the status. **Gap: 14 real days, and a deletion after a restore on Bunny Storage.** |
| 6 | Soak of 24 hours | `soak/24h` | pass | 415,200 confirmed orders, none missing, also after a clean stop and a start. No restart before the stop. The 3 expected webhooks arrived. Oldest waiting change file 19 s, outside of the planned outage. Memory of the programs: 93 MB to 187 MB in 20 hours, then stable, with -0.08 MB in the last 2 hours. Two samples were higher, 211 MB at most. 2 console commands had no normal end, and the run does not record which ones. Small writes from one connection. The run cannot show a growth that needs more than a day. |

### Image from commit `10e3089`

Digest `sha256:f9a7b1613b1c483dd578d8f3cb18cb260881dbe36522299f93100e69b11af120`, a private build. The guides call it an earlier build. They still use these values where the candidate has no newer ones:

- **MC-LOAD-REPLAY — fail for two values:** SE, 900,000 rows, then 50 updates each second. The longest pause was 8.4 s, and 68 of 3,033 change files needed more than 0.5 s in the replay. Archive delay 13.4 s at most. Clean stops in 3.3 s and 5.4 s. The image restored 3,034 change files in 694 s, and 490 MB with 348 files in 168 s. No confirmed update was lost. Gate 4 now checks the logic, and not the speed. The guide shows the write times as a limit.
- **MC-WAL-SETTINGS — pass:** SE, 12 databases. The reason for the defaults of `wal_compression` and `checkpoint_timeout`, and the source of the write times in the guide.
- **MC-CRASH-RPO — pass:** DE, three runs. Windows of 0.1 s, 4.9 s, and 25.2 s.
- **MC-RESTORE-10GB-2 — pass:** app in AMS, zone in DE, by the test script. Copy 1,012 s, replay 205 s, ready 1,479 s after the stop.
- **MC-SOAK-24H — pass:** DE, 414,600 confirmed orders, none missing. The memory of the programs grew from 92 MB to 187 MB in 20 hours, and then stayed the same. The cause is not known.
- **MC-PRODUCT-DELETION — fail:** `MP318` after the first old full backup. The candidate has the correction, and passed.

### Image from commit `e8159a0`

The following records use canary source `e8159a0`, published in [GitHub Actions run 51665737636](https://github.com/BunnyWay/magic-postgres/actions/runs/51665737636), digest `sha256:21dd4f0cb9e0898df1d581646bfd10bd584c9658c3b557fdaf7d6ac5b08f3254`. Live runs used Magic Containers and dedicated disposable resources.

- **MC-PULL — pass:** private pull, one attached volume, PostgreSQL 19.0 query, no public endpoint.
- **MC-RESTORE-SMALL — pass:** real Bunny Storage controlled PITR and latest (1,500 and 1,740 rows), checksums and post-backup WAL. Drill `run-2`, `evidence/summary.json`. Prior `run-1` failed staging-directory validation and its old verifier incorrectly reported incomplete cleanup; absence was verified independently. No automatic takeover or crash-loss result.
- **MC-RESTORE-75MB — pass:** 76 MB size-run rehearsal, latest restore and integrity. Drill `run-scale75`, `evidence/summary.json`.
- **MC-RESTORE-10GB — pass:** 10.04 GB, 30 post-backup writes confirmed and none missing, 13m36s backup, 16m35s copy, 2m33s replay, 23m41s from stop request to ready, 10.81 GB peak destination use. Drill `run-scale10gb`, `evidence/summary.json` and `report.json`. Clean stop: crash write loss not measured.
- **MC-SIDECAR — pass:** correct client password works, wrong/missing passwords refused, instance-address connection refused, no public endpoint. Reliability run `a4125b98`, `evidence/summary.json`.
- **MC-PERSIST — pass:** same-volume crash-free restart and planned stop/start retain rows; second start on the same mounted volume in the same container is refused. Reliability run `7e956715`, `evidence/summary.json`. No cross-volume fencing claim.
- **MC-S3-OUTAGE — pass:** scoped test-container S3 interruption, continued SQL writes, verified WAL archive and backup recovery. Reliability run `ab8f6f04`, `evidence/summary.json`. Not a Bunny-wide outage.
- **MC-EMPTY-GUARD — pass:** when invoked inside the disposable guard app on Magic Containers, the unmodified image refused an existing backup without approval, denied credentials and unavailable storage, and initialized only a fresh backup namespace. Apps/volumes/zone removed. Reliability run `0c15596f`, `evidence/recoveryguard.json`. Platform-native restart-loop behavior was not exercised in this run.
- **MC-NATIVE-EMPTY-GUARD — pass:** in DE with real Bunny Storage, the source backed up and stopped. Magic Containers then started the unmodified image on a fresh volume with no approval; the destination log showed `MP401` with no initialization, readiness, or restore marker in the observation window. Run `f76d9640`, `evidence/nativestart.json`; both apps, volumes and the zone verified absent. This is log evidence of refusal, not a successful restore or proof that the volume or backup objects remained unchanged.
- **MC-EXTERNAL-TLS — blocked:** DE Anycast preflight confirmed creation and removal on an unused container port with exact cleanup. The scoped endpoint API did not report a public address, so neither an external PostgreSQL TLS connection nor an IP allowlist check ran. This was the first attempt. Complete runs of [the TLS test](../../test/platform/tls/README.md) passed later.
- **MC-80GB-HEADROOM — pass:** 92,779,204,608 available bytes on the configured 100 GB volume. Empty-volume preflight only; app and volume removed.
- **MC-RESTORE-80GB — pass:** DE, Dec 25, 11:14 to Dec 26, 2026, 06:26 UTC, two 100 GB volumes. 80.41 GB of data, 79.08 GB backup, 1.87 GB of WAL after the backup. Load 7h39m26s for the part before the backup, backup 2h08m56s, copy 2h14m47s, replay 7m43s (1,794 segments, 0.26 s each). PostgreSQL of the copy was ready 2h27m39s after the stop request; `recover.sh` finished its checksum check and released the copy after 4h35m43s. Peak use: 80.50 GB on the source and 81.36 GB on the destination, with at least 11.45 GB free. Integrity good: all data, indexes and checksums. All 30 confirmed post-backup writes present. Both apps, their volumes and the zone verified absent, by the driver and by separate reads. Drill `run-scale80gb`, `evidence/summary.json` and `report.json`. Backup time for each GB is 15% higher than in MC-RESTORE-10GB; copy time is the same. Limits: one `latest` restore with the test script `recover.sh` and the bounded copy of this drill; its usual rule needs free space of twice the backup. The destination disk had one gap of 102 s between two looks, so a short peak there can be missing. Clean stop: crash write loss not measured. No PITR, no automatic failover, and no result for a later image.

Evidence paths for the drill and reliability runs are relative to the test runner’s private state root. Do not commit credential-bearing run directories. This page is a human-readable snapshot; the runners and JSON evidence are the source for measurements and cleanup.
