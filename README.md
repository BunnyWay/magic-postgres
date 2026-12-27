# Magic Postgres

> **Alpha. This is an experiment, and not for production.** Do not use it for data that you cannot lose. Everything can change, without a migration path.
>
> bunny.net does not support or maintain this project. [Issues](https://github.com/BunnyWay/magic-postgres/issues) are welcome, but nobody promises an answer.

One PostgreSQL 19 database for bunny.net Magic Containers, beside your app or alone. It works without settings, and then makes its own password. With your storage key, it makes backups to Bunny Storage.

You run it yourself. It is not a managed service and not a cluster, and it has no failover.

[What works](#what-works) · [Limits](#limits) · [Quick start](#quick-start) · [Try it locally](#try-it-locally) · [Guides](#guides) · [Settings](#settings)

## What works

Tested on Magic Containers with test data:

- **Restart.** Data stays after a restart, or a stop and start, on the same volume.
- **Sidecar.** A second container in the same app connects with a password.
- **Backups** go to Bunny Storage, encrypted with your passphrase. Writes continue while the container cannot reach the storage.
- **Restore** of a lost volume, a moment, or a copy. The image refuses an empty volume if a backup exists. It restores only after a [one-time approval](docs/restore.md#a-lost-volume-restore_approval). The largest one had 2 GB of data.
- **Update** from an earlier build and back, without load. With backups, the database was away for 34 seconds.
- **Access from outside over IPv4,** with TLS, your own certificate, a password, and a [list of addresses](docs/outside.md). A chain of certificates passed only from files, and not in `TLS_CERTIFICATE`.
- **Alerts.** 21 of the 23 events arrived at a [webhook](docs/webhook.md). `backups_kept` and `deletion_wrong` passed only local tests.

Tested only in part:

- **Automatic certificate.** The image gets and renews a certificate from [Let's Encrypt](docs/outside.md#certificate), and accepts its terms for you. This needs one Anycast endpoint with the public ports 5432 and 80. The first certificate for the public address passed. A domain passed only with the test directory of Let's Encrypt, and a renewal only with a test authority.
- **Restore of 80 GB.** A test script did it, and not the image.
- **Deletion of old backups** after `BACKUP_DAYS`, 14 by default. On Bunny Storage, the image deleted all old backups of a test. Their age was invented, and no test ran for 14 days. The deletion after a restore passed only local tests. Above 100 GB of backups, the deletion never starts. If it stops or does not start, the storage and its cost grow.

**How it is tested:** automated tests of the code and of the real image, crash and restore tests, and runs on Magic Containers with Bunny Storage. These tests do not make it ready for production. [What works](docs/what-works.md) has the proof and the limits of each part.

## Limits

- **A lost volume can lose data.** Changes go to storage every 30 seconds, or sooner on a busy database. Six crash tests lost up to [28 seconds of writes](docs/restore.md#what-you-can-lose). This is no upper limit. During a storage outage, the changes wait on the volume. See [Backups](docs/backups.md#s3-does-not-answer).
- **Without the S3 settings, there are no backups.** Make copies with `pg_dump`.
- **Without a volume at `/var/lib/postgresql`, a new container loses all data.** The image starts, and only warns with `MP206`. On Magic Containers, a volume in a different folder can also stop a new database with `MP207`.
- **One instance for each volume and each backup ID.** The image finds a second one only on the same volume. Nothing stops a different one that writes to the same backups.
- **One base OS, and only the last stable major version of PostgreSQL.** The image refuses a volume from a different major version.
- **The container must start as root.** Postgres itself does not run as root.

## Quick start

This is the sidecar: your app and Postgres run in one pod, and your app connects to `localhost`. Postgres has no public endpoint. Your app also has only one instance.

For a database without an app, use the [standalone templates](docs/magic-containers.md#deploy). Clients then need [access from outside](docs/outside.md).

The target is five minutes, after you have the items below. In three tests in Frankfurt, the first query worked 19 to 25 seconds after step 1. The first backup was visible after 23 to 32 seconds. A script filled in the values, so add your own time for step 2.

You need:

- a bunny.net account with Magic Containers. The app, the volume, and the storage cost money;
- Bunny CLI 0.25.1, with a login: `npm install -g @bunny.net/cli@0.25.1`, and then `bunny login`. The steps of the quick start passed on Magic Containers with this version;
- a copy of this repository: `git clone https://github.com/BunnyWay/magic-postgres`;
- the image of your app, with its digest: `docker buildx imagetools inspect IMAGE:TAG` shows it;
- an [empty storage zone with S3](docs/magic-containers.md#storage-zone), only for this database.

1. In this repository, copy the template to a folder outside Git:

   ```sh
   mkdir -m 700 ~/my-db
   cp templates/sidecar/app.template.jsonc ~/my-db/bunny.jsonc
   install -m 600 templates/sidecar/env.template ~/my-db/.env
   ```

2. Replace each `REPLACE_…` in both files. [This table](docs/magic-containers.md#the-values) shows where you find each value. For the size, also remove the quotes.

   Make the password of the administrator, the password of the user `app`, and the passphrase in your password manager. Use only letters and numbers, 32 or more. **Without the passphrase, nobody can read the backups.**

3. Check the files. These commands create nothing:

   ```sh
   sh templates/check.sh ~/my-db
   cd ~/my-db
   bunny apps deploy --dry-run
   ```

   Correct each `WRONG` line before you continue. If a secret is missing, the CLI sends its name as the password.

4. Deploy. **This step costs money:**

   ```sh
   bunny apps deploy --container db
   ```

   The first deploy creates both containers. The CLI warns that `registry` is deprecated. This is normal.

You do not choose a name for the backups: the image uses the ID of the app. Only a new app for an old database, or a second database in one app, needs [`BACKUP_NAME`](docs/backup-identity.md#when-you-need-backup_name).

The [deployment guide](docs/magic-containers.md#deploy) explains each step, and the standalone templates.

## Check that it works

Wait for about 30 seconds, and then run these commands in `~/my-db`. If one fails, for example with `Container db not found`, the database is not ready. Try again:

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

The first backup starts automatically. Until it is complete, the status shows `AT RISK`. Run `status` again until all three lines are good. If `AT RISK` or `not known` stays for more than some minutes, it is [not good](docs/backups.md#is-my-data-safe-now).

**Write down the lines `Storage zone` and `Backup ID`,** and keep them with your passphrase. You need both if you lose the app.

Then delete `.env`. Keep `bunny.jsonc` and the folder `.bunny`. A later deploy changes only the image. For a setting, see [Change something later](docs/magic-containers.md#change-something-later).

## Connect your app

Your app gets `DATABASE_URL`, with the user `app`. Create this user. Until then, your app must try again.

```sh
bunny apps console --container db
psql -U postgres
```

```sql
create role app login;
\password app
create database app owner app;
```

Enter the password of `app` from your password manager. Do not give your app the user `postgres`: it controls the container, and can read the storage key.

## When something fails

**Do not delete the volume or the backups.** Read the log first: open your app in the dashboard, then **Logging**, **Logs**, **Application**. The lines of the image start with `[magic]`. The page [Logs](https://bunny.net/docs/magic-containers/logs) has the details.

| Problem | First action |
|---|---|
| The database does not start | Find the `MP` code in the log, and look it up in [Messages](docs/messages.md). |
| The log has no `[magic]` line | Look at the **System** tab. If the pull failed, check `image` and `registry` in `bunny.jsonc`. See [The values](docs/magic-containers.md#the-values). |
| The volume is empty or lost | Look for the old volume, and attach it. If it is lost, approve a restore. See [A lost volume](docs/restore.md#a-lost-volume-restore_approval). |
| The status shows `AT RISK` | Keep the container running. See [Is my data safe now?](docs/backups.md#is-my-data-safe-now) |
| Your app cannot connect | Make sure that the user `app` exists. See [Connect your app](docs/magic-containers.md#connect-your-app-sidecar). |
| You lost the password | Set a new one. See [The password](docs/messages.md#the-password). |
| You must replace the app | Find the old backup ID first. Without it, the new app creates an empty database. See [A new app](docs/backup-identity.md#a-new-app-for-the-same-database). |

## Try it locally

This needs only Docker, and makes no backups. **It is only for a look: `docker stop` deletes the container and its data.**

```sh
demo=$(docker run --rm -d --platform linux/amd64 -e POSTGRES_PASSWORD=local-only bunnyway/magic-postgres:19.0-v1)
docker exec "$demo" magic-postgres status
docker exec -it "$demo" psql -U postgres
docker stop "$demo"
```

The database needs some seconds to start. Use one terminal for all commands, because `$demo` has the ID of this container. Docker makes a new volume for it, and uses none of yours. The image is only for `linux/amd64`, so a computer with ARM must emulate it.

## Guides

- [What works](docs/what-works.md): what is tested, and what does not work?
- [Deploy on Magic Containers](docs/magic-containers.md): how do I deploy, connect, and change it?
- [Backups](docs/backups.md): is my data safe now?
- [Backup ID](docs/backup-identity.md): what do I do with a new app, or a copy?
- [Restore](docs/restore.md): how do I get a lost volume back?
- [Messages](docs/messages.md): what does this `MP` code mean?
- [Connect from outside](docs/outside.md): how do TLS and the allowed addresses work?
- [Webhook](docs/webhook.md): how do I get alerts?
- [Extensions](docs/extensions.md): what is there, for example pgvector and PostGIS?
- [Official Postgres image](docs/official-image.md): what is different?
- [Sort order of an old volume](docs/sort-order.md): why does the image refuse my volume?
- [Contributing](CONTRIBUTING.md): how do I build and test it?

## Sort order

New databases sort text by character code: `B a b z ä`. A new Linux distribution cannot change this order.

The order of a language can change, and indexes on text are then wrong. So the image refuses a language in `SORT_ORDER` with `MP209`. You can select one for a query. The same risk applies to an index on it:

```sql
select name from customers order by name collate "sv-x-icu";
```

## Settings

All settings are optional. Add `_FILE` to a name to read the value from a file.

- **At each start:** `POSTGRES_PASSWORD` and `POSTGRES_CONFIG` apply. Without `POSTGRES_PASSWORD`, the old password stays.
- **Only on an empty volume:** `POSTGRES_USER` and `POSTGRES_DB` create a user and a database.
- **Only for a restore to an empty volume:** `RESTORE_FROM`, `RESTORE_TO`, and `AUTO_RESTORE`. Each restore needs `RESTORE_APPROVAL`. Without backups, `RESTORE_FROM` and `RESTORE_TO` stop the start.
- **Only with an Anycast endpoint:** `TLS_DOMAIN`. The [automatic certificate](docs/outside.md#certificate) does not need it, but it needs the public ports 5432 and 80 on this endpoint.

<details>
<summary>All settings</summary>

<!-- settings: generated by `make generate` -->

| Setting | Default | Description |
|---|---|---|
| `POSTGRES_USER` | `postgres` | The user that your app connects with. |
| `POSTGRES_PASSWORD` | Generated | The password of the user. A generated password appears in the logs one time. |
| `POSTGRES_DB` | Same as the user | The name of the database. |
| `S3_ENDPOINT` | None | The S3 address of the storage region, for example `de-s3.storage.bunnycdn.com`. |
| `S3_BUCKET` | None | The name of the storage zone. This is also the access key. |
| `S3_SECRET_KEY` | None | The password of the storage zone. |
| `BACKUPS` | `auto` | `auto` turns backups on when the three S3 settings exist. `on` and `off` force it. |
| `BACKUP_DAYS` | `14` | How many days back you can restore. |
| `BACKUP_INTERVAL` | `30s` | The longest time before a change goes to S3, from `5s` to `1h`. |
| `BACKUP_NAME` | From the app | The backup ID: the place of this database in the storage zone. Set it only for a new app with an old database, or for a second database in one app. |
| `BACKUP_PASSPHRASE` | None | Encrypts the backups. If you lose it, nobody can read them. |
| `AUTO_RESTORE` | `on` | Never restores without `RESTORE_APPROVAL`. With `off`, a request must have both `RESTORE_FROM` and `RESTORE_TO`. |
| `RESTORE_FROM` | Own backup | The backup ID of the database to copy. |
| `RESTORE_TO` | Newest data | The moment to restore, for example `2025-01-31T10:00:00Z`. |
| `RESTORE_APPROVAL` | None | The approval of an operator for one restore to an empty volume, from the message `MP416`. It works one time. |
| `ALLOWED_IPS` | Nobody | IPv4 addresses or ranges that can connect from outside, separated by commas. `0.0.0.0/0` is everybody. |
| `TLS_DOMAIN` | None | A domain name for the automatic certificate, instead of the public address. Its A record must have this address. |
| `TLS_CERTIFICATE` | None | Your own TLS certificate, in PEM format. It replaces the automatic one. |
| `TLS_KEY` | None | The private key of your certificate, in PEM format. |
| `WEBHOOK_URL` | None | Receives the alerts. It must be a public address with `https://`. |
| `SORT_ORDER` | `builtin` | The default order of text: `builtin`, or a language such as `sv` or `de-AT`. Applies only to a new database. |
| `POSTGRES_CONFIG` | None | Extra lines for `postgresql.conf`. |

<!-- settings: end -->

</details>
