# Automatic S3 backups

Magic Postgres uses pgBackRest to back up PostgreSQL and archive completed WAL segments to S3.
[Enable backups](magic-containers.md#turn-on-backups), then check the archive status below. Recovery requires [one-time approval](restore.md).

[Test results](test-results.md) show what is tested.

**Give `BACKUP_PASSPHRASE` its real value:** with the name of a secret, for example `SECRET_BACKUP_PASSPHRASE`, the image encrypts the backups with this name.

**Changes reach S3 in some seconds.** With the test image `19.0-v2.rc1` in IT and the storage zone in DE, the longest measured delay was 12.1 seconds during a load of about 150 MB. A different test wrote small orders for 24 hours, and looked each 2 minutes at the oldest change file that waited. While S3 was open, its age was at most 1 second with this image. The app was in PL, and the storage zone in a different region, DE. With `19.0-v1`, and both in DE, it was at most 19 seconds. This test did not time each upload, so a delay between two looks can be longer. An earlier build in SE had 13.4 seconds during a large load, and 8.7 seconds in 30 minutes with 50 updates each second.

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

The status does not look at S3. The line `S3` shows the time of the last look.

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
| Is there an `MP314` without a later `MP315`? | There is a gap. **If you lose the volume now, you lose all changes since the start of the gap.** |
| Is there an `MP313` without a later `MP308`? | If you lose the volume now, you can lose changes. The image makes a new full backup. |
| Is there an `MP311` without a later `MP312`? | Changes wait on the volume. If you lose the volume, you lose them. |
| Is there an `MP309` without a later `MP308` or `MP315`? | The image could not make or confirm a backup. Read the reason in the log. |
| Is there an `MP308`? | A backup is complete, and its files are in S3. |

`MP316` to `MP318` are about space and cost. They do not answer this question.

## S3 does not answer

The database continues to work, and the changes wait on the volume. **Nobody tested a real outage of Bunny Storage, or an outage of hours.** See [Test results](test-results.md#not-tested).

A full volume stops Postgres. So the image gives up changes before that, but only if all of this is true:

1. An upload of the oldest change failed, or took too long.
2. The free space is under the limit. The limit is a tenth of the volume, but 256 MB or more, and 4 GB or less. For a volume under 1 GB, it is a quarter.
3. The changes that wait use a quarter of the limit or more. If other data fills the volume, the image keeps the changes.

Then it does this:

1. It writes the gap to its record on the volume. 1 MB of reserved space makes this possible on a full volume. **If it cannot write the record, it keeps all changes**, and Postgres can stop.
2. It gives up all changes that wait. After the first missing change, no restore can use the others.
3. It asks Postgres for a checkpoint, which makes space.

The log shows `MP314`, also after each restart. The backups from before the gap stay.

**When S3 returns**, the image makes a new full backup. It looks at S3 each minute, and starts earlier if a change arrives. Then the backup tool downloads this backup, and checks each file. Only after that, the log shows `MP315`.

You can never restore to a moment inside the gap.

### When the gap begins and ends

- **`since` is a limit, and not the time of a commit.** It is when Postgres completed the last change file before the gap. The missing changes come after about this time.
- `since` is `unknown` if the image has no proof. For example, no file arrived before, or an earlier file is gone in S3.
- `found` is when the image found the gap. This can be hours after `since`.
- **Many outages make one range.** It begins at the first open gap, also after a restart. S3 can have files between two gaps, but no restore can use them.
- The range ends at the end of the checked full backup. `MP315` shows this moment as `until`.
- If a new gap begins during the check, all gaps stay open. The image then makes one more full backup.

**S3 must answer when the container starts.** Do not restart the container during an outage. If you do, the database waits for S3.

## Old backups

The image deletes backups that nobody needs for the last `BACKUP_DAYS`, 14 by default. No setting is necessary.

- **More than 14 days stay.** Each restore needs a full backup from before its moment, and there is one each week. So S3 has up to about 3 weeks. The two newest full backups always stay.
- **The image looks after each backup and each start.** With the normal schedule, it finds an old full backup about one time each week.
- **It first downloads all backups, and checks each file.** A download can have a cost. Then it deletes one full backup, with its small backups and changes, and looks at S3 again.
- **During the check, no backup starts**, also not with `backup now`. The changes still go to S3. The check stops after 6 hours, or if changes are missing.
- **The check can need 30 minutes.** It needed 28 minutes for 60,000 small change files. A database with constant writes makes so many in 3 weeks. We measured this one time on Magic Containers in DE, without a load on a database. Large files or a different region can need more time. The check uses about one CPU.
- `MP317` names the deleted backups. After `MP319`, the image deletes nothing until its next start. If the container stops before the image looked at S3 again, it forgets this last look.
- **Do not delete single files, and do not run `pgbackrest expire`.** You can lose the last good backup.

### When old backups stay (MP318)

If one proof is missing, the image deletes nothing more, and the log shows `MP318` with the reason. The database and the backups continue. **The storage and its cost grow until the reason is gone.**

| Reason | What happens next |
|---|---|
| More than 100 GB | **The image never deletes.** It does not check so much. `MP318` comes after each backup and each start. Watch the size of the storage zone. |
| `did not confirm the backups that stay`, and then the cause | See the next table. The image tries again after the next backup. |
| `wants to delete something different` | After a deletion that did not end, the next backup corrects the list, and the image then tries again. Some old files can stay until it deletes the next full backup. |
| A gap, or a damaged backup | Old backups stay until a good full backup without a gap after it is older than `BACKUP_DAYS`. |
| A long time without a backup | The same. The image cannot be sure that its clock is correct. |

After `did not confirm the backups that stay`, the log has one of these causes:

| Cause | What it means |
|---|---|
| `the check stopped at its time limit` | The check needed more than 6 hours. |
| `there is a new gap in the changes` | The image stopped the check, because a new full backup is more important. |
| `S3 does not answer`, or a different problem with S3 | The backup tool failed. Correct the problem, if it is not only temporary. |
| `the backup tool reports the error`, with a number | The tool failed for a different reason. |
| `could not read the list` | The tool did not get its own lists from S3. |
| `does not understand the answer` | The answer has a part that the image does not know. |
| `the change files have an error` | The counts show how many are missing or damaged. |
| `the backup ... has an error` | The same for one backup, with its name. |
| `did not include the backup`, or `is not in the list` | The check did not cover a backup that must stay. |

The log never has the text of the tool, because it can have details of your storage.

After a restore from these backups, the database has a new timeline. **All backups from before the restore stay** until a full backup from after it is older than `BACKUP_DAYS`. This needs no action, so there is no message.

### What is tested

**Nobody tested the deletion after 14 real days.** See [the runs](test-results.md#deletion-of-old-backups).

## The place in S3 is not clear (MP307)

The place has files, but no complete backup. This can happen when the first start of the backups was interrupted. The image cannot prove who owns these files. It never repairs or deletes them.

1. Do not delete anything yet.
2. **You have the volume with the data:** [set](magic-containers.md#change-something-later) `BACKUP_NAME` to a [random ID](backup-identity.md#make-a-random-backup-id). The first full backup starts immediately. Wait for `MP308`.
3. **The volume is empty, and you expected data:** attach the volume with the data. Do not continue with a new ID.
4. **The database is new, and there is no data to lose:** set `BACKUP_NAME` to a random ID, as in step 2.
5. Look at the files in the old place later. Delete them only if you know what they are.

**After you delete all files of a place, `MP307` can stay.** Bunny Storage keeps the folder of a deleted file. The image starts if `archive/main` and `backup/main` are empty. It refuses with `MP307` if one of them still has an entry, also if this is only an empty folder. Then use a random ID, as in step 2.

A [local S3 test](test-results.md#platform-and-local-tests-by-feature) simulates these responses. The tests on Bunny Storage did not cover these cases.

## Events for programs

Each message about the backups of a running database is also one line of JSON in the log. See [Events in the log](webhook.md#events-in-the-log).
