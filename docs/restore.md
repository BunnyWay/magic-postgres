# Restore

**This image cannot restore yet.** With an empty volume and a backup in S3, it refuses with `MP401`, `MP402`, or `MP403`. With an approval in the settings, the current source refuses with `MP417`, `MP418`, or `MP419`.

The code for the restore exists, and the image has it. It stays off until the image can prove that it is the only instance. Only a test program turns it on. This guide has two parts: what you can do today, and how the restore works when it is on.

**Nobody tested the restore of the image on Magic Containers.** Its tests use a local S3 stand-in. A separate test helper restored up to 10 GB there from Bunny Storage. This proves those backups, and not the restore of the image. See the [test evidence](release-gates.md#evidence-ledger).

## What you can do today

1. **Do not delete the volume or the backups.**
2. Stop each other container that uses the same volume or the same `BACKUP_NAME`.
3. **You have the volume:** attach it again at `/var/lib/postgresql`, and start the container. The database starts from the volume, and needs no restore.
4. **You do not have the volume:** keep the backups, and keep `BACKUP_PASSPHRASE`. Wait for an image that can restore. Do not continue with an empty database under the same name.

**Do not run `pgbackrest restore` yourself.** If a change file is missing, Postgres stops there, opens the database, and reports success. You then lose changes, and no message tells you.

## A lost volume (RESTORE_APPROVAL)

**The private test image (`e8159a0`) does not have this.** There, an empty volume with a backup in S3 gives `MP401`. The rest of this section is about the current source, which nobody tested on Magic Containers.

**The current source offers and checks an approval. It does not restore with it.** A start from the original volume needs no approval, and a new database in an empty place needs none.

**Each restore to an empty volume needs an approval:** the newest data, a moment, and a copy. `AUTO_RESTORE=on` does not replace it, and the proof of a single instance will not replace it.

1. Look for the old volume. If you have it, attach it, and stop here.
2. Stop the old instance, and make sure that it cannot start again. **The image cannot check this.**
3. Start the image with the empty volume. `MP416` shows the setting, for example `RESTORE_APPROVAL=APP/NAME/ID`.
4. Set it, and deploy again with the same volume. A correct approval gives `MP418` today.

An approval is for one volume, one app, one backup name, one `RESTORE_FROM` and `RESTORE_TO`, and the state of the backups at that time. It works one time. There is no value such as `true`.

After a crash or a stop, the same approval continues on the same volume. After a failure or a result, a restore needs a new one.

| Case | Result |
|---|---|
| A different empty volume, app, or backup name | `MP417`, or `MP419` if the place has no backup |
| The backups have a new timeline or a different database | `MP417` |
| `RESTORE_FROM` or `RESTORE_TO` changed after the approval | `MP417`. Today, both settings give `MP403`. |
| The approval already had a result | `MP417`. A new loss needs a new approval. |
| An earlier recovery did not end, and its volume is lost | No approval. No setting gives the open recovery up. |
| `BUNNYNET_MC_APPID` is missing, or has no single value | No approval. No other name replaces it. |
| No volume is attached | No approval |

### What is missing before it can restore

| Missing guarantee | Why the approval does not replace it |
|---|---|
| **The old instance ended, and cannot write again.** | The operator says so. The image has no proof from the platform. |
| **Only one recovery runs for one backup name.** | Two empty volumes can each have a correct approval. S3 has no safe lock. |
| **The volume is not a copy.** | A copy has the same ID. The platform gives the image no ID of the volume. |
| **The app is the correct one.** | A person can also set `BUNNYNET_MC_APPID`. It names the app, and not an instance. |

"One pod writes to a volume" protects a restart on the same volume. It says nothing about two volumes.

## The newest data

With an approval and an empty volume, the image restores the newest data. Without an approval, it refuses with `MP420`, or with `MP402` if `AUTO_RESTORE` is `off`.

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

The image changes only an empty volume. Keep the old volume, and attach a new one. Set `RESTORE_TO`, for example `2026-12-24T10:00:00Z`. The start refuses, and shows the approval for this moment. Set it, and deploy again.

The moment must follow these rules:

- It is after the end of the oldest backup, and not in the future.
- It is before a gap. A gap after the moment is not a problem.
- **At least one change after the moment is in S3, before a gap.** Only this proves that Postgres stopped at the correct place.
- It is 1 minute or more away from the end of an earlier restore. The clocks of S3 and of Postgres can differ.

If Postgres does not get to the moment, there is no database. Select an earlier moment, and deploy again.

**A moment works one time.** After a new loss, the same setting with a new approval gives the newest data, and the log says so. Remove `RESTORE_TO` after `MP407`. To return to the same moment again, change it by 1 second.

With `AUTO_RESTORE=off`, you must set both `RESTORE_FROM` and `RESTORE_TO`. For your own database, `RESTORE_FROM` is its own `BACKUP_NAME`.

## A copy (RESTORE_FROM)

A copy takes the data of a different database in the same storage zone:

1. Use a new app with an empty volume.
2. Set `BACKUP_NAME` to a new name. The place must be empty.
3. Set `RESTORE_FROM` to the `BACKUP_NAME` of the original. Set `RESTORE_TO` if you want a moment.
4. Use the same `BACKUP_PASSPHRASE` as the original.
5. Set the approval from `MP416`, and deploy again.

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
| **No cancel.** | A crash can leave a request open. The image then accepts only the same approval, `RESTORE_FROM`, and `RESTORE_TO`, on the same volume. No setting gives the request up. |
| **No tablespaces.** | The image refuses such a backup. |
| **No update of the major version.** | The backup must be from the same major version. |

The record of the requests is in S3, at `/magic-postgres/NAME/restore.json`. It has no secret, and it is not encrypted. **Do not change or delete it.** Without it, an old moment can run again.

## Messages

`MP408`, `MP409`, and `MP420` have the reason in the log. This table has the reasons that need more than a correction of a setting:

| Reason in the log | What to do |
|---|---|
| `an earlier restore did not end` | Deploy the same settings with the same volume again, and let the restore end. |
| `the backups changed during the restore` | A different container writes to the same place. Stop it, and start again. |
| `changes are missing in the backups` | See [A change file is missing](#a-change-file-is-missing-mp414-mp415). |
| `the backups end before this moment` | Select an earlier moment. |
| `nobody can tell which state was current at this moment` | Select a moment that is more than 1 minute away from the one in the log. |
| `there is no proof that the restored database is correct` | A change file can be damaged. Keep all files. Select a moment before the last file in the log. |
| `the result of the last restore is not in the backups` | The last restore ended, but its volume went away before a backup. Keep all files, and look for this volume. |
| `the volume is too small` | Attach a larger one. The log has the size. |
| `the record of earlier restores is not clear` | Make sure that the S3 key can read and write. Do not delete the record. |

[All messages](messages.md#backups-and-restore) are in one table.
