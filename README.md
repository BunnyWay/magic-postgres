# Magic Postgres

PostgreSQL 19 for bunny.net Magic Containers, with IP certificates, S3 backups, and point-in-time recovery.
This is not an official bunny.net project at the moment, so nobody commits to support, maintenance, or a response time.
The image is [tested](docs/what-works.md), and you can use it. Open an [issue](https://github.com/BunnyWay/magic-postgres/issues) for questions or problems.

[![Docker pulls](https://img.shields.io/docker/pulls/bunnyway/magic-postgres)](https://hub.docker.com/r/bunnyway/magic-postgres) [![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

## Features

- **Automatic IP certificates.** Get a Let's Encrypt certificate for your public Anycast IPv4 address without a domain name.
- **Automatic S3 backups.** Connect Bunny Storage to archive database changes. The default recovery window is 14 days.
- **Automatic restore with approval.** Approve a restore to an empty volume. Magic Postgres recovers the latest data or a point in time.
- **PostgreSQL extensions.** Use pgvector for vector search, PostGIS for spatial queries, and pg_cron for scheduled jobs.
- **Standalone or sidecar.** Deploy a dedicated database, or run PostgreSQL beside your application and connect through `localhost`.
- **Webhooks.** Send backup and recovery alerts to an HTTPS endpoint.

Jump to the [quick start](#quick-start), [settings](#settings), or [guides](#guides).

## Quick start

Deploy one database in Germany with a 1 GB volume and a public Anycast address. Backups are off.
The app, volume, and address incur charges. Deployment accepts the [Let's Encrypt terms](https://letsencrypt.org/repository/).

Use Bunny CLI 0.25.1 (`npm install -g @bunny.net/cli@0.25.1`), `openssl`, and [psql](https://www.postgresql.org/download/).
Sign in with `bunny login`. Use the same terminal for setup and deployment.

These instructions use `bunnyway/magic-postgres:19.0-v2`. Until that tag appears, follow the [published release instructions on Docker Hub](https://hub.docker.com/r/bunnyway/magic-postgres).

### Configure the database

<details>
<summary>Create bunny.jsonc and generate a password</summary>

Paste this block into a macOS or Linux terminal. It creates a private folder at `~/my-db`.
If the folder already exists, choose another folder name before you continue.

```sh
mkdir -m 700 ~/my-db && cd ~/my-db && mkdir .bunny && echo '{}' > .bunny/app.json &&
install -m 600 /dev/null .env && password=$(openssl rand -hex 24) &&
echo "SECRET_POSTGRES_PASSWORD=$password" > .env &&
cat > bunny.jsonc <<'END'
{
  "version": "2026-05-11",
  "app": {
    "name": "my-db",
    "regions": ["DE"],
    "scaling": { "min": 1, "max": 1 },
    "containers": {
      "db": {
        "image": "bunnyway/magic-postgres:19.0-v2",
        "env": { "POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD" },
        "endpoints": [
          { "type": "anycast", "ports": [{ "public": 5432, "container": 5432 }, { "public": 80, "container": 80 }] }
        ],
        "volumes": [{ "name": "postgres-data", "mount": "/var/lib/postgresql", "size": 1 }]
      }
    }
  }
}
END
```

Keep the folder. The CLI stores the app ID in `.bunny/app.json`.
Keep the generated password in `.env` for the first connection.

</details>

### Deploy

```sh
bunny apps deploy
```

### Connect

```sh
bunny apps endpoints list
psql "host=ADDRESS user=postgres dbname=postgres sslmode=require"
```

Replace `ADDRESS` with the IPv4 address before `:5432` in the `Host` column.
If the address is empty, wait for the app to start and list the endpoints again.
At the password prompt, open `.env` in your app folder and enter the value after `=`.
At the `postgres=#` prompt, try `SELECT version();`.

Anyone with the password can connect. See [access restrictions and certificate verification](docs/outside.md).
[Enable backups](docs/magic-containers.md#turn-on-backups) before you store data you need.

## Limits

- **One instance.** Magic Postgres runs on `linux/amd64` and has no automatic failover. Give each instance its own volume and [backup ID](docs/backup-identity.md).
- **Persistent storage.** Mount a volume at `/var/lib/postgresql`. Replacing a container without that volume can erase the database. [Volume setup](docs/magic-containers.md#the-volume)
- **Recovery.** Without S3 backups, losing the volume loses the database. With backups, the newest writes can still be lost. [Recovery limits](docs/restore.md#what-you-can-lose) · [Restore approval](docs/restore.md#a-lost-volume-restore_approval)
- **Backup retention.** Above 100 GB, automatic deletion stops and storage costs can grow. [Retention limits](docs/backups.md#when-old-backups-stay-mp318)
- **Major upgrades.** A volume from another PostgreSQL major version cannot start with this image. [Volume compatibility](docs/official-image.md#use-a-volume-of-the-official-image)

See [test results and known gaps](docs/what-works.md) for certificate renewal, backup retention, and other limits.

## Settings

All settings of the image are optional environment variables. Add `_FILE` to a name to read the value from a file.

<!-- settings: generated by `make generate` -->

### Settings that you probably change

| Setting | Default | Description |
|---|---|---|
| `POSTGRES_USER` | `postgres` | The administrator of the database. Create a different user for your app. |
| `POSTGRES_PASSWORD` | Generated | The password of the user. A generated password appears in the logs one time. |
| `POSTGRES_DB` | Same as the user | The name of the database. |
| `S3_ENDPOINT` | None | The S3 address of the storage region, for example `de-s3.storage.bunnycdn.com`. |
| `S3_BUCKET` | None | The name of the storage zone. This is also the access key. |
| `S3_SECRET_KEY` | None | The password of the storage zone. |
| `BACKUP_DAYS` | `14` | How many days back you can restore. |
| `BACKUP_PASSPHRASE` | None | Encrypts the backups. If you lose it, nobody can read them. |
| `ALLOWED_IPS` | `0.0.0.0/0` | Who can connect from outside: IPv4 addresses or ranges, separated by commas. The default permits everybody with TLS and the password, if the public port is 5432. |
| `WEBHOOK_URL` | None | Receives the alerts. It must be a public address with `https://`. |

### All other settings

| Setting | Default | Description |
|---|---|---|
| `BACKUPS` | `auto` | `auto` turns backups on when the three S3 settings exist. `on` and `off` force it. |
| `BACKUP_INTERVAL` | `30s` | How often an idle or slow database sends its changes to S3, from `5s` to `1h`. A busy one sends them sooner. |
| `BACKUP_NAME` | From the app | The backup ID: the place of this database in the storage zone. Set it only for a new app with an old database, or for a second database in one app. |
| `AUTO_RESTORE` | `on` | Never restores without `RESTORE_APPROVAL`. With `off`, a request must have both `RESTORE_FROM` and `RESTORE_TO`. |
| `RESTORE_FROM` | Own backup | The backup ID of the database to copy. |
| `RESTORE_TO` | Newest data | The moment to restore, for example `2025-01-31T10:00:00Z`. |
| `RESTORE_APPROVAL` | None | The approval of an operator for one restore to an empty volume, from the message `MP416`. It works one time. |
| `TLS_DOMAIN` | None | A domain name for the automatic certificate, instead of the public address. Its A record must have this address. |
| `TLS_CERTIFICATE` | None | Your own TLS certificate, in PEM format. It replaces the automatic one. |
| `TLS_KEY` | None | The private key of your certificate, in PEM format. |
| `SORT_ORDER` | `builtin` | The default order of text in a new database. Only `builtin` works in this version. The image refuses a language. |
| `POSTGRES_CONFIG` | None | Extra lines for `postgresql.conf`. |

<!-- settings: end -->

### When a setting applies

- At each start, the image uses `POSTGRES_PASSWORD` and `POSTGRES_CONFIG`. Without `POSTGRES_PASSWORD`, the old password stays.
- `POSTGRES_USER` and `POSTGRES_DB` create a user and a database only on an empty volume. The user is the administrator, so [make a different one for your app](docs/extensions.md#a-user-for-your-app).
- `SORT_ORDER` is only for a new database. See [Sort order](docs/sort-order.md#a-new-database).
- `RESTORE_FROM`, `RESTORE_TO`, and `AUTO_RESTORE` are only for a restore to an empty volume. Each restore needs [`RESTORE_APPROVAL`](docs/restore.md#a-lost-volume-restore_approval). Without backups, `RESTORE_FROM` and `RESTORE_TO` stop the start.
- `TLS_DOMAIN` works only with an Anycast endpoint. The [automatic certificate](docs/outside.md#certificate) does not need it, but it needs the public ports 5432 and 80 on this endpoint.

These are settings of the image. For an option of PostgreSQL itself, for example `work_mem`, see [PostgreSQL settings that this image changes](docs/postgres-settings.md).

## Guides

- [Test results and known gaps](docs/what-works.md)
- [Deploy on Magic Containers](docs/magic-containers.md): deploy, connect your app, and change the database later.
- [Backups](docs/backups.md): check if your data is safe now.
- [Backup ID](docs/backup-identity.md): use an old database in a new app, or make a copy.
- [Restore](docs/restore.md): get a lost volume back, or go back to a moment.
- [Restore on your own PostgreSQL server](docs/own-server.md): use a backup without Magic Containers.
- [Messages](docs/messages.md): find the meaning of an `MP` code.
- [Connect from outside](docs/outside.md): choose who can connect, and use your own certificate.
- [Webhook](docs/webhook.md): receive alerts.
- [PostgreSQL settings](docs/postgres-settings.md): see which ones this image changes, and change one yourself.
- [Extensions](docs/extensions.md): see the complete list, and install one.
- [Official Postgres image](docs/official-image.md): compare it with this image.
- [Sort order](docs/sort-order.md): see how a new database sorts text, and what to do if the image refuses an old volume.
- [Contributing](CONTRIBUTING.md): build and test the image.

## Try it locally

You need only Docker. This database makes no backups. **It is only for a look: `docker stop` deletes the container and its data.**

```sh
demo=$(docker run --rm -d --platform linux/amd64 -e POSTGRES_PASSWORD=local-only bunnyway/magic-postgres:19.0-v2)
docker exec "$demo" magic-postgres status
docker exec -it "$demo" psql -U postgres
docker stop "$demo"
```

The database needs some seconds to start. Use one terminal for all commands, because `$demo` has the ID of this container. Docker makes a new volume for it, and uses none of yours. A computer with ARM must emulate `linux/amd64`.

## Tags

| Tag | Meaning |
|---|---|
| `<postgres version>-v<number>`, for example `19.0-v2` | One release. It never moves. |
| `19` | The newest release with PostgreSQL 19. It moves. |
| With `.rc` and a number at the end | Only for tests, and not a release. Do not use it. |

The [changelog](CHANGELOG.md) has the differences between the releases, and what to do before an update.

## License

[The code of Magic Postgres](https://github.com/BunnyWay/magic-postgres) has the [MIT license](LICENSE). The other software in the image has its own licenses.
