# Magic Postgres

One PostgreSQL 19 database for your app on bunny.net Magic Containers. It has a persistent volume, and backups to Bunny Storage.

You run it yourself. It is not a managed service, and it has no high availability.

> **Private test only. Do not use customer data.** The image makes backups, but it cannot do a production restore yet. If you lose the volume, no supported command gets the data back.

[Quick start](#quick-start) · [When something fails](#when-something-fails) · [Limits](#limits) · [Guides](#guides) · [Settings](#settings)

## What works today

Tested on Magic Containers, with test data:

- Data stays after a restart, or a stop and start, on the same volume.
- A second container in the same app connects with a password.
- Backups go to Bunny Storage. Writes continue while the container cannot reach the storage.
- Restores of up to 10 GB passed. **Our test helper did them, and not the image.**

Not ready:

- **Restore by the image.** With an empty volume and an existing backup, it refuses to start.
- **Access from outside.** It passed only local tests.
- **Deletion of old backups.** It passed only local tests. Above 100 GB of backups, it does not work, and the storage grows.
- **Update to a different image.** Nobody tested it on Magic Containers.

The [test evidence](docs/release-gates.md#evidence-ledger) has the exact scope of each result.

## Sidecar or standalone?

**Start with the sidecar.** Your app and Postgres run in one pod, and your app connects to `localhost`. Postgres has no public endpoint. Your app also has only one instance.

Use standalone only if the database must be apart from your app. Clients then need [access from outside](docs/outside.md), which is not proven on the platform.

## Quick start

The target is five minutes, after you have the items below. Nobody measured it yet.

> **Nobody ran these exact steps on Magic Containers yet.** Our live tests used generated files with the same image. Not verified: the filled template, the short `apps exec` commands, and the login of the user `app`.

You need:

- a bunny.net account with Magic Containers, and approval for the cost of the app, the volume, and the storage;
- Bunny CLI 0.22.0, with a login;
- a copy of this repository;
- the tag and digest of the private test image, from the run in the [test evidence](docs/release-gates.md#evidence-ledger);
- [pull access](docs/magic-containers.md#pull-access) to this image, and to the image of your app;
- an empty storage zone with S3, only for this database.

1. In this repository, copy the template to a folder outside Git:

   ```sh
   mkdir -m 700 ~/my-db
   cp templates/sidecar/app.template.jsonc ~/my-db/bunny.jsonc
   install -m 600 templates/sidecar/env.template ~/my-db/.env
   ```

2. Make a backup name. Keep it for the life of the database:

   ```sh
   echo "db-$(openssl rand -hex 6)"
   ```

3. Replace each `REPLACE_…` in both files. For the size, also remove the quotes.

   Make the two passwords and the passphrase in your password manager. Use only letters and numbers, 32 or more. **Without the passphrase, nobody can read the backups.**

4. Check the files. These commands create nothing:

   ```sh
   sh templates/check.sh ~/my-db
   sh templates/check-backup-name.sh ~/my-db
   cd ~/my-db
   bunny apps deploy --dry-run
   ```

   Correct each `WRONG` line before you continue. If a secret is missing, the CLI sends its name as the password.

5. Deploy. **This step costs money:**

   ```sh
   bunny apps deploy --container db
   ```

The [deployment guide](docs/magic-containers.md#deploy) explains each step, and the standalone templates.

## Check that it works

Run these commands in `~/my-db`:

```sh
bunny apps exec --container db -- magic-postgres status
bunny apps exec --container db -- bash -c "psql -U postgres -P pager=off -c 'select version()'"
```

The query must show PostgreSQL 19. The status must show these three lines:

| Line | Good |
|---|---|
| `Database` | `running` |
| `Protection` | `Protected` |
| `Last backup` | A name and a time |

The first backup starts automatically. Run `status` again until all three are good. `AT RISK` and `not known` are [not good](docs/backups.md#is-my-data-safe-now).

Then delete `.env`. Keep `bunny.jsonc` and the folder `.bunny`.

## Connect your app

Your app gets `DATABASE_URL`, with the user `app`. Create this user. Until then, your app must try again.

```sh
bunny apps exec --container db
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
| The log has no `[magic]` line | Look at the **System** tab. If the pull failed, check the [pull access](docs/magic-containers.md#pull-access). |
| The volume is empty or lost | Look for the old volume, and attach it. See [What you can do today](docs/restore.md#what-you-can-do-today). |
| The status shows `AT RISK` | Keep the container running. See [Is my data safe now?](docs/backups.md#is-my-data-safe-now) |
| Your app cannot connect | Make sure that the user `app` exists. See [Connect your app](docs/magic-containers.md#connect-your-app-sidecar). |
| You lost the password | Set a new one. See [The password](docs/messages.md#the-password). |
| You must replace the app | Keep the same `BACKUP_NAME`. See [A new app](docs/backup-identity.md#a-new-app-for-the-same-database). |

## Limits

- **One instance for each volume and each `BACKUP_NAME`.** The image finds a second one only on the same computer and the same volume. There is no failover.
- **A lost volume can lose data.** Changes go to storage every 30 seconds, or sooner on a busy database. During a storage outage, they wait on the volume. See [Backups](docs/backups.md#s3-does-not-answer).
- **Without the S3 settings, there are no backups.** Make copies with `pg_dump`.
- **One major version.** The image refuses a volume from a different one.
- **The container must start as root.** Postgres itself does not run as root.
- **The volume belongs at `/var/lib/postgresql`.** If it is directly at `PGDATA`, each new container makes a new full backup.

## Try it locally

This needs only Docker, and makes no backups:

```sh
docker build -t magic-postgres .
docker run -d --name db -e POSTGRES_PASSWORD=local-only -v db:/var/lib/postgresql magic-postgres
docker exec db magic-postgres status
docker exec -it db psql -U postgres
```

## Guides

- [Deploy on Magic Containers](docs/magic-containers.md): how do I deploy, connect, and change it?
- [Backups](docs/backups.md): is my data safe now?
- [Backup name](docs/backup-identity.md): what do I do with a new app, or a clone?
- [Restore](docs/restore.md): what can I do after a loss?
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
- **No effect yet:** `AUTO_RESTORE`, and `TLS_DOMAIN` without `ACME_DIRECTORY`. A wrong value still stops the start.
- **No restore yet:** with an empty volume, or without the S3 settings, `RESTORE_FROM` and `RESTORE_TO` stop the start.
- **Not in the private test image:** `RESTORE_APPROVAL`. The current source only checks it, and nobody tested it on Magic Containers.

<details>
<summary>All settings of the current source</summary>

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
| `BACKUP_NAME` | From the app | The name of this database in the storage zone. Set it for two databases in one app. |
| `BACKUP_PASSPHRASE` | None | Encrypts the backups. If you lose it, nobody can read them. |
| `AUTO_RESTORE` | `on` | Never restores without `RESTORE_APPROVAL`. With `off`, a request must have both `RESTORE_FROM` and `RESTORE_TO`. |
| `RESTORE_FROM` | Own backup | The backup name of a different database to copy. |
| `RESTORE_TO` | Newest data | The moment to restore, for example `2026-12-24T10:00:00Z`. |
| `RESTORE_APPROVAL` | None | The approval of an operator for one restore to an empty volume, from the message `MP416`. It works one time. |
| `ALLOWED_IPS` | Nobody | IP addresses or ranges that can connect from outside, separated by commas. `0.0.0.0/0, ::/0` is everybody. |
| `TLS_DOMAIN` | None | The domain name for the TLS certificate. |
| `TLS_CERTIFICATE` | None | Your own TLS certificate for connections from outside, in PEM format. |
| `TLS_KEY` | None | The private key of your certificate, in PEM format. |
| `ACME_DIRECTORY` | None | Gets the TLS certificate from this ACME authority. It is the `https://` address of its directory. It needs the next two settings, and a name. |
| `ACME_ACCEPT_TERMS` | None | `yes` accepts the terms of the authority. Read them first. |
| `ACME_LISTEN` | None | Where the container answers the checks of the authority, for example `0.0.0.0:80`. Port 80 of the public address must lead to it. |
| `ACME_PUBLIC_IPS` | None | The public IP addresses for the certificate, separated by commas. Use `TLS_DOMAIN` instead if you have a domain. |
| `ACME_PROFILE` | None | The type of the certificate, for example `shortlived`. Some authorities need it for an IP address. |
| `WEBHOOK_URL` | None | Receives the alerts. It must be a public address with `https://`. |
| `SORT_ORDER` | `builtin` | The default order of text: `builtin`, or a language such as `sv` or `de-AT`. Applies only to a new database. |
| `POSTGRES_CONFIG` | None | Extra lines for `postgresql.conf`. |

<!-- settings: end -->

</details>
