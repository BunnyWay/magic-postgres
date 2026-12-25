# The identity of the backups

`BACKUP_NAME` selects the place of the backups in the storage zone: `/magic-postgres/BACKUP_NAME/repo`. Without it, the image uses the ID of the app, `BUNNYNET_MC_APPID`.

**Set `BACKUP_NAME` today.** No test proves that Magic Containers gives the app ID to the image. The templates keep the setting until [the canary](#before-the-templates-drop-the-name) passes.

| Identity | What it does | What it does not do |
|---|---|---|
| Name of the app | People read it. | It never selects a backup. |
| Backup ID: `BACKUP_NAME`, or the app ID | Selects the place in S3. | It does not prove who owns the backup. |
| PostgreSQL system ID | Shows that a volume and a backup belong together. | It cannot select a place. A clone can have the same one. |

## A new database

1. Use one storage zone for each database.
2. Do not invent a name. Make one:

   ```sh
   echo "db-$(openssl rand -hex 6)"
   ```

3. Write it into `BACKUP_NAME` in `bunny.jsonc`, and keep it with your passphrase.
4. Check the files. The checks connect to nobody:

   ```sh
   sh templates/check.sh ~/my-db
   sh templates/check-backup-name.sh ~/my-db
   ```

5. After the deploy, the log shows `The place in S3 is /magic-postgres/…/repo`. Compare it with your name.

## An existing database

**Do not change, add, or remove `BACKUP_NAME`.** The image does not move files in S3. With a different name, it starts a second set of backups, and the first set gets no new changes.

- Your database has a `BACKUP_NAME`: keep it. Each correct name still works, for example `shop`.
- Your database has none: its backup ID is the app ID. Find it in the log, and keep it with your passphrase.

## A new app for the same database

The new app has a new app ID, so it cannot find the old backups itself. You must name the source.

1. Stop the old instance, and make sure that it cannot start again. **The image cannot check this.**
2. Set `BACKUP_NAME` to the backup ID of the old database. If it had no `BACKUP_NAME`, use the **old** app ID.
3. Use the same storage zone and the same `BACKUP_PASSPHRASE`.
4. With the old volume, the database starts. With an empty volume, the image refuses with `MP420`, until you [approve the restore](restore.md#a-lost-volume-restore_approval).

**Never leave `BACKUP_NAME` out here.** With an empty volume, the image then creates a new empty database. The log shows only the normal `MP202`, and no warning.

## A clone

A clone reads one place, and writes to a different one. Set both:

| Setting | Value |
|---|---|
| `RESTORE_FROM` | The backup ID of the original. The restore only reads there. |
| `BACKUP_NAME` | A new ID for this clone. Make one for each clone. |

`check-backup-name.sh` refuses `RESTORE_FROM` without `BACKUP_NAME`. It shows a note if both are the same. It cannot see the names of other apps.

The clone has the same S3 key, and this key can also write to the original. A clone needs an approval. See [A copy](restore.md#a-copy-restore_from).

## What is tested

"Local" is the real image with an S3 stand-in and an invented app ID, on 2026-12-25. The rehearsal is not in the repository.

| Case | Local | Magic Containers |
|---|---|---|
| Explicit `BACKUP_NAME` | Passed | Passed in the controlled drills |
| No name and no app ID: `MP101` | Passed | Not tested |
| Only the app ID: the place has this ID | Passed | **Not tested** |
| New container, same volume and app ID: same place | Passed | **Not tested** |
| New app, old volume, old backup ID: same place | Passed | Not tested |
| New app, empty volume, old backup ID: refused, S3 unchanged | Passed | Passed with `MP401` of an older image, see `MC-EMPTY-GUARD` in [Release gates](release-gates.md) |
| New app, empty volume, no name: new empty database | Confirmed | Not tested |
| Clone without an approval: `MP420`, S3 unchanged | Passed | Not tested |
| Two clones with the same `BACKUP_NAME` | Not tested | Not tested |
| Two databases in one app | Not tested | Not tested |

## Before the templates drop the name

This canary needs approval, because it costs money. Use a new app, an empty test zone, and no customer data.

| Step | Pass |
|---|---|
| 1. Deploy the standalone template without the `BACKUP_NAME` line. | `MP201`, and not `MP101` |
| 2. Compare the place in the log with the app ID from `bunny apps list --output json`. | They are equal. |
| 3. Wait for the first backup. | `MP308` |
| 4. Restart the app. Then stop and start it. | Same place, and no second folder below `/magic-postgres` |
| 5. Rename the app, if the platform permits it. Deploy a different digest. | Same place |
| 6. Let the platform replace the pod, with the same volume. | Same place |
| 7. Do steps 1 to 3 with the sidecar template. | Same results |
| 8. Create a second app, and compare the app IDs. | They are different. |
| 9. Delete the apps, the volumes, and the zone. | A list shows that they are gone. |

Do not read the variable with `apps exec`. That shows the environment of a new process, and not the one of the image.

If all steps pass:

1. Remove `BACKUP_NAME` from the templates, and keep it here as the setting for special cases.
2. Do not change existing apps.
3. Decide first how a new app with an empty volume warns about a missing source. Today it does not.

If one step fails, the templates keep `BACKUP_NAME`.
