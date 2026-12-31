# Automatic S3 backups

Magic Postgres uses pgBackRest to back up PostgreSQL and archive completed WAL segments to S3.
PostgreSQL records changes in its write-ahead log (WAL), except writes to unlogged tables. A WAL segment is one file of this log.
[Enable backups](magic-containers.md#turn-on-backups), then check the archive status below. Recovery requires [one-time approval](restore.md).

[Test results](test-results.md) show what is tested.

**Set a real [`BACKUP_PASSPHRASE`](#encryption) before the first start.** Without one, the backups are not encrypted, and the log shows `MP324`.

**In tests, WAL segments reached S3 within seconds.** With `19.0-v3.rc1` in IT and storage in DE, the longest measured delay was 10.3 seconds.
The test wrote about 153 MB. A different test with `19.0-v2.rc1` wrote small orders for 24 hours. Every 2 minutes, it checked the age of the oldest WAL segment that waited for upload. While S3 was open, this age was at most 1 second with this image. The app was in PL, and the storage zone in a different region, DE. With `19.0-v1`, and both in DE, it was at most 19 seconds. This test did not time each upload, so it can miss a longer delay in the 2 minutes between checks. An earlier build in SE had a delay of 13.4 seconds during a large load.
With 50 updates per second for 30 minutes, the delay reached 8.7 seconds.

## Is my data safe now?

```sh
bunny apps console --container db -- magic-postgres status
```

Run the `bunny` commands in the folder of `bunny.jsonc`. With local Docker, use `docker exec db magic-postgres status`. `db` is the name of your container.

Read the line `Protection`:

| Text | Meaning |
|---|---|
| `Protected` | The image has evidence for each part. Only a restore proves a backup. |
| `AT RISK` | There is a known problem. Read the other lines, and the log. |
| `not known` | A part of the evidence is missing, for example after a start. This is not a good state. |
| `Backups are off` | There is no protection. |

The status command does not connect to S3. The line `S3` shows the time of the last check.

**Keep the [backup ID](backup-identity.md#write-down-the-backup-id).** You need it if you lose the app.

### Make a backup now

```sh
bunny apps console --container db -- magic-postgres backup now
```

`MP706` means that the image accepted the request, and not that a backup exists. Run `status` until the line `Your request` says `done`.

A request uses the normal schedule, so two backups never run at the same time. After a backup, the next request must wait 10 minutes. After a failure, it must wait 1 minute. The status can stay `AT RISK` until a new backup is complete, so ask again.

### The same in the log

See [Read the log](log-codes.md#read-the-log).

**The newest line alone is not the answer.** For example, `MP308` can come after `MP314` while the gap is still open. Answer these questions in this order:

| Question | If yes |
|---|---|
| Is there an `MP314` without a later `MP315`? | There is a gap in the WAL archive. **If you lose the volume now, you lose all changes since the start of the gap.** |
| Is there an `MP313` without a later `MP308`? | If you lose the volume now, you can lose changes. The image makes a new full backup. |
| Does the newest start have an `MP327`? | **If you lose the volume, you cannot restore from this backup location.** Do [the step for the cause](#new-backup-location-after-a-restore). |
| Is there an `MP311` without a later `MP312`? | WAL segments wait on the volume for upload. If you lose the volume, you lose their changes. |
| Is there an `MP309` without a later `MP308` or `MP315`? | The image could not make or confirm a backup. Read the reason in the log. |
| Is there an `MP308`? | A backup is complete, and its files are in S3. |

`MP316` to `MP318` are about space and cost. They do not answer this question.

## Encryption

The image encrypts the backups only with a real `BACKUP_PASSPHRASE`. It never makes one. The line `Encryption` of the status shows the result:

| `BACKUP_PASSPHRASE` | Backups | Log |
|---|---|---|
| A real passphrase | Encrypted | No message |
| Not set | **Not encrypted** | `MP324` at each start |
| The name of a secret, for example `SECRET_BACKUP_PASSPHRASE` | **Not encrypted** | `MP324` at each start |
| The same name, with backups that `19.0-v1` or `19.0-v2` encrypted with it | Encrypted, but everybody can know the name | `MP325` at each start |

The CLI sends the name of a secret if `.env` does not have its value.

[Magic Containers tests](test-results.md#platform-and-local-tests-by-feature) restored encrypted backups with a real passphrase.
With a missing secret, the image reported `MP324` and restored an unencrypted backup.
After an update from `19.0-v2` with a secret name, the backups stayed encrypted.
The image reported `MP325` and restored all 1,000 rows to a new volume.

**The setting must fit the existing backups.** With a wrong or missing passphrase, the image refuses with `MP304`. It also refuses a new passphrase for backups without encryption. It never encrypts existing backups again.

### New backup location after a restore

**If you changed `BACKUP_NAME` after a restore on `19.0-v2`, keep the volume.**
That backup location lacks the timeline history file from the restore.
PostgreSQL starts a new timeline after each restore, and this file says where it begins.
Without the file, the image refuses to restore from that location.

`19.0-v2` and `19.0-v3` give no warning. From `19.0-v4`, the image checks the active backup location at each start:

- **`MP326`:** the image copied the missing file from the volume, and compared the copy in S3. No step is necessary.
  Before the copy, it proved that the WAL segments in S3 come from this database.
  Before and after the copy, it also used the checks of a restore. They accept this location for the newest data.
- **`MP327`:** the image could not repair the location. The database runs, and WAL archiving continues.
  **If you lose the volume now, you cannot restore from this location.** The warning comes at each start until you do the step.
- **No message:** the location has the timeline history that it needs.

The image never replaces a history file that exists in S3.
While `MP327` applies, the line `Protection` of the status shows `AT RISK`.
If S3 stops answering during the check, the check ends after about one minute. The database then starts with `MP327`.

**Keep the volume until a later start shows no `MP327`, and then `MP308`.** `MP308` alone is not sufficient.

**With `MP325`, do not change only `BACKUP_NAME`.** The new backups are then not encrypted.
[Set a new `BACKUP_PASSPHRASE` together with `BACKUP_NAME`](#encrypt-the-backups-of-an-existing-database).

Then do the step for the cause in the log:

| Cause of `MP327` | Meaning | Step |
|---|---|---|
| Conflict | The location does not match the timeline history on the volume. For example, S3 has a different or damaged file with the same name. Or nothing proves that the WAL segments in S3 come from this database. Or a restore refuses the location for a different reason, for example a missing WAL segment. The log names the reason. | Set `BACKUP_NAME` to a new [random ID](backup-identity.md#make-a-random-backup-id). Wait for `MP308`. |
| Conflict, and the volume has no valid history file | The file in S3 is wrong, and the volume cannot give a new location a correct one. | Export the data with `pg_dump`. A new `BACKUP_NAME` does not help. |
| No source | The volume has no valid history file. | Export the data with `pg_dump`. A new `BACKUP_NAME` does not help. |
| Upload | The image could not copy the file, or could not check it in S3. | Make sure that S3 works, and that the key can write. Start the container again. Each start tries again, also if only the check after the copy failed. |

**After `MP326`, the image refuses a recovery target (`RESTORE_TO`) between the earlier restore and the repair.**
It uses the time when S3 receives the history file as the start of the new timeline.
In the local test, the location has backups only on timeline 2.
The target is more than 1 minute before the repair.
The log shows `MP420` and `no backup leads to timeline 1`.
The image offers no approval.

From `19.0-v3`, the image copies the timeline history to a new backup location.
Only local tests cover the repair, the warning and this refusal.

### Encrypt the backups of an existing database

You need this after `MP324` or `MP325`. The database gets a new backup location, with a new full backup.

- **Keep the volume.** From the new backup location, you cannot restore to a time before its first backup.
- **The old backups stay, and are as readable as before.** The image does not delete them, and they cost money.

1. **Make sure that the database is on a volume.** `bunny apps volumes list` must show one at `/var/lib/postgresql`. Then look at the log of the last start. **With `MP206`, stop:** the database is only in the container, and step 3 deletes it. `MP308` can then come for a new, empty database. First read [the rules for a copy](magic-containers.md#copy-a-database-without-a-volume-mp206).
2. Write down the old [backup ID](backup-identity.md#write-down-the-backup-id). After `MP325`, also write down the name in `BACKUP_PASSPHRASE`. A restore from the old backups needs them.
3. Make a file [as for a secret](magic-containers.md#a-secret), with two settings: a new `BACKUP_PASSPHRASE` from `openssl rand -hex 24`, and `BACKUP_NAME` with a [random ID](backup-identity.md#make-a-random-backup-id). **Send both together.** With only one of them, the image refuses, or the new backups are not encrypted.
4. Keep both in your password manager. Write `BACKUP_NAME` into `bunny.jsonc` too.
5. Wait for `MP308`. The line `Encryption` of the status must say `on`. Make sure that your data is there.
6. Delete the old backups only when you do not need to restore from them.

A local test sent both settings, and then restored the database from the new backup location. Nobody tested these steps on Magic Containers.

## S3 does not answer

The database continues to work, and the WAL segments wait on the volume. **Nobody tested a real outage of Bunny Storage, or an outage of hours.** See [Test results](test-results.md#not-tested).

A full volume stops Postgres. To prevent this, the image drops waiting WAL segments without an upload. This leaves a gap in the WAL archive.
The image does this only if all of these conditions are true:

1. An upload of the oldest WAL segment failed, or exceeded its time limit.
2. The free space is under the limit. The limit is a tenth of the volume, but 256 MB or more, and 4 GB or less. For a volume under 1 GB, it is a quarter.
3. The waiting WAL segments use a quarter of the limit or more. If other data fills the volume, the image keeps the segments.

Then it does this:

1. It writes the gap to its record on the volume. 1 MB of reserved space makes this possible on a full volume. **If it cannot write the record, it keeps all WAL segments**, and Postgres can stop.
2. It drops all waiting WAL segments. PostgreSQL cannot replay WAL past the first missing segment.
3. It requests a checkpoint, so that Postgres can remove the dropped segments.

The log shows `MP314`, also after each restart. The backups from before the gap stay.

**When S3 returns**, the image makes a new full backup. It checks S3 every minute, and starts earlier if a WAL segment arrives. Then pgBackRest downloads this backup, and checks each file. Only after that, the log shows `MP315`.

A recovery target inside the gap is never possible.

### When the gap begins and ends

- **`since` is a limit, and not the time of a commit.** It is when Postgres completed the last WAL segment before the gap. The missing changes start at about this time.
- `since` is `unknown` if the image has no proof. For example, no WAL segment arrived before, or an earlier one is missing in S3.
- `found` is when the image found the gap. This can be hours after `since`.
- **Many outages make one range.** It begins at the first open gap, also after a restart. S3 can have WAL segments between two gaps, but no restore can use them.
- The range ends at the end of the checked full backup. `MP315` shows this time as `until`.
- If a new gap begins during the check, all gaps stay open. The image then makes one more full backup.

**S3 must answer when the container starts.** Do not restart the container during an outage. If you do, the database waits for S3.

## Old backups

The image deletes backups that nobody needs for the last `BACKUP_DAYS`, 14 by default. No setting is necessary.

- **More than 14 days stay.** Each restore needs a full backup from before its recovery target, and the image makes one each week. So S3 has up to about 3 weeks. The two newest full backups always stay.
- **The image checks for old backups after each backup and each start.** With the normal schedule, it finds an old full backup about one time each week.
- **It first downloads all backups, and checks each file.** A download can have a cost. Then it deletes one full backup, with its incremental backups and WAL segments, and checks S3 again.
- **During the check, no backup starts**, also not with `backup now`. WAL archiving continues. The check stops after 6 hours, or if WAL segments are missing.
- **The check can take 30 minutes.** It took 28 minutes for 60,000 small WAL segments. A database with constant writes makes this number in 3 weeks. We measured this one time on Magic Containers in DE, without a load on a database. Large files or a different region can need more time. The check uses about one CPU.
- `MP317` names the deleted backups. After `MP319`, the image deletes nothing until its next start. If the container stops before the image checked S3 again, the image does not repeat this last check.
- **Do not delete single files, and do not run `pgbackrest expire`.** You can lose the last good backup.

### When old backups stay (MP318)

If one condition is not proven, the image deletes nothing more, and the log shows `MP318` with the reason. The database and the backups continue. **The storage and its cost grow until the reason is gone.**

| Reason | What happens next |
|---|---|
| More than 100 GB | **The image never deletes.** It does not check this amount of data. `MP318` comes after each backup and each start. Watch the size of the storage zone. |
| `did not confirm the backups that stay`, and then the cause | See the next table. The image tries again after the next backup. |
| `wants to delete something different` | After a deletion that did not end, the next backup corrects the list, and the image then tries again. Some old files can stay until it deletes the next full backup. |
| A gap, or a damaged backup | Old backups stay until a good full backup without a gap after it is older than `BACKUP_DAYS`. |
| A long time without a backup | The same. The image cannot be sure that its clock is correct. |

After `did not confirm the backups that stay`, the log has one of these causes:

| Cause | What it means |
|---|---|
| `the check stopped at its time limit` | The check needed more than 6 hours. |
| `there is a new gap in the changes` | The image stopped the check, because a new full backup is more important. |
| `S3 does not answer`, or a different problem with S3 | pgBackRest failed. Correct the problem, if it is not only temporary. |
| `the backup tool reports the error`, with a number | pgBackRest failed for a different reason. |
| `could not read the list` | pgBackRest did not get its own lists from S3. |
| `does not understand the answer` | The answer has a part that the image does not know. |
| `the change files have an error` | The WAL segments have an error. The counts show how many are missing or damaged. |
| `the backup ... has an error` | The same for one backup, with its name. |
| `did not include the backup`, or `is not in the list` | The check did not cover a backup that must stay. |

The log never has the output of pgBackRest, because it can have details of your storage.

After a restore from these backups, the database has a new timeline. **All backups from before the restore stay** until a full backup from after it is older than `BACKUP_DAYS`. This needs no action, so there is no message.

### What is tested

**Nobody tested the deletion after 14 real days.** See [the runs](test-results.md#deletion-of-old-backups).

## The backup location is not clear (MP307)

The backup location is the folder in S3 for the backups and WAL segments of one database. With `MP307`, this folder has files, but no complete backup. This can happen when the first start of the backups was interrupted. The image cannot prove who owns these files. It never repairs or deletes them.

1. Do not delete anything yet.
2. **You have the volume with the data:** [set](magic-containers.md#change-something-later) `BACKUP_NAME` to a [random ID](backup-identity.md#make-a-random-backup-id). The first full backup starts immediately. Wait for `MP308`.
3. **The volume is empty, and you expected data:** attach the volume with the data. Do not continue with a new ID.
4. **The database is new, and there is no data to lose:** set `BACKUP_NAME` to a random ID, as in step 2.
5. Examine the files in the old backup location later. Delete them only if you know what they are.

**After you delete all files of a backup location, `MP307` can stay.** Bunny Storage keeps the folder of a deleted file. The image starts if `archive/main` and `backup/main` are empty. It refuses with `MP307` if one of them still has an entry, also if this is only an empty folder. Then use a random ID, as in step 2.

A [local S3 test](test-results.md#platform-and-local-tests-by-feature) simulates these folder responses.
On Bunny Storage, the test used an incomplete backup and an empty volume.
The image refused to start with `MP307` and left all eight entries unchanged.

## Events for programs

Each message about the backups of a running database is also one line of JSON in the log. See [Events in the log](webhook.md#events-in-the-log).
