# Deploy on Magic Containers

The folder [`templates`](../templates) has three files for the `bunny` CLI.

The first two templates passed the steps of this guide on Magic Containers. **Nobody deployed `external.template.jsonc` yet.** See [What is not proven](#what-is-not-proven). Use no customer data.

| Template | Use it for | Public endpoint |
|---|---|---|
| `sidecar/app.template.jsonc` | Your app and Postgres in one pod | None |
| `standalone/app.template.jsonc` | Postgres alone. Only the console can connect. | None |
| `standalone/external.template.jsonc` | Postgres alone, for clients on a list | Port 5432, and port 80 for the certificate |

All of them have one region, one instance, and a volume at `/var/lib/postgresql`. **Do not change these.** Each other instance gets its own empty volume.

## Before you start

You need:

- **A verified image.** It has one base OS, and only the last stable major version of PostgreSQL. A release has the tag `<postgres version>-v<number>`, for example `19.0-v1`, see [Image versioning](maintainers/versioning.md). There is no release yet, only candidates, for example `19.0-v1.rc1`. Use the digest from the summary of "Verify", see [Publish images](maintainers/publishing.md).
- **Pull access,** see the next section.
- **An empty storage zone** with S3, only for this database, see [Storage zone](#storage-zone).
- **Bunny CLI 0.25.1:** `npm install -g @bunny.net/cli@0.25.1`. The `apps` commands are a preview, and a different version can behave differently. Published versions before 0.24.0 can miss `apps console`. The tests on Magic Containers used an older build, with the name `apps exec` for this command. With 0.25.1, only the dry run of the templates passed.
- **Approval for the cost** of the app, the volume, and the storage.

### Pull access

The token stays in your bunny.net account, and never in a file.

1. On GitHub, give a user the role "Read" on the package.
2. With this user, make a classic token with only `read:packages` and `read:org`. If the organization has single sign-on, authorize the token.
3. Add the registry. The CLI asks for the token. Do not use `--password`, because the shell keeps it in its history.

   ```sh
   bunny apps registries add --name ghcr-magic-postgres --server ghcr.io --username YOUR_USER
   bunny apps registries list
   ```

4. Write the ID from the list into `REPLACE_GHCR_REGISTRY_ID`. For the sidecar, do the same for the registry of your app.

Never make the package public to correct a failed pull.

### Storage zone

The first command creates the zone, and it costs money. `--force` skips the questions of the CLI. The second command shows the key on your screen.

```sh
bunny storage zones create my-db-backups --region DE --tier hdd --s3 --force
bunny storage zones credentials my-db-backups --connection s3 --show-secret
```

Choose your own name. `bunny storage regions` lists the regions. The key can read and delete all files in the zone.

## Deploy

1. Make a folder outside Git, and copy the two files of one template:

   ```sh
   mkdir -m 700 ~/my-db
   cp templates/standalone/app.template.jsonc ~/my-db/bunny.jsonc
   install -m 600 templates/standalone/env.template ~/my-db/.env
   ```

   | Template | Settings | Secrets |
   |---|---|---|
   | Sidecar | `sidecar/app.template.jsonc` | `sidecar/env.template` |
   | Standalone | `standalone/app.template.jsonc` | `standalone/env.template` |
   | Standalone, open | `standalone/external.template.jsonc` | `standalone/env.template` |

2. Replace each `REPLACE_…`, see [The values](#the-values). For the size, also remove the quotes.
3. Keep a copy of the secrets in your password manager. **Without `BACKUP_PASSPHRASE`, nobody can read the backups.**
4. Check the files. Both commands create nothing:

   ```sh
   sh templates/check.sh ~/my-db
   cd ~/my-db && bunny apps deploy --dry-run
   ```

   The dry run needs a login, but it does not contact bunny.net. It shows the names of the secrets, and not their values. "An unexpected error" usually means that the size is not a number.

5. **This step creates the app, and it costs money:**

   ```sh
   bunny apps deploy --container db
   ```

   The CLI warns that `registry` is deprecated. This is normal. The CLI says that it moves the value to `.bunny/app.json` itself.

   Always use `--container db`. If a file has two containers, the CLI otherwise ignores your registry IDs. It then selects a registry by its host name.

6. Wait for `MP201` in the [log](https://bunny.net/docs/magic-containers/logs), and for `MP308` after the first backup. In the dashboard, open your app, then **Logging**, **Logs**, **Application**. Then look at the status:

   ```sh
   bunny apps console --container db -- magic-postgres status
   ```

7. **Write down the lines `Storage zone` and `Backup ID`,** and keep them with your passphrase. You need both if you lose the app. See [The backup ID](backup-identity.md#write-down-the-backup-id).
8. Delete `.env`. An update of the image does not need it. Keep `bunny.jsonc` and the folder `.bunny`, which has the ID of the app.

**Do not skip `check.sh`.** If a secret is not in `.env`, the CLI does not stop. It sends the name, for example `SECRET_POSTGRES_PASSWORD`, as the password.

### The values

| Value | Where you find it |
|---|---|
| `REPLACE_APP_NAME` | Your choice |
| `REPLACE_REGION` | An ID from `bunny apps regions list`, for example `DE` |
| `REPLACE_TAG`, `REPLACE_DIGEST` | The [verified image](#before-you-start). The digest is the part after `sha256:`. |
| `REPLACE_GHCR_REGISTRY_ID` | [Pull access](#pull-access) |
| `REPLACE_S3_ENDPOINT` | `Endpoint` of the [storage zone](#storage-zone) |
| `REPLACE_STORAGE_ZONE` | `Access Key ID`. This is the name of the zone. |
| `REPLACE_S3_SECRET_KEY` | `Secret Access Key` |
| `REPLACE_SIZE_GB` | A number from 1 to 100, without quotes |
| `REPLACE_POSTGRES_PASSWORD`, `REPLACE_BACKUP_PASSPHRASE`, `REPLACE_APP_PASSWORD` | Make each one with `openssl rand -hex 24` |
| `REPLACE_APP_IMAGE`, `REPLACE_APP_TAG`, `REPLACE_APP_DIGEST` | Your app. `docker buildx imagetools inspect IMAGE:TAG` shows the digest. |
| `REPLACE_APP_REGISTRY_ID` | The registry of your app in `bunny apps registries list`. For a public image, use the ID of `DockerHub Public` or `GitHub Public`. |

## Connect your app (sidecar)

The app gets `DATABASE_URL`, and no other secret. It connects to `localhost` with the user `app`, which is not the administrator. This user does not exist yet, so your app must try again until you create it:

```sh
bunny apps console --container db
psql -U postgres
```

```sql
create role app login;
\password app
create database app owner app;
```

Enter the password from `SECRET_DATABASE_URL`. `\password` keeps it out of the log. Your app must also not write `DATABASE_URL` to its log.

If your app stops because it cannot connect, the platform starts it again. In a test, this took up to one minute, also after each change of a setting. An app that tries again itself is faster.

Your app has no public endpoint. To add one, use the port of your app, and **never 5432**:

```sh
bunny apps endpoints add --container app --type cdn --no-ssl --public-port 443 --container-port 8080
```

`--no-ssl` is for an app with plain HTTP. Without it, the CLI expects TLS in your app.

## Open the database (standalone)

Use `external.template.jsonc`. Read [Connect from outside](outside.md) first.

**The image gets its certificate from Let's Encrypt, and accepts the terms of Let's Encrypt for you.** You set nothing for this. The endpoint has port 80 only for the checks. Keep public port 5432: with a different one, [set your own certificate](outside.md#what-the-certificate-needs). The automatic flow and the renewal have [no live proof yet](outside.md#certificate).

1. Set `ALLOWED_IPS` to the IPv4 addresses of your clients. `check.sh` refuses `/0`.
2. Deploy the new app. Then find the address:

   ```sh
   bunny apps endpoints list
   ```

3. Wait for the message in the log. `HOST` must be a name in the certificate:

   | Certificate | Message | `HOST` |
   |---|---|---|
   | Automatic | `MP608`. Before it, only `sslmode=require` works. | The public address |
   | Automatic, with `TLS_DOMAIN` | `MP608`, after the change of the setting | Your domain |
   | Your own | `MP605`, at the start | A domain or an address in your certificate |

   After a restart, the certificate is already on the volume. Then `MP608` does not come, and `MP605` has the steps.
4. Connect with a full check of the certificate. `system` needs `psql` 16 or later. If your own certificate is from your own authority, use the path of its certificate instead of `system`. With a different public port, add `port=PORT`.

   ```sh
   psql "host=HOST user=postgres dbname=postgres sslmode=verify-full sslrootcert=system"
   ```

5. Prove that the door is closed for all others. Both must fail:
   - the same command from an address that is not on the list;
   - `sslmode=disable` from an address on the list.

**If step 5 fails, remove the endpoint immediately** with `bunny apps endpoints remove ENDPOINT_ID`. If an address on the list cannot connect, the platform possibly hides it. Do not make the list wider.

`sslmode=require` encrypts, but does not check the server. For daily work, create [a user for your app](extensions.md#a-user-for-your-app).

**For a domain name,** create an A record with the address. Then set `TLS_DOMAIN`, [as below](#a-setting-that-is-not-a-secret), and do the steps 3 to 5 again.

**For your own certificate,** add `"TLS_CERTIFICATE": "SECRET_TLS_CERTIFICATE"` and `"TLS_KEY": "SECRET_TLS_KEY"` to `env` before the deploy. Write both values into `.env`, between double quotes. For a domain in it, create an A record with the address. You can then remove port 80. Renew this certificate yourself: change both values with a file, [as below](#a-secret). If it expires, the access closes with `MP606`.

## Change something later

**A deploy of an existing app changes only the image.** It ignores each other change in `bunny.jsonc`, for example in `env` or `volumes`, and still reports success.

Each change below starts a new container, and the database is not available during this time. In tests on the platform, this was 3 to 5 seconds without backups, and 34 to 36 seconds with backups and an app in the same pod. The database was small. Do not run `bunny apps restart` too: it can interrupt a restore.

### The image

These steps passed on Magic Containers, from the private test image `e8159a0` to a newer one and back. One test had no backups. The other one had backups and an app in the same pod.

1. Look at the status. With backups, it must show `Protected`:

   ```sh
   bunny apps console --container db -- magic-postgres status
   ```

2. **Write down the complete old name of the image,** with its tag and digest. You need it for the way back.
3. In `bunny.jsonc`, change only `image` of the container `db`. You do not need `.env`.
4. Check the file, and deploy:

   ```sh
   bunny apps deploy --dry-run
   bunny apps deploy --container db
   ```

5. Wait for a new `MP201` in the log. The volume and all backups stay. Your app must connect again.
6. With backups, prove that they continue. Start a backup, wait for `MP308`, and look at the status again:

   ```sh
   bunny apps console --container db -- magic-postgres backup now
   bunny apps console --container db -- magic-postgres status
   ```

**During the change,** the platform starts the new pod before the old one stops. The new containers cannot start until the old pod gives the volume back. The platform tries again by itself. Messages such as `Failed to create container config` are normal in this time.

**The way back:** write the old name of the image into `bunny.jsonc`, and repeat steps 3 to 6. It keeps all data, also the rows from the newer image. Two limits:

- **After a restore, there is no way back to `e8159a0`.** After a restore with `RESTORE_APPROVAL`, this old image refuses the volume with `MP409`. The data stays on the volume, and the newer image still opens it. Only local tests showed this.
- Do not run `ALTER EXTENSION … UPDATE` before you are sure. An older image cannot undo it.

### The volume

A deploy does not add a volume to an existing app, and does not move one to a different folder. Tests on Magic Containers showed this, also with a new image. The CLI has no command for it. Use the dashboard: open your app, then **Volumes**.

| Problem | Log | Correction |
|---|---|---|
| The volume is in a folder below `/var/lib/postgresql` | `MP207`, and the database does not start | **...**, **Manage mounts**: set the path to `/var/lib/postgresql` |
| The volume is in a folder outside `/var/lib/postgresql` | `MP206`, and the database starts **without the volume** | The same |
| The app has no volume | `MP206`, and the database starts | **Add Volume**, with the path `/var/lib/postgresql` |

**With `MP206`, the change deletes the database,** because its data is only in the container. Copy the data with `pg_dump` first.

The [documentation of bunny.net](https://bunny.net/docs/magic-containers/persistent-volumes#manage-volumes) describes these steps. We did not test them with this image. Correct `bunny.jsonc` too, for a new app.

### A setting that is not a secret

```sh
bunny apps env set BACKUP_DAYS 30 --container db
bunny apps env remove BACKUP_DAYS --container db
```

The approval of a restore is not a secret. Copy its value from `MP416`:

```sh
bunny apps env set RESTORE_APPROVAL APP/NAME/ID --container db
```

Write a permanent change into `bunny.jsonc` too. A new app gets its settings from there. Never write `RESTORE_APPROVAL` into this file.

### A secret

Use a file, because the shell keeps each command in its history.

1. Make an empty file that only you can read:

   ```sh
   install -m 600 /dev/null changed.env
   ```

2. Open it in an editor. Write only the changed settings, with their real names, for example `POSTGRES_PASSWORD=…`. Do not use the `.env` of the template: its names start with `SECRET_`.
3. Look at the names of the changes, and then send them:

   ```sh
   bunny apps env push changed.env --container db --dry-run
   bunny apps env push changed.env --container db
   ```

4. Delete the file. Keep the new secret in your password manager.

**Never change `BACKUP_PASSPHRASE` or `BACKUP_NAME` of an existing database.**

### The password of the user `app`

`POSTGRES_PASSWORD` is only for the administrator. Change the password of `app` in the database, and then in your app:

1. Make a new password with `openssl rand -hex 24`, and keep it in your password manager.
2. Set it in the database:

   ```sh
   bunny apps console --container db
   psql -U postgres
   ```

   ```sql
   \password app
   ```

   From now on, your app cannot make a new connection with the old password. Open connections stay.

3. Make the file `changed.env` [as above](#a-secret). Write only `DATABASE_URL=…`, with the new password.
4. Send it to the container of your app, and not to `db`:

   ```sh
   bunny apps env push changed.env --container app --dry-run
   bunny apps env push changed.env --container app
   ```

5. Delete the file. The pod starts again, also with the database.

### Dangerous commands

These commands are dangerous here:

| Command | Problem |
|---|---|
| `bunny apps pull` | Writes all secrets into `bunny.jsonc`, and removes the digest |
| `bunny apps env list` | Shows all secrets |
| `bunny apps env set` with a secret | The secret stays in the history of the shell |
| `bunny apps env push --replace` | Removes all settings that are not in the file |
| `--allow-split-volumes` | Gives you more than one database, each with different data |

Each person with access to the app in bunny.net can read its settings, and so its secrets.

## Backups

The templates have `BACKUPS=on`, so the database does not start without S3. To start without backups, set `BACKUPS` to `off` before the first deploy, and remove the three `S3_…` lines and `BACKUP_PASSPHRASE`. You then lose all data with the volume.

- **You do not choose a name for the backups.** The image uses the ID of the app. Only [special cases](backup-identity.md#when-you-need-backup_name) need `BACKUP_NAME`, for example a new app for the same database.
- **A volume is on one computer.** If its disk fails, the platform gives you an empty volume. The image then finds the backup, and refuses to start with `MP420`. It does not create an empty database.
- **Do not delete the volume.** If it is lost, the image restores it after your approval. See [A lost volume](restore.md#a-lost-volume-restore_approval). On Magic Containers, the largest restore had 490 MB of data.
- **The image deletes old backups** after `BACKUP_DAYS`, 14 by default. See [Old backups](backups.md#old-backups).

More: [Backups](backups.md).

## Parts that are off

| Part | Today | Gate |
|---|---|---|
| Automatic restore | Each restore needs an approval. | The proof of a single instance. See [Restore](restore.md#limits). |
| Proof of a single instance | A lock finds a second container only on the same volume. Run only one app for each backup ID. | S3 has no safe lock. |

## What is not proven

These parts passed on Magic Containers with the candidate image `f9a7b1613b1c`: the steps for the first two templates, changed settings with `env set` and `env push`, the private pull, a restart on the same volume, the login from a second container, backups, [a restore](restore.md#how-long-it-takes), [access from outside over IPv4](outside.md#open-the-database), and [an update and the way back](#the-image). See the [test evidence](maintainers/release-gates.md#evidence-ledger).

Postgres also stopped cleanly under load: in 3.3 and 5.4 seconds, with 50 updates each second. The platform gives 30 seconds.

Each point below still needs a test there with your approval:

- The template with a public endpoint, and the command that adds an endpoint for your app.
- The automatic certificate from the production directory of Let's Encrypt, its renewal, and a domain name.
- The steps in the dashboard to [move or add a volume](#the-volume).
- A deploy, `apps console`, and `apps env push` with the Bunny CLI 0.25.1. The tests used [an older build](#before-you-start).
- The steps to add a registry. The tests used one that existed.
- The image restores more than 490 MB after an approval.
- The image itself deletes old backups on Bunny Storage. See [What is tested](backups.md#what-is-tested). Above 100 GB of backups, it deletes nothing.
- The lock of the volume stops a second container. The test had two starts in one container. During an update, the platform itself did not start the second container.
- An update during a load, a backup, or an outage of S3. It passed only local tests.
- Postgres stops cleanly in 30 seconds during a large load. The file has no field for this time.
- A chain of several certificates arrives unchanged.

The old test image `e8159a0` is older than this guide. It cannot restore, and refuses an empty volume with `MP401`. It never deletes backups, and its status has no backup ID.

**Before you write data, make sure that the app has a volume:** `bunny apps volumes list`. Without a volume, a new container loses all data. The log then shows the warning `MP206`, but the database starts. The old test image never shows this warning on Magic Containers.

**The templates have no health check.** Postgres listens only on `localhost`, so a check from the platform can fail. A check can also stop a database that repairs itself or waits for S3.
