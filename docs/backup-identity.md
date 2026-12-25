# The backup ID

**You do not choose a name for the backups.** The image uses the ID of your app. This is the backup ID.

The backups are in your storage zone, at `/magic-postgres/BACKUP_ID/repo`. The ID stays the same after a restart, a changed setting, and an undeploy with a new deploy. A new app has a new ID.

| Identity | What it does | What it does not do |
|---|---|---|
| Name of the app | People read it. | It never selects a backup. |
| Backup ID: the ID of the app, or `BACKUP_NAME` | Selects the place in S3. | It does not prove who owns the backup. |
| PostgreSQL system ID | Shows that a volume and a backup belong together. | It cannot select a place. A copy can have the same one. |

## Write down the backup ID

Do this after the first deploy. You need the ID if you lose the app.

```sh
bunny apps exec --container db -- magic-postgres status
```

Keep the lines `Storage zone` and `Backup ID` with your passphrase. The old test image `e8159a0` does not have these lines. Its log shows `The place in S3 is /magic-postgres/…/repo`.

Use one storage zone for each database.

## When you need BACKUP_NAME

`BACKUP_NAME` replaces the ID of the app. Only these cases need it:

| Case | Value |
|---|---|
| [A new app for the same database](#a-new-app-for-the-same-database) | The backup ID of the old app |
| A second database in one app, also [a copy](#a-copy) | A [random ID](#make-a-random-backup-id), because both have the same app ID |
| `MP306`, `MP307`, or `MP413` asks for a new ID | A [random ID](#make-a-random-backup-id) |
| There is no app ID, for example outside of Magic Containers (`MP101`) | A [random ID](#make-a-random-backup-id) |

Set it in `env` of `bunny.jsonc`, before the first deploy of the app. Then check the file. The check connects to nobody:

```sh
sh templates/check-backup-name.sh ~/my-db
```

It cannot see which IDs other apps use.

**Never change, add, or remove `BACKUP_NAME` for an existing database**, except after one of these messages. The image does not move files in S3. With a different ID, it starts a second set of backups, and the first set gets no new changes. If your database already has a `BACKUP_NAME`, keep it.

### Make a random backup ID

```sh
echo "db-$(openssl rand -hex 6)"
```

For an existing app, [send it with `env set`](magic-containers.md#a-setting-that-is-not-a-secret), and write it into `bunny.jsonc` too. [Keep it](#write-down-the-backup-id) like each backup ID.

## A new app for the same database

A new app cannot find the old backups itself.

1. **Find the backup ID of the old database.** It is in the status, in your notes, or in the old log. If you have none of them, look below `/magic-postgres` in the storage zone: the names of the folders are the backup IDs.
2. Stop the old instance, and make sure that it cannot start again. **The image cannot check this.**
3. Fill in the template for the new app. Use the same storage zone and the same `BACKUP_PASSPHRASE`. In `env` of `db`, add the old ID:

   ```jsonc
   "BACKUP_NAME": "OLD_BACKUP_ID",
   ```

4. [Deploy](magic-containers.md#deploy) the new app. With an empty volume, the image refuses with `MP420`. The message `MP416` in the log has the approval.
5. Follow [A lost volume](restore.md#a-lost-volume-restore_approval), and [set the approval](magic-containers.md#change-something-later).

Keep `BACKUP_NAME` for the life of the new app.

### Without the old backup ID

**The new app creates a new and empty database.** It writes its backups to its own place. The old backups do not change.

The log shows `MP321` with the backup IDs that it found, or `MP322` if it could not look. The old test image shows no warning.

Did you expect your data? Then the new volume has the wrong database, and the image does not restore to it. If the new database has no data that you need, delete the new app and its volume. Start again at step 1.

## A copy

A copy reads one place, and writes to a different one.

| Setting | Value |
|---|---|
| `RESTORE_FROM` | The backup ID of the original. The restore only reads there. |
| `BACKUP_NAME` | In a new app: leave it out. The copy then uses the ID of its own app. |

The copy has the same S3 key, and this key can also write to the original. A copy needs an approval. See [A copy](restore.md#a-copy-restore_from).

## What is tested

"Local" is the real image with an S3 stand-in and an invented app ID. "Magic Containers" is the old test image `e8159a0`, in the region DE, on 25 December 2026. **No newer image ran there yet.**

| Case | Local | Magic Containers |
|---|---|---|
| Only the app ID: the place has this ID | Passed | Passed |
| Same place after a restart, a changed setting, and an undeploy with a new deploy | A new container on the same volume passed | Passed |
| `BACKUP_NAME` | Passed | Passed in the controlled drills |
| No name and no app ID: `MP101` | Passed | Not tested |
| New app, old volume, old backup ID: same place | Passed | Not tested |
| New app, empty volume, old backup ID: refused, S3 unchanged | Passed | Refused with `MP401` of the old image, see `MC-NATIVE-EMPTY-GUARD` in [Release gates](release-gates.md) |
| The restore after this refusal, with an approval | Passed | **Not tested** |
| New app, empty volume, no name: new empty database, with `MP321` | Passed | Not tested |
| Copy with a `BACKUP_NAME`, or only with the ID of its own app | Passed | Not tested |
| Two copies with the same `BACKUP_NAME` | Not tested | Not tested |
| Two databases in one app | Not tested | Not tested |
