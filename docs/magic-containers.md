# Deploy on Magic Containers

Magic Postgres is currently an unofficial bunny.net project. It is tested and ready to use: see the [README](../README.md).

**For your first deploy, use the [quick start](../README.md#quick-start).** It gives you a database alone. This guide has the steps for your app and the database together, the backups, the templates, and later changes.

## Before you start

You need:

- **Bunny CLI 0.25.1:** `npm install -g @bunny.net/cli@0.25.1`. The `apps` commands are a preview, and a different version can behave differently. The steps for [your app and the database](#your-app-and-the-database-sidecar) passed on Magic Containers with this version.
- **A terminal with `openssl`.** Use the same one for all steps.
- **For backups, an empty storage zone** with S3, only for this database: see [Storage zone](#storage-zone).

The app, the volume, and the storage cost money.

### The tags of the image

The templates use `bunnyway/magic-postgres:19.0-v4` from Docker Hub. You can pull the image without a login once Docker Hub lists this tag.

- **Fixed release tag.** A tag such as `19.0-v4` always selects the same release. Use it for deployments.
- **Moving tag.** The tag `19` selects the latest release for PostgreSQL 19. `check.sh` rejects it because it changes.
- **Release candidate.** Tags that end in `.rc` and a number identify test images. Use them only for tests.

### Storage zone

Choose your own name, and use it in both commands. [Use the zone only for this database](backup-identity.md#write-down-the-backup-id). **It costs money:**

```sh
bunny storage zones create my-db-backups --region DE --tier hdd --s3 --force
bunny storage zones credentials my-db-backups --connection s3 --show-secret
```

The second command shows the key on your screen. You need its output for the values below.

`bunny storage regions` lists the regions. The key can read and delete all files in the zone.

## Your app and the database (sidecar)

You get one app with two containers: your app and Postgres. Your app connects to `localhost`, and Postgres has no public endpoint. You need no copy of this repository.

You need the [storage zone](#storage-zone), and the image of your app with its digest: `docker buildx imagetools inspect IMAGE:TAG` shows it.

### Write two files

This makes a folder outside Git, and writes the file `.env` with new passwords. If the folder exists already, it changes nothing. Then use a different name. For the file `.bunny/app.json`, see the [quick start](../README.md#configure-the-database):

```sh
mkdir -m 700 ~/my-db && cd ~/my-db && mkdir .bunny && echo '{}' > .bunny/app.json &&
install -m 600 /dev/null .env && cat > .env <<END
SECRET_POSTGRES_PASSWORD=$(openssl rand -hex 24)
SECRET_BACKUP_PASSPHRASE=$(openssl rand -hex 24)
SECRET_S3_SECRET_KEY=REPLACE_S3_SECRET_KEY
SECRET_DATABASE_URL=postgres://app:$(openssl rand -hex 24)@localhost:5432/app
END
```

Save this as `bunny.jsonc` in the same folder:

```jsonc
{
  "version": "2026-05-11",
  "app": {
    "name": "REPLACE_APP_NAME",
    "regions": ["REPLACE_REGION"],
    "scaling": { "min": 1, "max": 1 },
    "containers": {
      "db": {
        "image": "bunnyway/magic-postgres:19.0-v4",
        "registry": "REPLACE_DOCKERHUB_REGISTRY_ID",
        "env": {
          "POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD",
          "BACKUPS": "on",
          "BACKUP_PASSPHRASE": "SECRET_BACKUP_PASSPHRASE",
          "S3_ENDPOINT": "REPLACE_S3_ENDPOINT",
          "S3_BUCKET": "REPLACE_STORAGE_ZONE",
          "S3_SECRET_KEY": "SECRET_S3_SECRET_KEY"
        },
        "volumes": [
          { "name": "postgres-data", "mount": "/var/lib/postgresql", "size": "REPLACE_SIZE_GB" }
        ]
      },
      "app": {
        "image": "REPLACE_APP_IMAGE:REPLACE_APP_TAG@sha256:REPLACE_APP_DIGEST",
        "registry": "REPLACE_APP_REGISTRY_ID",
        "env": { "DATABASE_URL": "SECRET_DATABASE_URL" }
      }
    }
  }
}
```

Then replace each `REPLACE_…` in both files, see [The values](#the-values).

Copy the content of `.env` into your password manager. **Without `SECRET_BACKUP_PASSPHRASE`, nobody can read the backups.** If `.env` does not have it at the first deploy, the backups are [not encrypted](backups.md#encryption).

### The values

| Value | Where you find it |
|---|---|
| `REPLACE_S3_SECRET_KEY`, in `.env` | `Secret Access Key` from the storage zone |
| `REPLACE_S3_ENDPOINT` | `Endpoint` from the storage zone |
| `REPLACE_STORAGE_ZONE` | `Access Key ID` from the storage zone. This is the name of the zone. |
| `REPLACE_APP_NAME` | Your choice |
| `REPLACE_REGION` | The region of the zone, for example `DE`. `bunny apps regions list` shows all. |
| `REPLACE_DOCKERHUB_REGISTRY_ID` | The ID of `DockerHub Public` in `bunny apps registries list` |
| `REPLACE_SIZE_GB` | The size of the volume: a number from 1 to 100. Also remove the quotes. You can make it larger later, but not smaller. |
| `REPLACE_APP_IMAGE`, `REPLACE_APP_TAG`, `REPLACE_APP_DIGEST` | The image of your app. Write the name with its owner, for example `OWNER/NAME`. For the digest, write only the part after `sha256:`. |
| `REPLACE_APP_REGISTRY_ID` | The registry of your app in `bunny apps registries list`. For a public image, use the ID of `DockerHub Public` or `GitHub Public`. For a private image, [add the registry](https://bunny.net/docs/magic-containers/image-registries#private-registries) first. |

These are only in the [templates](#deploy-with-a-template):

| Value | Where you find it |
|---|---|
| `REPLACE_POSTGRES_PASSWORD`, `REPLACE_BACKUP_PASSPHRASE`, `REPLACE_APP_PASSWORD` | Make each one with `openssl rand -hex 24` |
| `REPLACE_ALLOWED_IPS` | The IPv4 addresses of your clients, separated by commas |

### Check the files, and deploy

These commands create nothing:

```sh
grep REPLACE_ bunny.jsonc .env
for n in $(grep -oE '"SECRET_[A-Z0-9_]+' bunny.jsonc | tr -d '"'); do grep -qE "^$n=[A-Za-z0-9:/@._+=-]+$" .env || echo "WRONG: $n"; done
bunny apps deploy --dry-run
```

- The first command must show nothing. Each line is a value that you must still replace.
- The second command must also show nothing. It looks in `.env` for each secret of `bunny.jsonc`. **After a `WRONG` line, do not deploy:** the CLI then sends the name of the secret as its value. Correct the name, and write the value without spaces and quotes.
- The third command must end with `Dry run complete`.

Then deploy. **This step costs money:**

```sh
bunny apps deploy --container db
```

The first deploy creates both containers. The CLI warns that `registry` is deprecated. This is normal.

The name of the backups is the [ID of the app](backup-identity.md). Only a new app for an old database, or a second database in one app, needs [`BACKUP_NAME`](backup-identity.md#when-you-need-backup_name).

### Check that it works

Wait for about 30 seconds, and then run these commands in the folder of `bunny.jsonc`. If one fails, for example with `Container db not found`, the database is not ready. Try again:

```sh
bunny apps console --container db -- magic-postgres status
bunny apps console --container db -- bash -c "psql -U postgres -P pager=off -c 'select version()'"
```

The query must show PostgreSQL 19. The status must show these three lines:

| Line | Good |
|---|---|
| `Database` | `running` |
| `Protection` | `Protected` |
| `Last backup` | A name and a time |

The first backup starts automatically. Until it is complete, the status shows `AT RISK`. Run `status` again until all three lines are good. If `AT RISK` or `not known` stays for more than some minutes, it is [not good](backups.md#is-my-data-safe-now).

**Write down the lines `Storage zone` and `Backup ID`:** see [The backup ID](backup-identity.md#write-down-the-backup-id).

Then delete `.env`. Keep `bunny.jsonc` and the folder `.bunny`, which has the ID of the app. **Before you deploy a new app from this file, write `.env` again.** Without it, the CLI sends the name of each secret as its value, and everybody can know this password.

### Connect your app (sidecar)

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

Enter the password of `app`. It is in your password manager, in `SECRET_DATABASE_URL` between `app:` and `@`. `\password` keeps it out of the log. Your app must also not write `DATABASE_URL` to its log. Do not give your app the user `postgres`: it controls the container, and can read the storage key.

If your app stops because it cannot connect, the platform starts it again. In tests, this took up to two minutes, also after a change of a setting. An app that tries again itself is faster.

### A public endpoint for your app

Your app has no public endpoint. To add one, use the port of your app, and **never 5432**:

```sh
bunny apps endpoints add --container app --type cdn --no-ssl --public-port 443 --container-port 8080
```

`--no-ssl` is for an app with plain HTTP. Without it, the CLI expects TLS in your app.

Keep port 5432 private if only your app needs PostgreSQL. Magic Postgres then leaves port 80 free.

An app can have only one Anycast endpoint. If it needs public ports 5432 and 80, check [who can connect](firewall-allowed-ips.md#who-can-connect) first.
**Clients with `sslmode=verify-full` need a matching certificate.** [Prepare your clients](lets-encrypt-certificates.md#turn-off-automatic-certificates) before you change the setting.
Set `TLS_AUTO_CERTIFICATE=off` on the database container to leave port 80 to the web server.
External PostgreSQL connections still require TLS.

## Deploy with a template

The folder [`templates`](../templates) has three files for the `bunny` CLI.

The first two templates passed on Magic Containers with the image `19.0-v1`. **Nobody deployed `external.template.jsonc` yet.** See [Test results](test-results.md#not-tested).

| Template | Use it for | Public endpoint |
|---|---|---|
| `sidecar/app.template.jsonc` | Your app and Postgres, as two containers of one app | None |
| `standalone/app.template.jsonc` | Postgres alone. Only the console can connect. | None |
| `standalone/external.template.jsonc` | Postgres alone, for clients on a list | Port 5432, and port 80 for the certificate |

All of them have one region, one instance, and a volume at `/var/lib/postgresql`. **Do not change these.** Each other instance gets its own empty volume.

These steps need a copy of this repository, **in the same revision as this guide.** The newest templates can name an image that does not exist yet.

```sh
git clone https://github.com/BunnyWay/magic-postgres && git -C magic-postgres checkout REVISION
```

`REVISION` is in the address of this page on GitHub, between `/blob/` and `/docs/`. The links on [Docker Hub](https://hub.docker.com/r/bunnyway/magic-postgres) open the guide of the newest release.

1. In the copy of this repository, make a folder outside Git, and copy the two files of one template:

   ```sh
   mkdir -m 700 ~/my-db ~/my-db/.bunny && echo '{}' > ~/my-db/.bunny/app.json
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

   The warning about `registry` is normal. The CLI says that it moves the value to `.bunny/app.json` itself.

   Always use `--container db`. If a file has two containers, the CLI otherwise ignores your registry IDs. It then selects a registry by its host name.

6. Wait for `MP201` in the [log](log-codes.md#read-the-log), and for `MP308` after the first backup. Then check the status:

   ```sh
   bunny apps console --container db -- magic-postgres status
   ```

7. **Write down the lines `Storage zone` and `Backup ID`:** see [The backup ID](backup-identity.md#write-down-the-backup-id).
8. Delete `.env`, but keep the other files, as [above](#check-that-it-works). An update of the image does not need `.env`. **For a new app from this file, write it again,** and repeat step 4.

**Do not skip `check.sh`.** It finds each value that is still missing, also a [secret without a value](#check-the-files-and-deploy).

## Open the database (standalone)

Use `external.template.jsonc`. Read [Connect from outside](firewall-allowed-ips.md) first.

Keep both public ports on the same endpoint for [automatic certificate issuance](lets-encrypt-certificates.md#endpoint-and-volume).

**Without `ALLOWED_IPS`, everybody with the password can connect.** See [Who can connect](firewall-allowed-ips.md#who-can-connect).

1. In `bunny.jsonc`, set `ALLOWED_IPS` to the IPv4 addresses or ranges of your clients, see [Restrict the access](firewall-allowed-ips.md#restrict-the-access). `check.sh` needs a list, and refuses `/0`.
2. Deploy the new app. Then find the address:

   ```sh
   bunny apps endpoints list
   ```

3. Wait for the message in the log. `HOST` must be a name in the certificate:

   | Certificate | Message | `HOST` |
   |---|---|---|
   | Automatic | `MP608`. Before it, only `sslmode=require` works. This mode encrypts, but does not check the server. | The public address |
   | Automatic, with `TLS_DOMAIN` | `MP608`, after the change of the setting | Your domain |
   | Your own | `MP605`, at the start | A domain or an address in your certificate |

   After a restart, the certificate is already on the volume. Then `MP608` does not come, and `MP605` has the steps.
4. Connect with a full check of the certificate. `system` needs `psql` 16 or later. If your own certificate is from your own authority, use the path of its certificate instead of `system`. With a different public port, add `port=PORT`.

   ```sh
   psql "host=HOST user=postgres dbname=postgres sslmode=verify-full sslrootcert=system"
   ```

5. Check that PostgreSQL rejects both connections:
   - the same command from an address that is not on the list;
   - `sslmode=disable` from an address on the list.

**If step 5 fails, remove the endpoint immediately** with `bunny apps endpoints remove ENDPOINT_ID`. If an address on the list cannot connect, the platform possibly hides its source address. Do not make the list wider.

For daily work, create [a user for your app](extensions.md#a-user-for-your-app).

**For a domain name,** create an A record with the address. Then set `TLS_DOMAIN`, [as below](#a-setting-that-is-not-a-secret), and do the steps 3 to 5 again.

**For your own certificate,** add `"TLS_CERTIFICATE": "SECRET_TLS_CERTIFICATE"` and `"TLS_KEY": "SECRET_TLS_KEY"` to `env` before the deploy. Write both values into `.env`, between double quotes. For a domain in it, create an A record with the address. You can then remove port 80. Renew this certificate yourself: change both values with a file, [as below](#a-secret). If it expires, the access closes with `MP606`.

### Check a standalone database

To check PostgreSQL from inside the container, run this command in the linked app folder.

```sh
bunny apps console -- psql -U postgres -P pager=off -c 'select version()'
```

The result includes PostgreSQL 19. If the container is still starting, try again.

## Change something later

**A deploy of an existing app changes only the image.** It ignores each other change in `bunny.jsonc`, for example in `env` or `volumes`, and still reports success.

Each change below starts a new container, and the database is not available during this time. **Without backups, nobody measured the downtime for clients.** See [the results](test-results.md#tested-on-magic-containers) of an update. Do not run `bunny apps restart` too: it can interrupt a restore.

For about 30 seconds, the old and the new instance exist. `apps console` then ends with `Pass --pod: there's more than one to choose from`, or asks which one. Wait, and try again.

### When settings take effect

Check the [environment variables](../README.md#settings) for the image before you change them.

| When | What the image does |
|---|---|
| At each start | Applies `POSTGRES_CONFIG`. If the app is not a replica, it sets the administrator password from `POSTGRES_PASSWORD`. If you omit the password, the current password stays. |
| At each start of a primary with `REPLICA_PASSWORD` | Sets the [WAL limit](postgres-settings.md#when-a-row-applies). With [external access](firewall-allowed-ips.md#who-can-connect), it sets the replication password. This password gives read access to all data. |
| When it starts with `REPLICA_OF` and an empty volume | Copies the primary and runs as a [read-only replica](read-only-replica.md). `REPLICA_PASSWORD` must be the same as on the primary. `POSTGRES_USER` must name its administrator. |
| At each start of a replica | Connects to the address in `REPLICA_OF`. `POSTGRES_PASSWORD` and `POSTGRES_DB` have no effect. Give clients a user without administrator rights, because an administrator can end the standby mode with `pg_promote()` and then write. With backups on, a restore setting, or a volume with a different database, the image refuses to start. |
| At the first start after you remove `REPLICA_PASSWORD` | Removes the replication role and physical slot of the image. Resets the saved WAL limit. |
| When it creates a database on an empty volume | Uses `POSTGRES_USER`, `POSTGRES_DB`, and [`SORT_ORDER`](sort-order.md#a-new-database). Create a [separate user for your app](extensions.md#a-user-for-your-app). |
| When it restores to an empty volume | Checks `AUTO_RESTORE`, `RESTORE_FROM`, and `RESTORE_TO`. You must [approve the restore](restore.md#a-lost-volume-restore_approval). With backups off, `RESTORE_FROM` or `RESTORE_TO` prevents startup. |
| At each start with `TLS_AUTO_CERTIFICATE=off` | Uses your certificate or a self-signed one for TLS. Skips automatic requests and renewals. |
| When it requests an [automatic certificate](lets-encrypt-certificates.md) | Uses the Anycast IPv4 address unless you set `TLS_DOMAIN`. Both options need an Anycast endpoint with public ports 5432 and 80. |

For PostgreSQL options such as `work_mem`, see [PostgreSQL settings](postgres-settings.md).

### The image

**Read the [changelog](../CHANGELOG.md) of the new release first.** It says what to do before the update. The update from `19.0-v1` to the test image `19.0-v2.rc1` and the rollback [passed](test-results.md#tested-on-magic-containers) on Magic Containers.

1. Check the status. With backups, it must show `Protected`:

   ```sh
   bunny apps console --container db -- magic-postgres status
   ```

2. **Write down the complete old name of the image,** with its tag. You need it for a rollback.
3. In `bunny.jsonc`, change only `image` of the container `db`. You do not need `.env`.

   **Is the new image in a different registry,** for example Docker Hub and not GHCR? Then also write the ID of the new registry into `.bunny/app.json`, at `containers.db.registry`. For an existing app, the CLI ignores `registry` in `bunny.jsonc`. The deploy then reports success, but the new instance never starts.
4. Check the file, and deploy:

   ```sh
   bunny apps deploy --dry-run
   bunny apps deploy --container db
   ```

5. Wait for a new `MP201` in the log. The volume and all backups stay. Your app must connect again.
6. With backups, prove that they continue. Start a backup, wait for `MP308`, and check the status again:

   ```sh
   bunny apps console --container db -- magic-postgres backup now
   bunny apps console --container db -- magic-postgres status
   ```

**During the update,** the platform starts the new instance before the old one stops. The new containers cannot start until the platform detaches the volume from the old instance. The platform tries again by itself. Messages such as `Failed to create container config` are normal in this time.

**Rollback:** these steps are for a primary, and for a database without a replica.

- **First check the volume.** Each step below starts a new container. **With `MP206` in the log of the last start, stop:** the database is only in the container, and a new container deletes it.
  First read [the rules for a copy](#copy-a-database-without-a-volume-mp206). Continue only if `bunny apps volumes list` shows a volume at `/var/lib/postgresql`.
- **After this check, [turn replication off](../CHANGELOG.md#before-you-go-back-to-190-v3) on a primary with `REPLICA_PASSWORD` or `REPLICA_PASSWORD_FILE`.** Do this before you change the image to `19.0-v3`.
  Without this, WAL can fill the volume: your own value of `-1` for `max_slot_wal_keep_size` removes the WAL limit on `19.0-v3`. This applies to a value in the command of the container, or from a later `ALTER SYSTEM`. Do not set `max_slot_wal_keep_size` yourself.
- **Never change the image of a replica app to `19.0-v3`.** It refuses the volume of a replica with `MP204`, and does not change it. Move the readers to the primary, and then [delete the replica app](read-only-replica.md#delete-a-replica-app).

Then write the old name of the image into `bunny.jsonc`, and repeat steps 3 to 6, also with the old registry. It keeps all data, also the rows from the newer image. Two limits:

- **After a restore, an older image can refuse the volume with `MP409`.** In a local test, an earlier build did this after a restore with `RESTORE_APPROVAL`. Nobody can then connect. The data stays on the volume, and the newer image still opens it.
- Do not [update an extension](extensions.md#updates) before you are sure. An older image cannot undo it.

### The volume

**Before you write data, make sure that the app has a volume:** `bunny apps volumes list`. Without a volume, a new container loses all data. The log then shows the warning `MP206`, but the database starts.

A deploy does not add a volume to an existing app, and does not move one to a different folder. Tests on Magic Containers showed this, also with a new image. The CLI has no command for it. Use the dashboard: open your app, then **Volumes**.

| Problem | Log | Correction |
|---|---|---|
| The volume is in a folder below `/var/lib/postgresql` | `MP207`, and the database does not start | **...**, **Manage mounts**: set the path to `/var/lib/postgresql` |
| The only volume is in a folder outside `/var/lib/postgresql`. It is empty, or it has a database. | `MP207` with the folder, and the database does not start. | **For the database:** set its path to `/var/lib/postgresql`. **For a different purpose:** keep it, and use **Add Volume** with the path `/var/lib/postgresql` |
| The same, but the volume has other files, or its size is not clear | `MP206` with the folder, and the database starts **without a volume** | The same |
| The same, but the container already has a database | `MP206` with the folder, and the database starts **without a volume** | The same |
| The size of the volume at `/var/lib/postgresql` is not clear | `MP223`, and the database starts | Make sure that the app has a volume at `/var/lib/postgresql` |
| The app has no volume | `MP206`, and the database starts | **Add Volume**, with the path `/var/lib/postgresql` |

**With `MP206`, the change deletes the database,** because its data is only in the container. First read [the rules for a copy](#copy-a-database-without-a-volume-mp206).

**Before you change the path of a volume,** find each setting or configuration file that names a path in it, for example `POSTGRES_PASSWORD_FILE`. Correct that path too. If not, the database does not start.

**An empty volume for a different purpose also stops a new database,** if no volume is at `/var/lib/postgresql`. This is also true if a setting or a configuration file names a path in it. The image does not read them to find the purpose of a volume. Add a volume at `/var/lib/postgresql`.

With a volume at `/var/lib/postgresql`, a second volume in a different folder gives no message.

The [documentation of bunny.net](https://bunny.net/docs/magic-containers/persistent-volumes#manage-volumes) describes these steps. **Nobody tested them with this image.** The refusal of a new volume outside `/var/lib/postgresql` is tested on Magic Containers. See [Test results](test-results.md#tested-on-magic-containers). Correct `bunny.jsonc` too, for a new app.

### Copy a database without a volume (MP206)

**With `MP206`, the database is only in the container.** Each new container deletes it, for example after a change of a setting, the image, or the volume. So change nothing in the app before a complete copy is outside the container. **This guide has no tested steps for this copy.**

- **First stop all that writes,** and wait until the running writers are finished: the containers of your app, other clients, and the scheduled jobs of `pg_cron`. The image cannot do this for you, and you can lose a write after the copy.
- **Copy all databases and users.** `pg_dumpall` does this, but `pg_dump` copies one database, and no users.
- **If backups are already on,** a complete [backup](backups.md#make-a-backup-now) is such a copy too. The empty volume then needs [an approval](restore.md#a-lost-volume-restore_approval). Do not turn on backups for this: a new setting starts a new container.
- **Check the copy before the change.** It has the scheduled jobs, and a database that imports it [starts them too](restore.md#the-jobs-of-a-copy-stay-off).

### A setting that is not a secret

```sh
bunny apps env set BACKUP_DAYS 30 --container db
bunny apps env remove BACKUP_DAYS --container db
```

The approval of a restore is not a secret. Copy its value from `MP416`. For a copy, also [select its app](restore.md#set-or-remove-the-approval):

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
3. Check the names of the changed settings, and then send them:

   ```sh
   bunny apps env push changed.env --container db --dry-run
   bunny apps env push changed.env --container db
   ```

4. Delete the file. Keep the new secret in your password manager.

**Never change `BACKUP_PASSPHRASE` or `BACKUP_NAME` of an existing database,** except with [these steps](backups.md#encrypt-the-backups-of-an-existing-database).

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

[Backups](backups.md) shows if your data is safe now. **Do not delete the volume.** If it is lost, see [A lost volume](restore.md#a-lost-volume-restore_approval). **Above 100 GB of backups, the image deletes no old ones:** see [Old backups](backups.md#when-old-backups-stay-mp318).

### Turn on backups

These steps are for a database that runs without backups, for example the one from the [quick start](../README.md#quick-start). Its data stays.

1. Create a [storage zone](#storage-zone). **It costs money.**
2. In the folder of `bunny.jsonc`, make a file with the settings and a new passphrase:

```sh
install -m 600 /dev/null changed.env && cat > changed.env <<END
BACKUPS=on
S3_ENDPOINT=REPLACE_S3_ENDPOINT
S3_BUCKET=REPLACE_STORAGE_ZONE
S3_SECRET_KEY=REPLACE_S3_SECRET_KEY
BACKUP_PASSPHRASE=$(openssl rand -hex 24)
END
```

3. Replace the three `REPLACE_…`, see [The values](#the-values). Copy `BACKUP_PASSPHRASE` into your password manager. **Without it, nobody can read the backups.**
4. Send the settings. The container starts again:

   ```sh
   bunny apps env push changed.env --container db
   ```

5. Delete the file. Then [check that it works](#check-that-it-works), and write down the two lines from there.

### Start without backups

The templates have `BACKUPS=on`, so the database does not start without S3. To start without backups, set `BACKUPS` to `off` before the first deploy, and remove the three `S3_…` lines and `BACKUP_PASSPHRASE`. You then lose all data with the volume.

## Parts that are off

- **Automatic restore:** each restore needs an approval. See [Restore](restore.md#what-an-approval-permits).
- **More than one instance:** run one instance, and one app for each backup ID. See [What the image cannot prove](restore.md#what-the-image-cannot-prove).
- **Health checks:** the templates have none. Postgres listens only on `localhost`, so a check from the platform can fail. A check can also stop a database during crash recovery, or while it waits for S3.

[Test results](test-results.md) show what passed on Magic Containers, and what has no proof there yet.
