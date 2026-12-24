# Restore

**This image cannot restore yet.** With an empty volume and a backup in S3, it refuses with `MP401`, `MP402`, or `MP403`.

The code for the restore exists, and the image has it. It stays off until the image can prove that it is the only instance. Only a test program turns it on. This guide has two parts: what you can do today, and how the restore works when it is on.

**Nobody tested a restore with Bunny S3 or on Magic Containers.** All tests use a local S3 stand-in.

## What you can do today

1. **Do not delete the volume or the backups.**
2. Stop each other container that uses the same volume or the same `BACKUP_NAME`.
3. **You have the volume:** attach it again at `/var/lib/postgresql`, and start the container. The database starts from the volume, and needs no restore.
4. **You do not have the volume:** keep the backups, and keep `BACKUP_PASSPHRASE`. Wait for an image that can restore. Do not continue with an empty database under the same name.

**Do not run `pgbackrest restore` yourself.** If a change file is missing, Postgres stops there, opens the database, and reports success. You then lose changes, and no message tells you.

## The newest data

With `AUTO_RESTORE=on` and an empty volume, the image restores the newest data:

1. It selects the newest good backup, and makes a list of all change files after it.
2. It writes the database into a second folder on the volume.
3. Postgres repeats the changes. Nobody can connect, and no scheduled job runs.
4. The image compares what Postgres reports with the plan.
5. It reads the list in S3 again. If there are newer changes now, it refuses with `MP408`.
6. The database gets its name in one last step.

A stop or a crash before the last step leaves no database. The next start begins from zero. The restore never changes the backups.

### What you can lose

**No message proves that you lost nothing.** The image sees only what is in S3.

- Changes that waited on the lost volume are gone. The image cannot count them.
- `MP407` tells you that Postgres repeated all changes up to the file in the log. It does not tell you that your last commit is in this file.
- `BACKUP_INTERVAL` is how often an idle or slow database sends its changes. It is not a guarantee for the loss.

Compare the newest rows with your app after each restore.

## A change file is missing (MP414, MP415)

The image uploads up to four change files at the same time. If the volume goes away, a later file can be in S3 without an earlier one. **So this can happen after each loss of a busy database.**

The missing file can have commits that your app saw. The image does not guess:

1. It shows `MP414`, and reads the complete list in S3 again, each 10 seconds for 2 minutes. An S3 outage makes this longer.
2. If the file arrives, the restore continues with all changes.
3. If not, it refuses with `MP415`. The volume and S3 did not change.

The time of the uploads does not matter. A later backup, a new timeline, an empty file, or two files with one name also prove a gap.

`MP415` shows these facts:

| Fact | Meaning |
|---|---|
| The first missing change file | No restore can go past it. |
| The later change files | They have changes that no restore can use, until the missing file arrives. |
| The last known safe point | The end of the last file before the gap. S3 has all files up to there. Only a restore proves their content. |
| When S3 received this file | **This is not the time of a commit.** The changes are older. After an outage, they can be hours older. |

What to do:

1. Do not delete anything. The later files are evidence.
2. Look for the old volume. If you have it, attach it. It has all changes.
3. If the old container still runs somewhere, let it send its files, and stop it cleanly. Then start again.
4. **To accept the loss,** set `RESTORE_TO` to a moment before the safe point. You lose all changes after this moment.

There is no setting that ignores a gap.

## A moment (RESTORE_TO)

The image changes only an empty volume. Keep the old volume, and attach a new one. Set `RESTORE_TO`, for example `2026-12-24T10:00:00Z`.

The moment must follow these rules:

- It is after the end of the oldest backup, and not in the future.
- It is before a gap. A gap after the moment is not a problem.
- **At least one change after the moment is in S3, before a gap.** Only this proves that Postgres stopped at the correct place.
- It is 1 minute or more away from the end of an earlier restore. The clocks of S3 and of Postgres can differ.

If Postgres does not get to the moment, there is no database. Select an earlier moment, and deploy again.

**A moment works one time.** The same setting later gives the newest data, and the log says so. Remove `RESTORE_TO` after `MP407`. To return to the same moment again, change it by 1 second.

With `AUTO_RESTORE=off`, you must set both `RESTORE_FROM` and `RESTORE_TO`. For your own database, `RESTORE_FROM` is its own `BACKUP_NAME`.

## A copy (RESTORE_FROM)

A copy takes the data of a different database in the same storage zone:

1. Use a new app with an empty volume.
2. Set `BACKUP_NAME` to a new name. The place must be empty.
3. Set `RESTORE_FROM` to the `BACKUP_NAME` of the original. Set `RESTORE_TO` if you want a moment.
4. Use the same `BACKUP_PASSPHRASE` as the original.

The restore only reads the place of the original. **But the copy has the same S3 key.** This key can also write there.

If the original works during the copy, new files arrive all the time. If a gap stays for 2 minutes, set `RESTORE_TO` to a moment some minutes ago.

A copy with logical subscriptions is refused. It could take changes from the original.

### The jobs of a copy stay off

The copy has the scheduled jobs of the original, for example "send invoices". So `pg_cron` starts no job in a copy, and each start shows `MP411`. This stays after a restart, and after a restore of the copy.

**You cannot adopt a copy yet.** Adoption makes a copy an independent database with its own jobs. The code for it exists, but no setting or command uses it. `ALTER SYSTEM` does not turn the jobs on. Run the commands of a job yourself.

## Limits

| Limit | Effect today |
|---|---|
| **No proof of a single instance.** | The lock protects one volume on one computer. Nothing in S3 stops a second container with a different volume. This is why the restore is off. |
| **The checks are not a lock.** | The image reads S3 again before the last step. A different instance can still write after this look. |
| **No adoption of a copy.** | Its jobs stay off. |
| **No cancel.** | A crash can leave a request open. The image then accepts only the same `RESTORE_FROM` and `RESTORE_TO`. No setting gives the request up. |
| **No tablespaces.** | The image refuses such a backup. |
| **No update of the major version.** | The backup must be from the same major version. |

The record of the requests is in S3, at `/magic-postgres/NAME/restore.json`. It has no secret, and it is not encrypted. **Do not change or delete it.** Without it, an old moment can run again.

## Messages

`MP408` and `MP409` have the reason in the log. This table has the reasons that need more than a correction of a setting:

| Reason in the log | What to do |
|---|---|
| `an earlier restore did not end` | Deploy the same `RESTORE_FROM` and `RESTORE_TO` again, and let the restore end. |
| `the backups changed during the restore` | A different container writes to the same place. Stop it, and start again. |
| `changes are missing in the backups` | See [A change file is missing](#a-change-file-is-missing-mp414-mp415). |
| `the backups end before this moment` | Select an earlier moment. |
| `nobody can tell which state was current at this moment` | Select a moment that is more than 1 minute away from the one in the log. |
| `there is no proof that the restored database is correct` | A change file can be damaged. Keep all files. Select a moment before the last file in the log. |
| `the result of the last restore is not in the backups` | The last restore ended, but its volume went away before a backup. Keep all files, and look for this volume. |
| `the volume is too small` | Attach a larger one. The log has the size. |
| `the record of earlier restores is not clear` | Make sure that the S3 key can read and write. Do not delete the record. |

[All messages](messages.md#backups-and-restore) are in one table.
