# magic-postgres

A Postgres 19 image for bunny.net Magic Containers.

**Not ready for production.** It makes backups, but it cannot restore them yet. No image is published, and nobody tested it on Magic Containers.

## State

The stages are the build order.

| Part | State |
|---|---|
| Create, start, and stop a database | Works |
| Access from the same app, with a password | Works |
| pgvector, PostGIS, pg_cron, and the standard extensions | Works |
| Backups to S3 | Works with a local S3 stand-in. Nobody tested it with Bunny S3 yet. |
| Deletion of old backups | Off. The storage grows without a limit. Nobody tested the deletion with Bunny Storage. |
| Protection of the volume during an S3 outage | Works with the same stand-in. |
| Restore | Not available. Planned for stage 4. |
| Protection against a second instance on a different computer | Not available. Planned for stage 5. |
| Access from outside, with TLS and allowed IP addresses | Works locally, with a self-signed certificate or your own. Nobody tested it on Magic Containers yet. |
| Certificate from an ACME authority, for example Let's Encrypt | Off, until you set the `ACME_` settings. Works with a local test authority. Nobody tested it with a real one. |
| Alerts in the log and to a webhook | Works locally. Nobody tested it on Magic Containers yet. |
| Status, backup, and webhook test in the console | Works locally. |
| Language as the default sort order | Not available. Planned for stage 8. |

## Start

Build the image, and start it with a volume:

```sh
docker build -t magic-postgres .
docker run -d --name db -v db:/var/lib/postgresql magic-postgres
docker logs db
```

The log shows the generated password one time, with message `MP601`. The database is ready at message `MP201`.

To select your own password, set `POSTGRES_PASSWORD`, or `POSTGRES_PASSWORD_FILE` for a file.

## Connect

By default, only containers in the same app can connect. They share the network, so the host is `localhost`:

```sh
docker run --rm -it --network container:db postgres:19-trixie \
  psql "postgres://postgres:PASSWORD@localhost:5432/postgres"
```

