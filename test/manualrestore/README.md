# Manual recovery drill

A person restores a small test database from S3 into a disposable container. The drill uses the pgBackRest and the Postgres of the image.

**State: passed on Magic Containers with Bunny Storage,** through the [host driver](host/README.md). Nobody did the steps below by hand there.

It does not turn on the restore of the image, and it does not use the test owner. The image has none of these files.

| File | Where it runs | What it does |
|---|---|---|
| `seed.sql` | Source | Writes 1000 rows for the backup |
| `after-backup.sql` | Source | Writes rows after the backup, and prints the manifest |
| `recover.sh` | Destination | Restores one time to a moment (`pitr`), or to the newest data (`latest`), and proves the result |

## Local test

```sh
go test -count=1 -v ./test/manualrestore/
```

It needs Docker, and 2 to 3 minutes. One minute is the S3 outage.

## Rules for a run

- **Only test data**, in a new storage zone that has nothing else.
- **Two apps without a public endpoint**, each with its own volume and one instance.
- **Stop the source before the restore.** This is a rule of the drill, and not proof of a safe takeover.
- **The destination gets only the read-only password of the zone.** It never gets the write password.
- Set a time limit and a person for the cleanup before you start.
- Put no secret in a command, a file of the repository, or a chat.

## 1. Source

1. Deploy `templates/standalone/app.template.jsonc` with a private digest and the test zone. Set `BACKUP_NAME` to `drill`. Keep the default user and database.
2. Wait for `MP308` in the log.
3. Copy the two SQL files into the container. They have no secret. For example, from this folder:

   ```sh
   for file in seed.sql after-backup.sql; do    # the CLI permits 1024 bytes in one command
     bunny apps console --container db -- rm -f "/tmp/$file.b64"
     for part in $(gzip -c "$file" | base64 -w 800); do
       bunny apps console --container db -- bash -c "printf %s $part >> /tmp/$file.b64"
     done
     bunny apps console --container db -- bash -c "base64 -d /tmp/$file.b64 | gzip -d > /tmp/$file"
   done
   ```

   Compare `sha256sum` on both sides.

4. Open the console with `bunny apps console --container db`, and run:

   ```sh
   psql -X -U postgres -f /tmp/seed.sql
   magic-postgres backup now
   magic-postgres status     # repeat until "Your request" says "done"
   psql -X -U postgres -f /tmp/after-backup.sql > /tmp/manifest; echo $?
   cat /tmp/manifest
   ```

   The exit code must be 0, and the last line must be `complete=yes`. Save the manifest outside the container.

5. **Stop the source.** Look for `MP215` in the log, and confirm that no instance runs. Keep its volume until the end.

Each SQL file works one time. After an error, start again with a new `BACKUP_NAME`.

## 2. Destination

1. Deploy the same digest with an empty volume. In `env`, keep only `POSTGRES_PASSWORD`, and set `BACKUPS` to `off`. **Remove all `S3_` settings, `BACKUP_NAME`, and `BACKUP_PASSPHRASE`.**
2. Wait for `MP201`. The image has its own empty database, and the drill does not change it.
3. Copy `recover.sh` and the manifest to `/tmp`, as in step 1.3.
4. Open the console. Enter the read-only password and the passphrase. The console does not show them:

   ```sh
   umask 077; mkdir /run/keys
   read -rs K; printf %s "$K" > /run/keys/s3
   read -rs K; printf %s "$K" > /run/keys/passphrase; unset K
   ```

5. Set the other values, and run both modes:

   ```sh
   export DRILL_S3_ENDPOINT=de-s3.storage.bunnycdn.com DRILL_S3_BUCKET=TEST_ZONE DRILL_BACKUP_NAME=drill
   export DRILL_S3_READ_KEY_FILE=/run/keys/s3 DRILL_PASSPHRASE_FILE=/run/keys/passphrase
   export DRILL_SOURCE_STOPPED=yes      # only if you did step 1.5
   bash /tmp/recover.sh pitr /tmp/manifest
   bash /tmp/recover.sh latest /tmp/manifest
   rm -r /run/keys
   ```

`DRILL_S3_READ_KEY` and `DRILL_PASSPHRASE` also work as secrets of the app. Then the database of the destination can read them too, so prefer the files.

| Setting | Default | Meaning |
|---|---|---|
| `DRILL_DIR` | `/var/lib/postgresql/drill` | The staging folders `pitr` and `latest` |
| `DRILL_LIMIT` | `1800` | Seconds for the copy, and for the replay |
| `DRILL_PATIENCE` | `60` | Seconds for new tries of one change file. One try can take a minute more. |

## 3. Result

**Only `result=pass` with exit code 0 is a success.** The folder then has its final name, and its database is stopped. After each other end, the folder keeps the name `MODE.partial`. Never use it.

`result=pass` proves all of this:

- S3 refused an upload with this key. The list of the backups is the same before and after.
- The backup is newer than the seed rows, and older than the other rows.
- Postgres read the change files after the backup. The rows and their sum are the expected ones.
- `pitr` stopped before the first change after the moment. `latest` read the last file in S3.
- The system ID is the one of the source, and there is a new timeline.
- Postgres used only a private socket, with the archive off. It stopped cleanly, and all checksums are good.

After a failure, the output has only a reason. The details are in `tool.log` and `postgres.log` in the `.partial` folder. **A new try needs a different `DRILL_DIR`.**

If the runner says that there is no proof of a read-only key, stop. Record the run as blocked. Do not use the write password.

The drill needs no change or removal of the source's key: the source is stopped, and the destination cannot upload.

## 4. Evidence

Save both outputs, the manifest, the image digest, the region, the times of the stop and the start, and the cleanup lists.

| Class | When | What it proves |
|---|---|---|
| `local-stand-in` | `SSL_CERT_FILE` is set | The files of the drill work. Nothing about Bunny. |
| `manual-remote-storage` | All other runs | A person restored test data from this storage. |

No class proves these parts, so do not report them as passed:

- Automatic failover, or the restore of the image.
- That only one instance can write. The operator states that the source is stopped. An unchanged list shows only that nothing arrived.
- The loss after a crash. The source uploads everything before its clean stop.
- The time for a large database.
- That S3 refuses a deletion with this key. The runner tests only an upload.

## 5. Cleanup

Do this also after a failure:

1. Save the evidence. Delete the destination app, and its volume.
2. Delete the source app, and its volume.
3. Delete the test zone. If the key could write, it also has the folder `magic-postgres-drill-probe`.
4. List the apps, the volumes, and the zones again. Compare names and IDs, and save the lists.
5. Delete the local `.env` files.

If the runner was killed with `SIGKILL`, `/run/drill-*` still has the key. Delete this folder, or the container.
