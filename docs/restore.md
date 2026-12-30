# Restore a database from S3

Magic Postgres restores a backup to an empty volume after you approve the operation.
Recover the latest archived changes, or set `RESTORE_TO` for point-in-time recovery to a specific time.

A restore copies a base backup to the volume. PostgreSQL then replays the archived write-ahead log (WAL), which has the changes after the backup.
The archive has the WAL as files, the WAL segments. The recovery target is the time where the replay stops.

**The largest tested restore had 81 GB of data, with the image `19.0-v1`.** With the test image `19.0-v2.rc1`, it had 10 GB. Nobody tested a larger one, or a sudden loss of the old volume. See [How long it takes](#how-long-it-takes) and [Test results](test-results.md).

To restore to a PostgreSQL server outside Magic Containers, see [Restore on your own PostgreSQL server](restore-backup-to-your-own-server.md).

## A lost volume (RESTORE_APPROVAL)

**For a new app, start with [A new app for the same database](backup-identity.md#a-new-app-for-the-same-database).** It sends you back here for the approval.

1. **Do not delete the backups.** Keep `BACKUP_PASSPHRASE`, and all other settings. This is also true if its value is only the name of a secret (`MP325`).
2. Look for the old volume. A volume is on one computer: if its disk fails, the platform gives you an empty one. If you have the old volume, attach it at `/var/lib/postgresql`, start the container, and stop here. It needs no restore, and no approval.
3. Stop the old instance, and make sure that it cannot start again. **The image cannot check this.** `bunny apps undeploy --id OLD_ID` stops an app, and keeps its volume. Wait until `bunny apps show --id OLD_ID` shows `inactive`.
4. Start the image with an empty volume. In a new app, set `BACKUP_NAME` to the [backup ID](backup-identity.md#a-new-app-for-the-same-database) of the old app. **Without it, you get a new and empty database.** The image refuses with `MP420`. `MP416` shows the setting, for example `RESTORE_APPROVAL=APP/NAME/ID`.
5. [Set it](#set-or-remove-the-approval) for the container **with the same volume**. The restore begins with `MP406`.
6. Wait for `MP407`, and then for `MP201`. Compare the newest rows with your app. The warning `MP313` some seconds later is normal, because the image makes a new full backup after a restore.
7. [Remove](#set-or-remove-the-approval) `RESTORE_APPROVAL`. It does not work again. The line `Approval` of the [status](backups.md#is-my-data-safe-now) shows if the container still has it.

**With the approval, you say that the old instance stopped, and that only this volume restores.** Without it, the image changes nothing in S3. It writes only the ID of the approval to the volume.

**Do not run `pgbackrest restore` yourself.** If a WAL segment is missing, Postgres ends the replay there, opens the database, and reports success. You then lose changes, and no message tells you. On a server of your own, follow [these steps](restore-backup-to-your-own-server.md): they prevent this.

### Set or remove the approval

**`ID` is the ID of the app that restores.** For a copy, this is the new app, and not the original. Without `--id`, the command changes the app of your folder, and starts it again:

```sh
bunny apps env set RESTORE_APPROVAL APP/NAME/ID --id ID --container db
bunny apps env remove RESTORE_APPROVAL --id ID --container db
```

`bunny apps list` shows the IDs. For `RESTORE_FROM` and `RESTORE_TO` of an existing app, use `--id` too. See [Change something later](magic-containers.md#change-something-later).

### What an approval permits

Each restore to an empty volume needs one: a restore of the latest data, point-in-time recovery, and a copy. `AUTO_RESTORE=on` does not replace it. There is no value such as `true`.

An approval is for one volume, one app, one backup ID, one `RESTORE_FROM` and `RESTORE_TO`, and the state of the backups at that time.

| Case | Result |
|---|---|
| A crash or a stop during the restore | The same approval continues on the same volume. |
| The restore failed, or it is complete | The approval ends. A new restore needs a new one. |
| A different empty volume or app | `MP417` |
| A different backup ID | `MP417`, or `MP419` if the backup location has no backup |
| The backups have a new timeline or a different database | `MP417` |
| `RESTORE_FROM` or `RESTORE_TO` changed after the approval | `MP417` |
| `BUNNYNET_MC_APPID` is missing, or has no single value | No approval. No other name replaces it. |
| No volume is attached | No approval |

After `MP417`, remove `RESTORE_APPROVAL`, and start again. The log then shows the correct approval, if there is one.

### The new volume is lost too

If you lose the volume during a restore, start again at step 3 with a new empty volume. `MP416` then says that an earlier recovery did not end, and that the new approval replaces it.

- Stop the container of the earlier recovery first.
- When the new restore begins, the old approval ends. It does not work again, also if its volume returns.

### What the image cannot prove

| Limit | Effect |
|---|---|
| **The old instance stopped.** | Only you can say so. If it still runs, both write to one backup location. New files during the restore stop it with `MP408`. A different instance can still write after the last check of the image. |
| **Only one instance runs.** | A lock finds a second container only on the same volume. Nothing in S3 stops a different one. |
| **Only one volume restores.** | Before each write, the image reads its open request in S3 again. If a different restore replaced it, the image stops, and opens no database. **S3 has no safe lock.** Two approved volumes can pass this check at the same time, and both can open. So approve only one volume. |
| **The volume is not a copy.** | A copy has the same ID, so the approval works there too. |
| **The app is the correct one.** | A person can also set `BUNNYNET_MC_APPID`. |

After a complete restore, the old volume does not start again with this backup ID. It refuses with `MP409`.

## The latest data

With an approval and an empty volume, the image restores the latest archived data. Without an approval, it refuses with `MP420`, or with `MP402` if `AUTO_RESTORE` is `off`.

1. It selects the newest good backup, and makes a list of all WAL segments after it.
2. It writes the database into a second folder on the volume.
3. Postgres replays the WAL. Nobody can connect, and no scheduled job runs.
4. The image compares what Postgres reports with the plan.
5. It reads the list in S3 again. If there are newer changes now, it refuses with `MP408`.
6. The database gets its name in one last step.

A stop or a crash before the last step leaves no database. The next start begins from zero, with the same approval. The restore never changes the backups.

### What you can lose

**No message proves that you lost nothing.** The image sees only what is in S3.

- Changes that S3 did not receive before the loss of the volume are gone. The image cannot count them.
- **Measured loss:** 1.2, 7.4, and 27.7 seconds of confirmed writes, in three tests on Magic Containers in ES, IT, and PL, with the storage zone in DE. The image was `19.0-v2.rc1`. With the app and the zone in DE, three tests of `19.0-v1` lost 6.5, 24.0, and 27.9 seconds, and three of an earlier build 0.1, 4.9, and 25.2 seconds. A test ended Postgres suddenly, and a test script restored the backups into a new volume. S3 worked, the database had about 40 MB, and one order came each 0.2 or 3 seconds.
- **This is no upper limit.** The loss depends on how long before the failure the last WAL upload ended. No test had an idle database, a large write load, or the loss of a computer. The target is 1 minute at most while S3 works.
- `MP407` tells you that Postgres replayed all WAL up to the segment in the log. It does not tell you that your last commit is in this segment.
- `BACKUP_INTERVAL` is the time after which Postgres closes a WAL segment that is not full. The upload follows. The interval is not an upper limit for the loss.

Compare the newest rows with your app after each restore.

## A WAL segment is missing (MP414, MP415)

The image uploads up to four WAL segments at the same time. If you lose the volume, a later segment can be in S3 without an earlier one. This is a gap in the WAL archive. **So this can happen after each loss of a busy database.**

The missing segment can have commits that your app saw. The image does not guess:

1. It shows `MP414`, and reads the complete list in S3 again, every 10 seconds for 2 minutes. An S3 outage makes this longer.
2. If the segment arrives, the restore continues with all changes.
3. If not, it refuses with `MP415`. The volume and S3 did not change.

The time of the uploads does not matter. A later backup, a new timeline, an empty file, or two files with one name also prove a gap.

`MP415` shows these facts:

| Fact | Meaning |
|---|---|
| The first missing WAL segment | PostgreSQL cannot replay WAL past it. |
| The later WAL segments | They have changes that no restore can use, until the missing segment arrives. |
| The last known safe point | The end of the last segment before the gap. S3 has all segments up to there. Only a restore proves their content. |
| When S3 received this segment | **This is not the time of a commit.** The changes are older. After an outage, they can be hours older. |

What to do:

1. Do not delete anything. The later segments are evidence.
2. Look for the old volume. If you have it, attach it. It has all changes.
3. If the old container still runs somewhere, let it upload its WAL segments, and stop it cleanly. Then start again.
4. **To accept the loss,** set `RESTORE_TO` to a time before the safe point. You lose all changes after this time.

There is no setting that ignores a gap.

## Point-in-time recovery (RESTORE_TO)

`RESTORE_TO` sets the recovery target. The image changes only an empty volume. Keep the old volume, and attach a new one. Set `RESTORE_TO`, for example `2025-01-31T10:00:00Z`. The start refuses, and shows the approval for this recovery target. [Set it](#set-or-remove-the-approval) for the app with the new volume.

The old volume refuses with `MP409` while the restore is open, and after it is complete. It starts again if the restore fails with `MP408`.

The recovery target must follow these rules:

- It is after the end of the oldest backup, and not in the future.
- It is before a gap. A gap after the target is not a problem.
- **S3 has at least one change after the target, and before a gap.** Only this proves that Postgres stopped at the target.
- It is 1 minute or more away from the end of an earlier restore. The clocks of S3 and of Postgres can differ.

If Postgres does not reach the recovery target, there is no database. Set an earlier target. The log then shows a new approval.

**A recovery target works one time.** After a new loss, the same setting with a new approval restores the latest data, and the log says so. Remove `RESTORE_TO` after `MP407`. To recover to the same target again, change it by 1 second.

With `AUTO_RESTORE=off`, you must set both `RESTORE_FROM` and `RESTORE_TO`. For your own database, `RESTORE_FROM` is its own [backup ID](backup-identity.md#write-down-the-backup-id), also if the app has no `BACKUP_NAME`.

## A copy (RESTORE_FROM)

A copy takes the data of a different database in the same storage zone:

1. Use a new app with an empty volume.
2. Set `RESTORE_FROM` to the [backup ID](backup-identity.md#write-down-the-backup-id) of the original. For point-in-time recovery, also set `RESTORE_TO`.
3. Leave `BACKUP_NAME` out: the copy uses the ID of its own app. Only a second database in one app needs a [random ID](backup-identity.md#make-a-random-backup-id).
4. Use the same `BACKUP_PASSPHRASE` as the original. If it is only the name of a secret, the copy does not encrypt its own backups (`MP324`).
5. [Set](#set-or-remove-the-approval) the approval from `MP416` for the copy, and not for the original.

The restore only reads the backup location of the original. **But the copy has the same S3 key.** This key can change and delete the backups of the original. So make a copy only in an app that you trust. If not, use `pg_dump` and a new database with its own storage zone.

If the original runs during the copy, new WAL segments arrive all the time. If a gap stays for 2 minutes, set `RESTORE_TO` to a time several minutes in the past.

A copy with logical subscriptions is refused. It could take changes from the original.

### The jobs of a copy stay off

The copy has the scheduled jobs of the original, for example "send invoices". So `pg_cron` starts no job in a copy, and each start shows `MP411`. This stays after a restart, and after a restore of the copy.

**You cannot adopt a copy.** Adoption makes a copy an independent database with its own jobs. No setting or command does this. `ALTER SYSTEM` does not turn the jobs on. Run the commands of a job yourself. For an independent database, use `pg_dump` and a new database. **The import also starts the jobs.**

## How long it takes

Measured on Magic Containers with Bunny Storage. Each value is one measurement, and no guarantee. The first four rows are from the test image `19.0-v2.rc1`, the next two from `19.0-v1`, and all others from an earlier build. The zone was in the region of the app, if the row names no other one.

| Restore | Region | WAL segments after the backup | Time |
|---|---|---|---|
| Some MB: latest data | App in ES, zone in DE | Not counted | 47 seconds from the approval to the first query |
| Some MB: a copy, and point-in-time recovery | App in PL, zone in DE | Not counted | 67 and 101 seconds from the approval to the first query |
| 2 GB | App in ES, zone in DE | Not counted | 317 seconds from the approval to the first query, and 423 seconds from the command to delete the old app |
| 10 GB | App in ES, zone in DE | Not counted | 24.8 minutes from the approval to the first query, and 26.6 minutes from the command to delete the old app |
| 2 GB | DE | Not counted | 309 seconds from the approval to the first query, and 414 seconds from the deletion of the old app |
| 81 GB | DE | Not counted | 2 hours and 30 minutes from the approval to the first query, and 2 hours and 32 minutes from the deletion of the old app |
| 490 MB | SE | 348 | 168 seconds from the approval. The download needed 55 seconds of them. |
| An almost empty backup, and then all changes of a load | SE | 3,034, about 3 GB | 11.6 minutes from the approval. The replay needed 10.5 minutes of them. |
| 10 GB, by the test script | App in AMS, zone in DE | About 700 MB | 24.7 minutes after the stop of the old app. The download needed 16.9 minutes of them, and the replay 3.4. |

- **The restores of 2 GB, 10 GB, and 81 GB have one run for each row.** The old app stopped cleanly before its deletion. So these runs do not measure the loss of writes after a sudden failure.
- **Highest use of the new volume with `19.0-v2.rc1`:** 2.14 GB for the restore of 2 GB, and 10.35 GB for 10 GB. The values come from periodic measurements, so a short peak can be higher.
- **The number of WAL segments can decide the time.** The replay of one segment took 0.2 seconds on average. Half of them took 0.1 seconds or less, but a single one took up to 15.5 seconds. The cause is not known.
- **Use one region for the app and the storage zone.** With 76 MB of data, the replay needed 8 seconds in one region. With the app in AMS and the zone in DE, it needed 16 seconds. This is about 0.1 seconds more for each WAL segment.

## Limits

| Limit | Effect today |
|---|---|
| **No automatic restore.** | Each restore needs an operator. See [What the image cannot prove](#what-the-image-cannot-prove). |
| **No adoption of a copy.** | See [The jobs of a copy stay off](#the-jobs-of-a-copy-stay-off). |
| **No cancel.** | A crash can leave a restore open. Only its own approval continues it, or a new approval replaces it. While a restore is open, the old volume refuses with `MP409`. |
| **No tablespaces.** | The image refuses such a backup. |
| **No links except `pg_wal`.** | The image refuses a backup with a different link in the database directory with `MP408`, before any change. The volume stays without a database, and the backups do not change. See [Messages](#messages). |
| **A linked `pg_wal` becomes a normal directory.** | The WAL is then on the database volume, also if it had its own volume before. The log shows `MP421`. `19.0-v2` and `19.0-v3` refuse this restore. See [Use a volume of the official image](magic-containers-optimizations.md#use-a-volume-of-the-official-image). |
| **No update of the major version.** | The backup must be from the same major version. |

The record of the requests is in S3, at `/magic-postgres/NAME/restore.json`. It has no secret, and it is not encrypted. **Do not change or delete it.** Without it, the image can use an old recovery target again.

## Messages

`MP408`, `MP409`, and `MP420` have the reason in the log. This table has the reasons that need more than a correction of a setting:

| Reason in the log | What to do |
|---|---|
| `an earlier restore did not end` | Start the container with the volume of the restore and the same settings, and let the restore end. If this volume is lost, see [The new volume is lost too](#the-new-volume-is-lost-too). |
| `the backups changed during the restore` | A different container writes to the same backup location. Stop it, and start again. |
| `this instance does not own the place in S3` | A different volume restores the same backup location. Decide which volume is the correct one, and stop the other container. |
| `changes are missing in the backups` | See [A WAL segment is missing](#a-wal-segment-is-missing-mp414-mp415). |
| `the backups end before this moment` | Set an earlier recovery target. |
| `nobody can tell which state was current at this moment` | Set a recovery target that is more than 1 minute away from the time in the log. |
| `there is no proof that the restored database is correct` | A WAL segment can be damaged. Keep all files. Set a recovery target before the last segment in the log. |
| `the result of the last restore is not in the backups` | The last restore ended, but you lost its volume before a backup. Keep all files, and look for this volume. |
| `this volume is older than the last restore` | A restore ended on a different volume. Use that volume. This one never starts again with this backup ID. To read its old data, start it with a [random backup ID](backup-identity.md#make-a-random-backup-id) in `BACKUP_NAME`, and not with your app. Its scheduled jobs then run too. |
| `the backup has links that the restore does not support` | The log has the names of the links. The backups did not change. Remove `RESTORE_APPROVAL`. This guide has no tested steps to move such a database to a new one. **Do not replace a link while PostgreSQL runs: you can lose writes.** First stop the container, and wait for `MP215`. |
| `the volume is too small` | Attach a larger one. The log has the size. |
| `the record of earlier restores is not clear` | Make sure that the S3 key can read and write. Do not delete the record. |

[All messages](log-codes.md#backups-and-restore) are in one table.