- **From outside:** not possible until you set `ALLOWED_IPS`. Then each connection needs TLS, also inside the app. See [Connect from outside](docs/outside.md).
- **Console of the container:** `docker exec -it db psql -U postgres`. It needs no password.
- **Administrator:** `POSTGRES_USER` has all rights. With its password, a person controls the container. Give your app a [separate user](docs/extensions.md#a-user-for-your-app).

## Protect your data

Set `S3_ENDPOINT`, `S3_BUCKET`, and `S3_SECRET_KEY`. Backups are then on:

- **Changes** go to S3 every 30 seconds, or sooner on a busy database. `BACKUP_INTERVAL` changes this.
- **The first full backup** starts immediately, also for a database that already has data. Then the image makes a small backup each day, and a full backup each week.
- **After each backup**, the image looks for its files in S3. Only then does the log show `MP308`.
- **If a change file is missing in S3**, the image makes a new full backup.

The backups are at `/magic-postgres/NAME/repo` in the storage zone. The name is `BACKUP_NAME`, or the ID of your app. Two databases need two names.

**This version cannot restore.** With an empty volume and a backup in S3, it refuses to start. It never creates an empty database in this case.

| Volume | S3 | Result |
|---|---|---|
| Has a database | Empty, or its own backups | Starts |
| Empty | Empty | Creates a database |
| Empty | Has a backup | Refuses, `MP401` or `MP402` |
| Any | Has the backups of a different database | Refuses, `MP306` |
| Any | Has files without a complete backup | Refuses, `MP307`. A database starts if the unfinished backup is its own. |
| Any | Does not answer | Waits, `MP305` |
| Any | Refuses the key, or cannot be read | Refuses, `MP304` |
| Empty | Any, and `RESTORE_FROM` or `RESTORE_TO` is set | Refuses, `MP403` |

What you must know. The [backup guide](docs/backups.md) has the details:

- **Old backups:** this version does not delete them, so the storage and its cost grow without a limit. `MP320` shows the size.
- **During an S3 outage**, the changes wait on the volume. Before they fill it, the image gives them up, and shows `MP314`. You then lose all changes since the start of this gap if you lose the volume.
- **After an outage**, the image makes a new full backup. `MP315` tells you that it protects the database again.
- **The administrator of the database can read the S3 key.** With it, a person can delete the backups.
- **If you lose `BACKUP_PASSPHRASE`**, nobody can read the backups. You cannot change it for existing backups.

Without S3 settings, the image makes no backups, and shows the warning `MP302`. Make your own copies:

```sh
docker exec db pg_dump -U postgres -Fc postgres > postgres.dump
```

This copies one database, without the users. With `BACKUPS=off`, S3 settings, and an empty volume, the image refuses with `MP303`. A backup can exist.

## Console

Run these commands in the console of the container:

| Command | What it does |
|---|---|
| `magic-postgres status` | Shows if your data is safe, the last backup, and the oldest moment in the backups |
| `magic-postgres backup now` | Asks the schedule for a backup |
| `magic-postgres test webhook` | Sends one test call to `WEBHOOK_URL` |

For example: `docker exec db magic-postgres status`. Only root can use them. The exit code is 1 if the command has no result, or did not do what you asked.

## Settings

All settings are optional. Add `_FILE` to a name to read the value from a file.

The table also has settings for parts that do not exist yet:

- **No effect, with warning `MP103`:** `BACKUP_DAYS`, `AUTO_RESTORE`, `RESTORE_FROM`, `RESTORE_TO`, and `TLS_DOMAIN` without `ACME_DIRECTORY`. A wrong value still stops the start. `RESTORE_FROM` and `RESTORE_TO` also stop it when the volume is empty, or when no S3 settings exist.
- **`SORT_ORDER`:** only `builtin` works. A language stops the creation of a database. See [Sort order](#sort-order).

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
| `AUTO_RESTORE` | `on` | Restores the newest backup when the volume is empty. |
| `RESTORE_FROM` | Own backup | The backup name of a different database to copy. |
| `RESTORE_TO` | Newest data | The moment to restore, for example `2026-12-24T10:00:00Z`. |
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

When a setting applies:

- `POSTGRES_USER` and `POSTGRES_DB` create a user and a database only on an empty volume.
- `POSTGRES_PASSWORD` applies at each start. Without it, the old password stays.
- `POSTGRES_CONFIG` applies at each start. Postgres checks it before the volume changes.

## Sort order

New databases sort text by character code: `B a b z ä`. This order is a part of Postgres, so a new Linux distribution cannot change it.

The order of a language can change with the distribution. Indexes on text are then wrong. The image does not repair this. It refuses such a volume with `MP220`, and a language in `SORT_ORDER` with `MP209`. See [Sort order of an old volume](docs/sort-order.md).

You can select a language for one query or column. The same risk applies to an index on it:

```sql
select name from customers order by name collate "sv-x-icu";
```

## Limits

- **One instance for each volume.** A lock on the volume stops a second container with `MP208`. It works only between containers on the same computer. It does not find an instance on a different computer, or with a different volume.
- **One instance for each `BACKUP_NAME`.** The image cannot find a second instance that uses a copy of the volume.
- **Volume directly at `PGDATA`.** The image then keeps its record of the change files outside the volume. Each new container makes a new full backup.
- **One major version.** The image refuses a volume from a different major version, and does not change it.
- **Root only.** The container must start as root. Postgres itself does not run as root.

## More

- [The database does not start](docs/messages.md): all message codes.
- [Backups](docs/backups.md): S3 outages, old backups, and unclear places.
- [Connect from outside](docs/outside.md): TLS, allowed addresses, and your own certificate.
- [Webhook](docs/webhook.md): alerts, their format, and all events.
- [Extensions](docs/extensions.md): the list, and how to use them safely.
- [Official Postgres image](docs/official-image.md): what is different, and how to use its volume.
- [Sort order of an old volume](docs/sort-order.md): why the image refuses it, and how to move the data.
- [Contributing](CONTRIBUTING.md): local setup and tests.
