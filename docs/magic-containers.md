# Deploy on Magic Containers

Magic Postgres is not an official bunny.net project at the moment, so nobody commits to support, maintenance, or a response time. It is tested, and you can use it. For a problem or a question, open an [issue](https://github.com/BunnyWay/magic-postgres/issues).

**For your first deploy, use the [quick start](../README.md#quick-start).** It needs no copy of this repository. This guide has the templates, a public endpoint, and later changes.

The folder [`templates`](../templates) has three files for the `bunny` CLI.

The first two templates passed the steps of this guide on Magic Containers. **Nobody deployed `external.template.jsonc` yet.** See [What is not proven](#what-is-not-proven).

| Template | Use it for | Public endpoint |
|---|---|---|
| `sidecar/app.template.jsonc` | Your app and Postgres, as two containers of one app | None |
| `standalone/app.template.jsonc` | Postgres alone. Only the console can connect. | None |
| `standalone/external.template.jsonc` | Postgres alone, for clients on a list | Port 5432, and port 80 for the certificate |

All of them have one region, one instance, and a volume at `/var/lib/postgresql`. **Do not change these.** Each other instance gets its own empty volume.

## Before you start

You need:

- **A copy of this repository,** for the templates and `check.sh`: `git clone https://github.com/BunnyWay/magic-postgres`.
- **Bunny CLI 0.25.1:** `npm install -g @bunny.net/cli@0.25.1`. The `apps` commands are a preview, and a different version can behave differently. The steps for the first two templates passed on Magic Containers with this version.
- **An empty storage zone** with S3, only for this database, see [Storage zone](#storage-zone).

The app, the volume, and the storage cost money.

### The tags of the image

The templates use `bunnyway/magic-postgres:19.0-v1` from Docker Hub. It is public, and needs no login.

| Tag | Meaning |
|---|---|
| `19.0-v1` | PostgreSQL 19.0, and the first version of the image. This tag never moves. The next version has a new number. |
| `19.0-v2.rc1` | A build only for tests. Do not use it for your data. |
| `19` | The newest version with PostgreSQL 19. This tag moves, so `check.sh` refuses it. |

### Storage zone

[Step 1 of the quick start](../README.md#1-create-a-storage-zone-for-the-backups) creates the zone, and shows its key. `bunny storage regions` lists the regions. The key can read and delete all files in the zone.

## Deploy

These steps use the templates.

1. In the copy of this repository, make a folder outside Git, and copy the two files of one template:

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

**Do not skip `check.sh`.** It finds each value that is still missing. If a secret is not in `.env`, the CLI does not stop. It sends the name, for example `SECRET_POSTGRES_PASSWORD`, as the password.

### The values

The [table of the quick start](../README.md#2-write-two-files) has the other values. These are only in the templates:

| Value | Where you find it |
|---|---|
| `REPLACE_POSTGRES_PASSWORD`, `REPLACE_BACKUP_PASSPHRASE`, `REPLACE_APP_PASSWORD` | Make each one with `openssl rand -hex 24` |
| `REPLACE_ALLOWED_IPS` | The IPv4 addresses of your clients, separated by commas |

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

If your app stops because it cannot connect, the platform starts it again. In tests, this took up to two minutes, also after a change of a setting. An app that tries again itself is faster.

Your app has no public endpoint. To add one, use the port of your app, and **never 5432**:

```sh
bunny apps endpoints add --container app --type cdn --no-ssl --public-port 443 --container-port 8080
```

`--no-ssl` is for an app with plain HTTP. Without it, the CLI expects TLS in your app.

## Open the database (standalone)

Use `external.template.jsonc`. Read [Connect from outside](outside.md) first.

**The image gets its certificate from Let's Encrypt, and accepts the terms of Let's Encrypt for you.** You set nothing for this. The endpoint has port 80 only for the checks. Keep public port 5432: with a different one, [set your own certificate](outside.md#what-the-certificate-needs). A renewal with Let's Encrypt, and a domain with its production directory, have [no live proof yet](outside.md#certificate).

**Without `ALLOWED_IPS`, everybody with the password can connect.** A weak password is then the only protection. This template restricts the access to your clients. The default has [no test on Magic Containers yet](outside.md#what-the-tests-showed).

1. Set `ALLOWED_IPS` to the IPv4 addresses or ranges of your clients, see [Restrict the access](outside.md#restrict-the-access). `check.sh` needs a list, and refuses `/0`.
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

Each change below starts a new container, and the database is not available during this time. In one test with backups, a second container of the same app was without the database for 34 seconds. Without backups, the log had 4 to 5 seconds between the clean stop (`MP215`) and the next `MP201`. **This is not the downtime for clients, which nobody measured.** It can be longer. The database was small. Do not run `bunny apps restart` too: it can interrupt a restore.

For about 30 seconds, the old and the new instance exist. `apps console` then ends with `Pass --pod: there's more than one to choose from`, or asks which one. Wait, and try again.

### The image

These steps passed on Magic Containers, from an earlier build to `19.0-v1` and back. One test had no backups. The other one had backups, and a second container that used the database.

1. Look at the status. With backups, it must show `Protected`:

   ```sh
   bunny apps console --container db -- magic-postgres status
   ```

2. **Write down the complete old name of the image,** with its tag. You need it for the way back.
3. In `bunny.jsonc`, change only `image` of the container `db`. You do not need `.env`.

   **Is the new image in a different registry,** for example Docker Hub and not GHCR? Then also write the ID of the new registry into `.bunny/app.json`, at `containers.db.registry`. For an existing app, the CLI ignores `registry` in `bunny.jsonc`. The deploy then reports success, but the new instance never starts.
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

**During the change,** the platform starts the new instance before the old one stops. The new containers cannot start until the old instance gives the volume back. The platform tries again by itself. Messages such as `Failed to create container config` are normal in this time.

**The way back:** write the old name of the image into `bunny.jsonc`, and repeat steps 3 to 6, also with the old registry. It keeps all data, also the rows from the newer image. Two limits:

- **After a restore, an older image can refuse the volume with `MP409`.** In a local test, an earlier build did this after a restore with `RESTORE_APPROVAL`. Nobody can then connect. The data stays on the volume, and the newer image still opens it.
- Do not run `ALTER EXTENSION … UPDATE` before you are sure. An older image cannot undo it.

### The volume

A deploy does not add a volume to an existing app, and does not move one to a different folder. Tests on Magic Containers showed this, also with a new image. The CLI has no command for it. Use the dashboard: open your app, then **Volumes**.

| Problem | Log | Correction |
|---|---|---|
| The volume is in a folder below `/var/lib/postgresql` | `MP207`, and the database does not start | **...**, **Manage mounts**: set the path to `/var/lib/postgresql` |
| The only volume is in a folder outside `/var/lib/postgresql`. It is empty, or it has a database. | `MP207` with the folder, and the database does not start | **For the database:** set its path to `/var/lib/postgresql`. **For a different purpose:** keep it, and use **Add Volume** with the path `/var/lib/postgresql` |
| The same, but the volume has other files, or its size is not clear | `MP206` with the folder, and the database starts **without a volume** | The same |
| The same, but the container already has a database | `MP206` with the folder, and the database starts **without a volume** | The same |
| The size of the volume at `/var/lib/postgresql` is not clear | `MP223`, and the database starts | Make sure that the app has a volume at `/var/lib/postgresql` |
| The app has no volume | `MP206`, and the database starts | **Add Volume**, with the path `/var/lib/postgresql` |

**With `MP206`, the change deletes the database,** because its data is only in the container. Copy the data with `pg_dump` first.

**Before you change the path of a volume,** look for a setting or a configuration file that names a path in it, for example `POSTGRES_PASSWORD_FILE`. Correct that path too. If not, the database does not start.

**An empty volume for a different purpose also stops a new database,** if no volume is at `/var/lib/postgresql`. This is also true if a setting or a configuration file names a path in it. The image does not read them to find the purpose of a volume. Add a volume at `/var/lib/postgresql`.

With a volume at `/var/lib/postgresql`, a second volume in a different folder gives no message.

The refusal for a folder outside `/var/lib/postgresql` has a local test with recorded data of the platform. It has no test on Magic Containers yet.

The [documentation of bunny.net](https://bunny.net/docs/magic-containers/persistent-volumes#manage-volumes) describes these steps. Nobody tested them with this image. Correct `bunny.jsonc` too, for a new app.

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

5. Delete the file. The complete app starts again, also with the database.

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
- **Do not delete the volume.** If it is lost, the image restores it after your approval. See [A lost volume](restore.md#a-lost-volume-restore_approval). On Magic Containers, restores with up to 2 GB of data passed.
- **The image deletes old backups** after `BACKUP_DAYS`, 14 by default. Above 100 GB of backups, it deletes nothing, so watch the size of the storage zone. See [Old backups](backups.md#old-backups).

More: [Backups](backups.md).

## Parts that are off

| Part | Today | Reason |
|---|---|---|
| Automatic restore | Each restore needs an approval. | Nothing proves that only one instance runs. See [Restore](restore.md#limits). |
| Proof of a single instance | A lock finds a second container only on the same volume. Run only one app for each backup ID. | S3 has no safe lock. |

## What is not proven

These parts passed on Magic Containers: the pull of the image from Docker Hub, the steps for the first two templates, changed settings with `env set` and `env push`, a restart on the same volume, the login from a second container, backups, [a restore](restore.md#how-long-it-takes), [access from outside over IPv4](outside.md#who-can-connect), the [first automatic certificate](outside.md#certificate) for the address, the [deletion of old backups](backups.md#what-is-tested), and [an update and the way back](#the-image). See [What works](what-works.md).

Postgres also stopped cleanly during writes, in 2.3 seconds. An earlier build needed 3.3 and 5.4 seconds, with 50 updates each second. The platform gives 30 seconds.

Each point below has no proof there yet:

- The template with a public endpoint, and the command that adds an endpoint for your app.
- A renewal with Let's Encrypt, and a domain with its production directory.
- The steps in the dashboard to [move or add a volume](#the-volume).
- The image restores a database of more than 2 GB after an approval.
- The image deletes old backups after 14 real days. In the test, their age was invented.
- The lock of the volume stops a second container. The test had two starts in one container. During an update, the platform itself did not start the second container.
- An update during a load, or during a backup.
- Postgres stops cleanly in 30 seconds during a large load. The file has no field for this time.
- A chain of several certificates directly in `TLS_CERTIFICATE`. The chain from files passed.

**Before you write data, make sure that the app has a volume:** `bunny apps volumes list`. Without a volume, a new container loses all data. The log then shows the warning `MP206`, but the database starts.

**The templates have no health check.** Postgres listens only on `localhost`, so a check from the platform can fail. A check can also stop a database that repairs itself or waits for S3.
