# The backup ID

**You do not choose a name for the backups.** The image uses the ID of your app. This is the backup ID.

The backups are in your storage zone, at `/magic-postgres/BACKUP_ID/repo`. The ID stays the same after a restart, a changed setting, and an undeploy with a new deploy. A new app has a new ID.

| Identity | What it does | What it does not do |
|---|---|---|
| Name of the app | People read it. | It never selects a backup. |
| Backup ID: the ID of the app, or `BACKUP_NAME` | Selects the backup location in S3. | It does not prove who owns the backup. |
| PostgreSQL system ID | Shows that a volume and a backup belong together. | It cannot select a backup location. A copy can have the same one. |

## Write down the backup ID

Do this after the first deploy. You need the ID if you lose the app.

The [status](backups.md#is-my-data-safe-now) has the lines `Storage zone` and `Backup ID`. Keep both with your passphrase.

Use one storage zone for each database.

## When you need BACKUP_NAME

`BACKUP_NAME` replaces the ID of the app. Only these cases need it:

| Case | Value |
|---|---|
| [A new app for the same database](#a-new-app-for-the-same-database) | The backup ID of the old app |
| A second database in one app, also [a copy](#a-copy) | A [random ID](#make-a-random-backup-id), because both have the same app ID |
| `MP306`, `MP307`, or `MP413` asks for a new ID | A [random ID](#make-a-random-backup-id) |
| `MP324` or `MP325`, and you want a real passphrase | Do only [these steps](backups.md#encrypt-the-backups-of-an-existing-database). **Never send `BACKUP_NAME` alone:** the new backups are then not encrypted. |
| There is no app ID, for example outside of Magic Containers (`MP101`) | A [random ID](#make-a-random-backup-id) |

Set it in `env` of `bunny.jsonc`, before the first deploy of the app. A copy of this repository has a check for it, which connects to nobody:

```sh
sh templates/check-backup-name.sh ~/my-db
```

It cannot see which IDs other apps use.

**Never change, add, or remove `BACKUP_NAME` for an existing database**, except after one of these messages. The image does not move files in S3. With a different ID, it starts a second set of backups. The first set gets no new backups or WAL segments. If your database already has a `BACKUP_NAME`, keep it.

### Make a random backup ID

```sh
echo "db-$(openssl rand -hex 6)"
```

For an existing app, but not after `MP324` or `MP325`, [send it with `env set`](magic-containers.md#a-setting-that-is-not-a-secret), and write it into `bunny.jsonc` too. [Keep it](#write-down-the-backup-id) like each backup ID.

## A new app for the same database

A new app cannot find the old backups itself.

1. **Find the backup ID of the old database.** It is in the status, in your notes, or in the old log. If you have none of them, open `/magic-postgres` in the storage zone: the names of the folders are the backup IDs.
2. **Make sure that the old instance does not run.** The image cannot check this. Do not delete the backups, or the old volume if you have it.
   - The old app exists: stop it, with step 3 of [A lost volume](restore.md#a-lost-volume-restore_approval).
   - You deleted the old app: there is nothing to stop. Make sure that `bunny apps list` does not show it.
3. **Make the files of the new app.** Do only the steps 1 to 3 of [Deploy with a template](magic-containers.md#deploy-with-a-template): copy the template, replace the values, and save the secrets.
   - **Use a new folder,** and write its name in each command instead of `my-db`. The folder of the old app has the ID of the old app, so a deploy there changes the old app.
   - **The storage zone, its endpoint, and its key come from the old database.** Do not create a zone. With the name of the old zone, the second command of [Storage zone](magic-containers.md#storage-zone) shows them.
   - **Use the old `BACKUP_PASSPHRASE`, and do not make a new one.** The table "The values" tells you to make one, but this is only for a new database.
4. **Only then, add the old ID** to `env` of `db` in the new `bunny.jsonc`:

   ```jsonc
   "BACKUP_NAME": "OLD_BACKUP_ID",
   ```

   **Do not copy the template again after this step.** The copy removes `BACKUP_NAME`.
5. **Check the files.** Do step 4 of the deploy guide: `check.sh` and the dry run. Then go back to the copy of this repository, and check the ID:

   ```sh
   sh templates/check-backup-name.sh ~/my-db
   ```

   **If the note `There is no BACKUP_NAME` appears, stop.** Do step 4 again.
6. **Deploy.** In the new folder, do only step 5 of the deploy guide: the deploy command. `MP201` does not come yet: with an empty volume, the image refuses with `MP420`. Wait for `MP416`, which has the approval.

   If the log shows `MP201` and `MP321` instead, the app did not get the old ID. See [Without the old backup ID](#without-the-old-backup-id).
7. Give the new app its data:
   - **You have the old volume:** attach it to the new app at `/var/lib/postgresql`, instead of the empty one. Start the container. It needs no restore, and no approval. Only a local test shows this.
   - **The old volume is lost:** use the approval from `MP416` for the new app. Continue with step 5 of [A lost volume](restore.md#a-lost-volume-restore_approval).
8. After `MP201`, do the steps 6 to 8 of the deploy guide: check the status, write down the two lines, and delete `.env`. With the old volume, `MP308` can come up to one day later, with the next backup. Do not wait for it.

**Do you write the files by hand,** as in [Write two files](magic-containers.md#write-two-files)? The same order applies. The command there makes a new `SECRET_BACKUP_PASSPHRASE`: replace it with the old one. Add `BACKUP_NAME` before the first deploy.

Keep `BACKUP_NAME` for the life of the new app.

### Without the old backup ID

**The new app creates a new and empty database.** It writes its backups to its own backup location. The old backups do not change.

The log shows `MP321` with the backup IDs that it found, or `MP322` if it could not check the storage zone.

Did you expect your data? Then the new volume has the wrong database, and the image does not restore to it. If the new database has no data that you need, delete the new app and its volume. Start again at step 1.

## A copy

A copy reads the backup location of the original, and writes to its own. In a new app, leave `BACKUP_NAME` out: the copy then uses the ID of this app. **The S3 key of the copy can also delete the backups of the original.** See [A copy](restore.md#a-copy-restore_from).

## What is tested

**Nobody tested two databases in one app, or two copies with the same `BACKUP_NAME`.** See [the cases](test-results.md#backup-id).
